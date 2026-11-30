#!/usr/bin/env bash
set -euo pipefail

if (( $# < 1 || $# > 2 )) || [[ $# == 2 && "$2" != --seed-acceptance ]]; then
  echo "usage: release.sh OVERLAY [--seed-acceptance]" >&2
  exit 2
fi
overlay="$1"
seed="${2:-}"
if [[ -n "$seed" && "$(basename "${overlay%/}")" != acceptance ]]; then
  echo "seed-acceptance requires the acceptance overlay" >&2
  exit 2
fi
scripts_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
context="$(kubectl config current-context)"
[[ -n "$context" ]] || { echo '无法确定发布 context' >&2; exit 1; }
kube() { kubectl --context "$context" "$@"; }

# Decode with the cluster's discovery but without writes. Unknown kinds have
# no default phase; classify the entire release before mutating the cluster.
release="$(kubectl kustomize "$overlay" |
  kube create --dry-run=client --validate=false -f - -o json |
  jq -ces '
    def phase:
      if .kind == "Job" and .apiVersion == "batch/v1"
        and .metadata.labels["app.kubernetes.io/component"] == "migration" then "migration"
      elif .kind == "StatefulSet" and .metadata.namespace == "chaimir-data" then "data"
      elif .metadata.namespace == "chaimir-system" and
        (.kind | IN("Deployment", "CronJob", "HorizontalPodAutoscaler")) then "app"
      elif .kind == "ClusterImagePolicy" and .apiVersion == "policy.sigstore.dev/v1beta1" then "policy"
      elif (.kind | IN("Namespace", "ServiceAccount", "Role", "ClusterRole", "RoleBinding", "ClusterRoleBinding",
        "ConfigMap", "Service", "PodDisruptionBudget", "ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding",
        "CiliumNetworkPolicy", "ExternalSecret", "SecretStore", "Ingress", "NetworkPolicy")) then "foundation"
      else error("unclassified release resource: \(.apiVersion)/\(.kind)/\(.metadata.name)") end;
    reduce .[] as $object ({policy: [], foundation: [], data: [], migration: [], app: []}; .[$object | phase] += [$object])
    | if (.policy | length) == 0 or (.migration | length) != 1 or (.app | map(select(.kind == "Deployment")) | length) == 0 or (.foundation | length) == 0
      then error("expected one initialization Job template, application and prerequisite resources") else . end
  ')"

template="$(jq -ce '.migration[0] | select(.metadata.namespace == "chaimir-system" and
  (.spec.template.spec.containers | length) == 1 and .spec.template.spec.containers[0].args == ["migrate-and-seed"] and
  (.spec.template.spec.containers[0].envFrom // [] | length) == 0 and
  .spec.template.spec.automountServiceAccountToken == false and
  .spec.activeDeadlineSeconds > 0 and .spec.ttlSecondsAfterFinished > 0)' <<< "$release")"
tls_binding="$(jq -ce '.foundation[]' <<< "$release" | jq -cesf "$scripts_dir/ingress-tls-binding.jq")"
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
  local namespace deadline job
  namespace="$(jq -er '.metadata.namespace' <<< "$template")"
  deadline="$(jq -er '.spec.activeDeadlineSeconds' <<< "$template")"
  job="$(jq -ce --arg command "$1" '
      (if $command == "seed-acceptance" then "chaimir-seed-acceptance" else .metadata.name end) as $name
      | .metadata |= (del(.name) | .generateName = ($name + "-") | .labels["app.kubernetes.io/name"] = $name)
      | .spec.template.metadata.labels["app.kubernetes.io/name"] = $name
      | .spec.template.spec.containers[0].args = [$command]
    ' <<< "$template" | kube --request-timeout=30s create -n "$namespace" -f - -o name)"
  [[ "$job" =~ ^job.batch/[a-z0-9]([a-z0-9.-]*[a-z0-9])?$ ]] || { echo "invalid created Job: $job" >&2; return 1; }
  echo "Waiting for $namespace/$job"
  kube -n "$namespace" wait --for=condition=Complete "$job" --timeout="$((deadline + 60))s"
}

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
if [[ -n "$seed" ]]; then
  run_job seed-acceptance
fi
manifest '.app' | kube --request-timeout=60s apply -f -
manifest '.app | map(select(.kind == "Deployment"))' | kube rollout status --timeout=600s -f -
