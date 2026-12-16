#!/usr/bin/env bash
set -euo pipefail

overlay="${1:?usage: release.sh OVERLAY [--school-profile FILE | --seed-acceptance]}"
overlay_name="$(cd -- "$overlay" && basename "$(pwd -P)")"
scripts_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
seed=''
if [[ $overlay_name == prod-school ]]; then
  [[ $# == 3 && $2 == --school-profile && -f $3 ]] || { echo 'prod-school requires --school-profile FILE' >&2; exit 2; }
  [[ $(cd -- "$overlay" && pwd -P) == "$(cd -- "$scripts_dir/../overlays/prod-school" && pwd -P)" ]] || exit 2
  render=(bash "$scripts_dir/render-school.sh" "$3")
elif [[ $# == 1 ]]; then
  render=(kubectl kustomize "$overlay")
elif [[ $# == 2 && $2 == --seed-acceptance && $overlay_name == acceptance ]]; then
  seed=$2
  render=(kubectl kustomize "$overlay")
else
  echo 'invalid release arguments for overlay' >&2; exit 2
fi
context="$(kubectl config current-context)"
[[ -n "$context" ]] || { echo '无法确定发布 context' >&2; exit 1; }
kube() { kubectl --context "$context" "$@"; }

# Decode with the cluster's discovery but without writes. Unknown kinds have
# no default phase; classify the entire release before mutating the cluster.
release="$("${render[@]}" |
  kube create --dry-run=client --validate=false -f - -o json |
  jq -ces '
    def phase:
      if .kind == "Job" and .apiVersion == "batch/v1"
        and .metadata.labels["app.kubernetes.io/component"] == "migration" then "migration"
      elif .kind == "StatefulSet" and .metadata.namespace == "chaimir-data" then "data"
      elif .metadata.namespace == "chaimir-system" and
        (.kind | IN("Deployment", "StatefulSet", "CronJob", "HorizontalPodAutoscaler")) then "app"
      elif .kind == "ClusterImagePolicy" and .apiVersion == "policy.sigstore.dev/v1beta1" then "policy"
      elif (.kind | IN("Namespace", "ServiceAccount", "Role", "ClusterRole", "RoleBinding", "ClusterRoleBinding",
        "ConfigMap", "Service", "PodDisruptionBudget", "ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding",
        "CiliumNetworkPolicy", "ExternalSecret", "SecretStore", "Ingress", "NetworkPolicy")) then "foundation"
      else error("unclassified release resource: \(.apiVersion)/\(.kind)/\(.metadata.name)") end;
    reduce .[] as $object ({policy: [], foundation: [], data: [], migration: [], app: []}; .[$object | phase] += [$object])
    | if (.policy | length) == 0 or (.migration | length) != 1 or (.app | map(select(.kind | IN("Deployment", "StatefulSet"))) | length) == 0 or (.foundation | length) == 0
      then error("expected one initialization Job template, application and prerequisite resources") else . end
  ')"

if command -v pwsh >/dev/null; then powershell=pwsh; else powershell=powershell; fi
jq -c '.[][]' <<< "$release" | "$powershell" -NoProfile -File "$scripts_dir/verify-overlay-image-lock.ps1" -OverlayPath "$overlay" >/dev/null
jq -er -f "$scripts_dir/release-pg-budget.jq" <<< "$release"

old_backend="$(kube --request-timeout=10s -n chaimir-system get deployment.apps/chaimir-backend --ignore-not-found -o name)"
if [[ -n $old_backend ]]; then
  echo '请在维护窗口退役 chaimir-system/chaimir-backend Deployment，并等待其 Pod 退出后发布。' >&2
  exit 1
fi
if ! kube --request-timeout=10s -n chaimir-system get pods -l app.kubernetes.io/name=chaimir-backend -o json |
  jq -e '(.items | type) == "array" and all(.items[]; any(.metadata.ownerReferences[]?;
    .controller == true and .apiVersion == "apps/v1" and .kind == "StatefulSet" and .name == "chaimir-backend"))' >/dev/null; then
  echo '无法确认后端 Service 选择的全部 Pod 归属当前 StatefulSet，请检查旧副本是否已经退出。' >&2
  exit 1
fi

template="$(jq -ce '.migration[0] | select(.metadata.namespace == "chaimir-system" and
  (.spec.template.spec.containers | length) == 1 and .spec.template.spec.containers[0].args == ["migrate-and-seed"] and
  (.spec.template.spec.containers[0].envFrom // [] | length) == 0 and
  .spec.template.spec.automountServiceAccountToken == false and
  .spec.activeDeadlineSeconds > 0 and .spec.ttlSecondsAfterFinished > 0)' <<< "$release")"
require_cluster_issuer=false
if [[ $overlay_name == prod-saas ]]; then require_cluster_issuer=true; fi
tls_binding="$(jq -ce '.foundation[]' <<< "$release" |
  jq -ces --argjson requireClusterIssuer "$require_cluster_issuer" -f "$scripts_dir/ingress-tls-binding.jq")"
secret_plans="$(jq -ce -f "$scripts_dir/release-secret-plan.jq" <<< "$release" 2>/dev/null)" || { echo '不支持的发布密钥映射' >&2; exit 1; }
release_marker="$(openssl rand -hex 16)"
release="$(jq -c --arg marker "$release_marker" '
  (.foundation[] | select(.kind == "ExternalSecret" and .spec.target.template == null)) |=
    (.spec.target.template.metadata = {labels: (.metadata.labels // {}), annotations: (.metadata.annotations // {})}) |
  (.foundation[] | select(.kind == "ExternalSecret") | .spec.target.template.metadata.annotations["chaimir.io/release-sync"]) = $marker
' <<< "$release")"
if [[ -n "$seed" ]]; then
  env_ref="$(jq -ce '[.spec.template.spec.containers[0].env[] | select(.name == "APP_ENV")]
    | select(length == 1) | .[0] | select((.value // "") == "") | .valueFrom.configMapKeyRef
    | select(type == "object" and .name != "" and .name != null and .key != "" and .key != null and .optional != true)' <<< "$template")"
  jq -e --argjson ref "$env_ref" 'any(.foundation[]; .kind == "ConfigMap" and .metadata.name == $ref.name
    and .metadata.namespace == "chaimir-system" and .data[$ref.key] == "test")' <<< "$release" >/dev/null
fi

manifest() { jq -c "{apiVersion: \"v1\", kind: \"List\", items: ($1)}" <<< "$release"; }
has_resources() { jq -e "($1) | length > 0" <<< "$release" >/dev/null; }

run_job() {
  local namespace created identity name uid duration job deadline remaining observed state
  namespace="$(jq -er '.metadata.namespace' <<< "$template")"
  created="$(jq -ce --arg command "$1" '
      (if $command == "seed-acceptance" then "chaimir-seed-acceptance" else .metadata.name end) as $name
      | .metadata |= (del(.name) | .generateName = ($name + "-") | .labels["app.kubernetes.io/name"] = $name)
      | .spec.template.metadata.labels["app.kubernetes.io/name"] = $name
      | if $command == "seed-acceptance" then .spec.backoffLimit = 12 | .spec.activeDeadlineSeconds = 1800 else . end
      | .spec.template.spec.containers[0].args = [$command]
    ' <<< "$template" | kube --request-timeout=30s create -n "$namespace" -f - -o json)"
  identity="$(jq -er --arg ns "$namespace" '
    select(.apiVersion == "batch/v1" and .kind == "Job" and .metadata.namespace == $ns)
    | select((.metadata.uid | type == "string" and length > 0) and
        (.spec.activeDeadlineSeconds | type == "number" and . > 0 and . == floor))
    | [.metadata.name, .metadata.uid, .spec.activeDeadlineSeconds] | @tsv
  ' <<< "$created")" || { echo "无法确认本次初始化 Job 身份或时限: $1" >&2; return 1; }
  IFS=$'\t' read -r name uid duration <<< "$identity"
  [[ "$name" =~ ^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$ && "$duration" =~ ^[1-9][0-9]{0,14}$ ]] || {
    echo "本次初始化 Job 名称或时限无效: $1" >&2; return 1;
  }
  job="job.batch/$name"
  deadline=$(( SECONDS + duration + 60 ))
  echo "Waiting for $namespace/$job"
  while (( (remaining = deadline - SECONDS) > 0 )); do
    (( remaining <= 10 )) || remaining=10
    observed="$(kube --request-timeout="${remaining}s" -n "$namespace" get "$job" -o json 2>/dev/null)" || {
      echo "无法读取本次初始化 Job: $namespace/$job" >&2; return 1;
    }
    state="$(jq -er --arg ns "$namespace" --arg name "$name" --arg uid "$uid" '
      select(.apiVersion == "batch/v1" and .kind == "Job" and .metadata.namespace == $ns
        and .metadata.name == $name and .metadata.uid == $uid and .metadata.deletionTimestamp == null)
      | [.status.conditions[]? | select(.status == "True") | .type]
      | if index("Failed") != null then "failed" elif index("Complete") != null then "complete" else "pending" end
    ' <<< "$observed")" || { echo "本次初始化 Job 已删除或身份失效: $namespace/$job" >&2; return 1; }
    (( SECONDS < deadline )) || break
    case "$state" in
      failed) echo "本次初始化 Job 已失败: $namespace/$job" >&2; return 1 ;;
      complete) return 0 ;;
    esac
    sleep 1 || return 1
  done
  echo "等待本次初始化 Job 超时: $namespace/$job" >&2
  return 1
}

if [[ $require_cluster_issuer == true ]]; then
  bash "$scripts_dir/check-release-cert-manager.sh" "$context" "$tls_binding"
fi
manifest '.policy' | bash "$scripts_dir/check-image-policy.sh" "$context" apply -
applied="$(manifest '.foundation' | kube --request-timeout=60s apply -f - -o json 2>/dev/null |
  jq -cs '[.[] | (if .kind == "List" then .items[] else . end) | select(.kind == "ExternalSecret")]' 2>/dev/null)" || {
  echo '应用发布基础资源失败' >&2; exit 1;
}
bash "$scripts_dir/wait-release-secrets.sh" "$context" "$secret_plans" "$applied" "$release_marker"
if has_resources '.data'; then
  manifest '.data' | kube --request-timeout=60s apply -f -
  manifest '.data | map(select(.kind == "StatefulSet"))' | kube rollout status --timeout=300s -f -
fi
run_job migrate-and-seed
bash "$scripts_dir/wait-tls-secret.sh" "$context" "$tls_binding"
manifest '.app' | kube --request-timeout=60s apply -f -
manifest '.app | map(select(.kind | IN("Deployment", "StatefulSet")))' | kube rollout status --timeout=600s -f -
if [[ -n "$seed" ]]; then
  run_job seed-acceptance
fi
