#!/usr/bin/env bash
# Run with kubectl, jq, OpenSSL, PowerShell and Python/PyYAML on PATH.
set -euo pipefail
cd "$(dirname "$0")/../.."
tmp=$(mktemp -d)
tmp=$(cd -- "$tmp" && pwd -P)
mkdir "$tmp/repo"
repo=$(cd -- "$tmp/repo" && pwd -P)
[[ "$repo" == "$tmp/repo" ]]
trap 'rm -r -- "$repo"; rm -f -- "$tmp"/*; rmdir -- "$tmp"' EXIT
export KUBECONFIG="$tmp/empty-config" trace="$tmp/trace" fixture_dir="$tmp"
export expected_tls_namespace=chaimir-system expected_tls_secret=chaimir-tls tls_cert=cert
export expected_issuer=chaimir-prod-issuer expected_ingress_class=nginx
printf 'apiVersion: v1\nkind: Config\n' > "$KUBECONFIG"
python - <<'PY'
import json, os, re, subprocess
from pathlib import Path
script = Path('deploy/scripts/wait-release-secrets.sh').read_text(encoding='utf-8')
projection = re.search(r"^projection='(.*)'$", script, re.M).group(1)
result = subprocess.run(['kubectl', '--kubeconfig=' + os.environ['KUBECONFIG'],
    '--server=https://127.0.0.1:1', '--token=offline', 'create', 'secret', 'generic',
    'projection-probe', '--dry-run=client', '--type=Opaque', '--from-literal=probe=SECRET_MARKER',
    '-o', 'go-template=' + projection], capture_output=True, text=True, check=True)
value = json.loads(result.stdout)
assert value['keys'] == ['', 'probe'] and value['type'] == 'Opaque'
assert 'SECRET_MARKER' not in result.stdout
print('PASS real kubectl offline metadata/key projection')
PY
# Advance the clock at the request boundary, without relying on scheduler timing.
(
  export budget_trace="$tmp/secret-budget-trace"
  external='{"metadata":{"name":"sync","namespace":"target","uid":"one","generation":1,"resourceVersion":"5"},"spec":{}}'
  export external
  kubectl() {
    printf '%s\n' "$*" >> "$budget_trace"
    [[ $* == *'get externalsecret sync -o json' ]] || return 1
    printf '%s\n' "$external"
  }
  export -f kubectl
  cat > "$tmp/secret-budget-clock" <<'BASH'
set -T
expire_request_budget() {
  case "$budget_case:$1" in
    'read:local remaining=$((deadline - SECONDS))'|write:rv=*) SECONDS=$deadline ;;
  esac
}
trap 'expire_request_budget "$BASH_COMMAND"' DEBUG
BASH
  for budget_case in read write; do
    : > "$budget_trace"
    if BASH_ENV="$tmp/secret-budget-clock" budget_case="$budget_case" bash deploy/scripts/wait-release-secrets.sh \
        test-release '[{"name":"sync","namespace":"target"}]' "[$external]" fixture 10 > "$tmp/output" 2>&1; then
      echo 'expired secret request was accepted' >&2; exit 1
    fi
    grep -Fq '发布密钥协调失败或超时' "$tmp/output"
    case "$budget_case" in
      read) [[ ! -s $budget_trace ]] ;;
      write) grep -Exq -- '--context test-release --request-timeout=([1-9]|10)s -n target get externalsecret sync -o json' "$budget_trace" &&
        [[ $(wc -l < "$budget_trace") -eq 1 ]] ;;
    esac || { cat "$budget_trace" >&2; exit 1; }
  done
  echo 'PASS secret reads and force-sync writes do not start without remaining budget'
)
(
  export budget_trace="$tmp/policy-budget-trace"
  export dry_seen="$tmp/policy-budget-dry-run"
  policy='{"apiVersion":"policy.sigstore.dev/v1beta1","kind":"ClusterImagePolicy","metadata":{"name":"signed","uid":"one","generation":1},"spec":{"mode":"enforce"},"status":{"observedGeneration":1,"conditions":[{"type":"Ready","status":"True"}]}}'
  export policy
  kubectl() {
    printf '%s\n' "$*" >> "$budget_trace"
    case "$*" in
      *'apply --dry-run=server '*)
        : > "$dry_seen"
        [[ $budget_case != retry ]] || { echo SECRET_MARKER >&2; return 1; }
        cat ;;
      *'create --dry-run=client '*|*'apply -f - '*) cat ;;
      *'rollout status deployment/policy-controller-webhook '*) return 0 ;;
      *'get clusterimagepolicy signed '*) printf '%s\n' "$policy" ;;
      *) return 1 ;;
    esac
  }
  sleep() {
    printf 'sleep %s\n' "$*" >> "$budget_trace"
    SECONDS=$dry_deadline
  }
  export -f kubectl sleep
  # Adjust only the stage clock, leaving plenty of the overall budget unused.
  cat > "$tmp/policy-budget-clock" <<'BASH'
set -T
advance_policy_clock() {
  [[ -v dry_deadline ]] || return 0
  if [[ $BASHPID == $$ && ( $budget_case == expired || ( $budget_case == late && -f $dry_seen ) ) ]]; then
    SECONDS=$dry_deadline
  elif [[ ( $budget_case != expired && $1 == local\ cap=* && ! -f $dry_seen ) ||
          ( $budget_case == retry && $1 == 'remaining=$((dry_deadline - SECONDS))' && $SECONDS -lt $dry_deadline ) ]]; then
    SECONDS=$((dry_deadline - 2))
  fi
  return 0
}
trap 'advance_policy_clock "$BASH_COMMAND"' DEBUG
BASH
  for budget_case in expired late retry; do
    : > "$budget_trace"
    rm -f -- "$dry_seen"
    if BASH_ENV="$tmp/policy-budget-clock" budget_case="$budget_case" bash deploy/scripts/check-image-policy.sh \
        test-release apply - 240 <<< "$policy" > "$tmp/output" 2>&1; then
      echo "out-of-budget policy dry-run was accepted ($budget_case)" >&2
      cat "$budget_trace" >&2; exit 1
    fi
    [[ $(< "$tmp/output") == '签名准入策略检查失败或超时' ]] || { cat "$tmp/output" >&2; exit 1; }
    case "$budget_case" in
      expired) [[ $(wc -l < "$budget_trace") -eq 2 ]] ;;
      late) [[ $(wc -l < "$budget_trace") -eq 3 ]] &&
        grep -Fxq -- '--context test-release --request-timeout=2s apply --dry-run=server -f - -o json' "$budget_trace" ;;
      retry) [[ $(wc -l < "$budget_trace") -eq 4 ]] &&
        grep -Fxq 'sleep 2' "$budget_trace" ;;
    esac || { cat "$budget_trace" >&2; exit 1; }
  done
  echo 'PASS shared policy dry-run bounds requests, retries and result acceptance by its stage deadline'
)
git ls-files -z -- deploy/scripts 'deploy/overlays/*/kustomization.yaml' deploy/config/chaimir.env \
  images/lib/ImageMetadata.psm1 'images/*/*/manifest.yaml' images/image-digests.lock |
  tar -cf - --null -T - | tar -xf - -C "$repo"
cp deploy/scripts/render-school.sh "$repo/deploy/scripts/"
lock="$repo/images/image-digests.lock"
for middleware in clamav nats postgres redis rustfs; do
  if ! grep -q "^infra/$middleware " "$lock"; then
    printf 'infra/%s sha256:%064d\n' "$middleware" 1 >> "$lock"
  fi
done
printf '%s\n' '{"tenantId":37,"appHost":"www.chaimir.io","toolHost":"tools.chaimir.io"}' > "$tmp/school.json"
for env in acceptance staging prod-saas prod-school; do
  if [[ $env == prod-school ]]; then bash deploy/scripts/render-school.sh "$tmp/school.json"; else kubectl kustomize "deploy/overlays/$env"; fi | python -c 'import json,sys,yaml; [print(json.dumps(x)) for x in yaml.safe_load_all(sys.stdin.buffer) if x]' |
    jq -c --rawfile lock "$lock" '
      ($lock | split("\n") | map(capture("^(?<key>infra/[^ ]+) (?<value>sha256:[0-9a-f]{64})$")) | from_entries) as $digests
      | walk(if type == "object" and (.image? | type == "string") then
          .image |= (if test("/infra/[^/]+:placeholder$") then
            capture("^(?<registry>[^/]+)/(?<image>infra/[^:]+):placeholder$") |
            .registry + "/" + .image + "@" + $digests[.image]
          else . end)
        else . end)' > "$tmp/$env"
done
MSYS2_ARG_CONV_EXCL='/CN=' openssl req -x509 -newkey rsa:2048 -nodes -days 3 -subj /CN=release-test \
  -addext 'subjectAltName=DNS:www.chaimir.io,DNS:tools.chaimir.io' -keyout "$tmp/key" -out "$tmp/cert" 2>/dev/null
MSYS2_ARG_CONV_EXCL='/CN=' openssl req -x509 -key "$tmp/key" -days 3 -subj /CN=release-test \
  -addext 'subjectAltName=DNS:www.chaimir.io.invalid,DNS:tools.chaimir.io' -out "$tmp/wrong-san" 2>/dev/null
MSYS2_ARG_CONV_EXCL='/CN=' openssl req -x509 -key "$tmp/key" -days 1 -subj /CN=release-test \
  -addext 'subjectAltName=DNS:www.chaimir.io,DNS:tools.chaimir.io' -out "$tmp/expiring" 2>/dev/null
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -out "$tmp/other-key"
openssl pkcs8 -topk8 -in "$tmp/key" -passout pass: -out "$tmp/encrypted-key"
openssl pkcs8 -topk8 -in "$tmp/key" -passout pass: -outform DER -out "$tmp/encrypted-der-key"
openssl x509 -in "$tmp/cert" -outform DER -out "$tmp/der-cert"
if bash deploy/scripts/check-tls-certificate.sh "$tmp/cert" "$tmp/encrypted-der-key" www.chaimir.io 2>/dev/null ||
   bash deploy/scripts/check-tls-certificate.sh "$tmp/der-cert" "$tmp/key" www.chaimir.io 2>/dev/null; then
  echo 'accepted non-PEM TLS material' >&2
  exit 1
fi
(
  cd "$tmp"
  : > ca-index
  printf '01\n' > ca-serial
  cat > ca-config <<'EOF'
[ca]
default_ca = fixture
[fixture]
database = ca-index
serial = ca-serial
new_certs_dir = .
default_md = sha256
policy = subject
[subject]
commonName = supplied
[extensions]
subjectAltName = DNS:www.chaimir.io,DNS:tools.chaimir.io,DNS:www.chaimir.io.invalid,DNS:registry-test.invalid
EOF
  MSYS2_ARG_CONV_EXCL='/CN=' openssl req -new -key key -subj /CN=release-test -out request
  openssl ca -batch -notext -selfsign -config ca-config -extensions extensions -keyfile key -in request -out future-cert \
    -startdate "$(date -u -d '2 days' +%y%m%d%H%M%SZ)" -enddate "$(date -u -d '4 days' +%y%m%d%H%M%SZ)" 2>/dev/null
)
openssl x509 -in "$tmp/future-cert" -checkend 86400 -noout >/dev/null

# Real render above; all discovery, reads and writes below terminate in this double.
kubectl() {
  if [[ $1 == config && $2 == current-context ]]; then printf 'test-release\n'; return; fi
  if [[ $1 == kustomize && ${2##*/} == .site-* ]]; then cat "$fixture_dir/prod-school"; return; fi
  if [[ $1 == kustomize ]]; then cat "$fixture_dir/${2##*/}"; return; fi
  [[ $1 == --context && $2 == test-release ]] || { echo 'wrong context' >&2; return 1; }
  shift 2
  local namespace='' request_timeout=''
  if [[ $1 == --request-timeout=* ]]; then request_timeout=${1#*=}; shift; fi
  if [[ $1 == -n ]]; then namespace=$2; shift 2; fi
  case "$1 $2" in
    'create --dry-run=client') cat ;;
    'get namespace'|'get ingressclass.networking.k8s.io'|'get crd')
      [[ $request_timeout =~ ^([1-9]|10)s$ ]] || return 1
      case $2 in
        namespace) [[ $3 == cert-manager && $# == 3 ]] ;;
        ingressclass.networking.k8s.io)
          [[ $3 == "$expected_ingress_class" && $# == 3 && $FAIL != issuer-ingress-class ]] ;;
        crd) [[ $* == 'get crd clusterissuers.cert-manager.io certificates.cert-manager.io certificaterequests.cert-manager.io' ]] ;;
      esac ;;
    'wait --for=condition=Available')
      [[ $namespace == cert-manager && $request_timeout =~ ^([1-9]|10)s$ && $4 =~ ^--timeout=[1-9][0-9]*s$ &&
        $3 =~ ^deployment/(cert-manager|cert-manager-cainjector|cert-manager-webhook)$ && $FAIL != issuer-controller-unavailable ]] ;;
    'get deployment.apps/chaimir-backend')
      [[ $namespace == chaimir-system && $request_timeout == 10s && $# == 5 && $3 == --ignore-not-found && $4 == -o && $5 == name ]] || return 1
      case $FAIL in
        old-backend) echo deployment.apps/chaimir-backend ;;
        old-backend-read) return 1 ;;
      esac ;;
    'get pods')
      [[ $namespace == chaimir-system && $request_timeout == 10s && $* == 'get pods -l app.kubernetes.io/name=chaimir-backend -o json' ]] || return 1
      case $FAIL in
        old-replica) echo '{"items":[{"metadata":{"ownerReferences":[{"controller":true,"apiVersion":"apps/v1","kind":"ReplicaSet","name":"chaimir-backend-old"}]}}]}' ;;
        pods-read) return 1 ;;
        *) echo '{"items":[]}' ;;
      esac ;;
    'get deployment.apps/'*)
      [[ $namespace == cert-manager && $request_timeout =~ ^([1-9]|10)s$ && $3 == -o && $4 == json ]] || return 1
      [[ $2 =~ ^deployment.apps/(cert-manager|cert-manager-cainjector|cert-manager-webhook)$ ]] || return 1
      jq -cn --arg name "${2#*/}" --arg fail "$FAIL" '
        ("image@sha256:" + ("a" * 64)) as $digest |
        {apiVersion:"apps/v1",kind:"Deployment",metadata:{name:$name,namespace:"cert-manager",generation:2},
          status:{observedGeneration:2,conditions:[{type:"Available",status:"True"}]},
          spec:{template:{spec:{containers:[{image:$digest}]}}}} |
        if $fail == "issuer-controller-image" then .spec.template.spec.initContainers = [{image:"image:tag"}]
        elif $fail == "issuer-controller-stale" then .status.observedGeneration = 1 else . end' ;;
    'get clusterissuers.v1.cert-manager.io')
      [[ $namespace == '' && $request_timeout =~ ^([1-9]|10)s$ && $3 == "$expected_issuer" && $4 == -o && $5 == json ]] || return 1
      printf 'issuer:%s\n' "$3" >> "$trace"
      [[ $FAIL != issuer-read ]] || { echo SECRET_MARKER >&2; return 1; }
      jq -cn --arg issuer "$3" --arg fail "$FAIL" '
        {apiVersion:"cert-manager.io/v1",kind:"ClusterIssuer",metadata:{name:$issuer,generation:2},
          status:{conditions:[{type:"Ready",status:"True",observedGeneration:2}]}} |
        if $fail == "issuer-stale" then .status.conditions[0].observedGeneration = 1 | .status.observedGeneration = 2
        elif $fail == "issuer-missing-generation" then del(.status.conditions[0].observedGeneration)
        elif $fail == "issuer-not-ready" then .status.conditions[0].status = "False"
        elif $fail == "issuer-conflicting-status" then .status.conditions += [{type:"Ready",status:"False",observedGeneration:2}]
        elif $fail == "issuer-deleting" then .metadata.deletionTimestamp = "2026-01-01T00:00:00Z"
        else . end' ;;
    'apply --dry-run=server')
      printf 'policy:dryrun\n' >> "$trace"
      [[ $FAIL != policy-dryrun ]] || { echo SECRET_MARKER >&2; return 1; }
      # Server defaulting need not return the generation from the real apply.
      jq -c '.items[] | .metadata.generation=7 | .spec.mode="enforce"' ;;
    'apply -f')
      local objects
      objects=$(cat)
      jq -er '.items | map(.kind) | unique | ("apply:" + join(","))' <<< "$objects" | tr -d '\r' >> "$trace"
      if jq -e 'any(.items[]; .kind == "ClusterImagePolicy")' <<< "$objects" >/dev/null; then
        [[ $FAIL != policy-apply ]] || { echo SECRET_MARKER >&2; return 1; }
        jq -c '.items[] | .spec.mode="enforce" | .metadata.uid=("uid-" + .metadata.name) |
          .metadata.generation=2 | .status={observedGeneration:1,conditions:[{type:"Ready",status:"True"}]}' <<< "$objects" > "$fixture_dir/policies"
        if [[ $FAIL == policy-list ]]; then jq -sc '{apiVersion:"v1",kind:"List",items:.}' "$fixture_dir/policies"; else cat "$fixture_dir/policies"; fi
        return
      fi
      if [[ ${*: -2} == '-o json' ]]; then
        jq -c '.items[] | if .kind == "ExternalSecret" then
          .metadata.uid = ("uid-" + .metadata.namespace + "-" + .metadata.name) |
          .metadata.generation = 1 | .metadata.resourceVersion = "1" |
          .status = {refreshTime:"2026-01-01T00:00:00Z",conditions:[{type:"Ready",status:"True"}]} else . end' <<< "$objects" > "$fixture_dir/applied"
        if [[ $FAIL == secret-list ]]; then jq -sc '{apiVersion:"v1",kind:"List",items:.}' "$fixture_dir/applied"; else cat "$fixture_dir/applied"; fi
      fi ;;
    'annotate externalsecret')
      [[ $FAIL != secret-native ]] || { echo 'SECRET_MARKER' >&2; return 1; }
      if [[ $FAIL == secret-rv-recover && ! -f "$fixture_dir/conflict" ]]; then
        : > "$fixture_dir/conflict"; return 1
      fi
      [[ $5 == --overwrite && $6 == --resource-version=* ]] || return 1
      printf '%s' "${4#force-sync=}" > "$fixture_dir/token-$namespace-$3"
      printf 'sync:%s\n' "$3" >> "$trace" ;;
    'get externalsecret')
      local token reads=0 changed=false first=''
      token=$(cat "$fixture_dir/token-$namespace-$3" 2>/dev/null || true)
      if [[ -f "$fixture_dir/reads-$namespace-$3" ]]; then reads=$(cat "$fixture_dir/reads-$namespace-$3"); fi
      if [[ -f "$fixture_dir/cross-change" ]]; then
        first=$(jq -sr '[.[] | select(.kind == "ExternalSecret")][0] | .metadata.namespace + "/" + .metadata.name' "$fixture_dir/applied")
        if [[ $namespace/$3 == "$first" ]]; then changed=true; fi
      fi
      if [[ $FAIL == secret-invalid ]]; then echo 'not-json-SECRET_MARKER'; return; fi
      jq -c --arg ns "$namespace" --arg n "$3" --arg token "$token" --arg fail "$FAIL" --argjson reads "$reads" --argjson changed "$changed" '
        select(.kind == "ExternalSecret" and .metadata.namespace == $ns and .metadata.name == $n) |
        if $token != "" then .metadata.annotations["force-sync"]=$token else . end |
        if $fail == "secret-rv-recover" then .metadata.resourceVersion="2" else . end |
        if $fail == "secret-concurrent" then .metadata.generation=2 else . end |
        if $fail == "secret-trigger" then .metadata.annotations["force-sync"]="other" else . end |
        if $fail != "secret-stale" and $fail != "secret-same-second" and
          ($fail != "secret-same-recover" or ($token | endswith("-0") | not)) and
          ($fail != "secret-old-multiround" or $reads >= 3) then .status.refreshTime="2026-01-01T00:00:01Z" else . end |
        if $fail == "secret-not-ready" then .status.conditions[0].status="False" else . end |
        if $changed and $fail == "secret-cross-token" then .metadata.annotations["force-sync"]="other" else . end |
        if $changed and $fail == "secret-cross-spec" then .spec.refreshInterval="1s" else . end
      ' "$fixture_dir/applied" ;;
    'get SecretStore'|'get ClusterSecretStore')
      if [[ $FAIL == secret-late ]]; then : > "$fixture_dir/late-query"; command sleep 13; fi
      jq -nc --arg fail "$FAIL" '{metadata:{},status:{conditions:[{type:"Ready",status:(if $fail == "secret-store" then "False" else "True" end)}]}}' ;;
    'get clusterimagepolicy')
      local reads=0
      if [[ -f "$fixture_dir/policy-reads-$3" ]]; then reads=$(cat "$fixture_dir/policy-reads-$3"); fi
      reads=$((reads + 1)); printf '%s' "$reads" > "$fixture_dir/policy-reads-$3"
      printf 'policy:get:%s\n' "$3" >> "$trace"
      [[ $FAIL != policy-native ]] || { echo SECRET_MARKER >&2; return 1; }
      if [[ $FAIL == policy-late ]]; then : > "$fixture_dir/policy-late-query"; command sleep 9; fi
      jq -c --arg name "$3" --arg fail "$FAIL" --argjson reads "$reads" '
        select(.metadata.name == $name) |
        if $fail != "policy-old" and ($fail != "policy-recover" or $reads >= 3) then .status.observedGeneration=2 else . end |
        if $fail == "policy-missing-observed" then del(.status.observedGeneration) else . end |
        if $fail == "policy-false" then .status.conditions[0].status="False" else . end |
        if $fail == "policy-uid" then .metadata.uid="other" else . end |
        if $fail == "policy-generation" then .metadata.generation=3 else . end |
        if $fail == "policy-spec" or ($fail == "policy-cross" and $reads >= 2 and $name == "chaimir-require-signed-images") then .spec.mode="warn" else . end |
        if $fail == "policy-deleting" then .metadata.deletionTimestamp="2026-11-30T00:00:00Z" else . end
      ' "$fixture_dir/policies" ;;
    'rollout status'|'wait --for=condition=Ready')
      if [[ ${3:-} == deployment/policy-controller-webhook ]]; then
        [[ $namespace == cosign-system ]] || return 1
        printf 'policy:webhook\n' >> "$trace"
        [[ $FAIL != policy-rollout ]] || { echo SECRET_MARKER >&2; return 1; }
        return
      fi
      jq -er --arg op "$1" '.items | map(.kind) | unique | ($op + ":" + join(","))' | tr -d '\r' >> "$trace"
      if [[ $FAIL == app-rollout ]] && grep -Fxq 'rollout:Deployment,StatefulSet' "$trace"; then return 1; fi ;;
    'create -n')
      [[ $3 == chaimir-system ]] || { printf 'invalid namespace: %q\n' "$3" >&2; return 1; }
      if [[ $FAIL == secret-old-multiround ]]; then
        [[ $(cat "$fixture_dir/reads-chaimir-system-chaimir-secret") -ge 3 && $(grep -c '^sync:' "$trace") == 2 ]] || return 1
      fi
      [[ ${*: -2} == '-o json' && $request_timeout == 30s ]] || return 1
      local name cmd uid
      cat > "$fixture_dir/job"
      name=$(jq -ej 'select(.kind == "Job" and .metadata.name == null and .metadata.namespace == "chaimir-system") | .metadata.generateName' "$fixture_dir/job") || return 1
      cmd=$(jq -ej '.spec.template.spec.containers[0].args | select(length == 1) | first' "$fixture_dir/job") || return 1
      printf '%s' "$cmd" > "$fixture_dir/cmd"
      printf 'create:%s\n' "$cmd" >> "$trace"
      name+=$RANDOM
      uid="uid-$name"
      jq -ce --arg name "$name" --arg uid "$uid" '
        .metadata.name = $name | .metadata.uid = $uid
      ' "$fixture_dir/job" > "$fixture_dir/created" || return 1
      if [[ $FAIL == job-no-uid ]]; then jq -c 'del(.metadata.uid)' "$fixture_dir/created"; else cat "$fixture_dir/created"; fi
      ;;
    'get job.batch/'*)
      [[ $namespace == chaimir-system && $3 == -o && $4 == json && $request_timeout =~ ^([1-9]|10)s$ ]] || return 1
      [[ $2 == "job.batch/$(jq -er '.metadata.name' "$fixture_dir/created" | tr -d '\r')" ]] || return 1
      local cmd state=complete
      cmd=$(cat "$fixture_dir/cmd")
      if [[ $FAIL == job-pending && ! -f "$fixture_dir/reads-job" ]]; then
        : > "$fixture_dir/reads-job"
        state=pending
      elif [[ $FAIL == "$cmd" ]]; then
        state=failed
      fi
      printf 'wait:%s\n' "$cmd" >> "$trace"
      [[ $FAIL != job-read-error ]] || { echo SECRET_MARKER >&2; return 1; }
      jq -ce --arg state "$state" --arg failure "$FAIL" '
        .status.conditions = (if $state == "pending" then
          [{type:"Failed",status:"False"},{type:"SuccessCriteriaMet",status:"True"}]
          elif $state == "failed" then [{type:"Failed",status:"True",message:"SECRET_MARKER"}]
          else [{type:"Complete",status:"True"}] end)
        | .status.failed = 1
        | if $failure == "job-replaced" then .metadata.uid = "other-uid"
          elif $failure == "job-deleting" then .metadata.deletionTimestamp = "2026-01-01T00:00:00Z"
          elif $failure == "job-conflicting" then .status.conditions += [{type:"Failed",status:"True"}]
          else . end
      ' "$fixture_dir/created" ;;
    'get secret')
      if [[ ${*: -1} == go-template=* ]]; then
        local reads=0 first=''
        if [[ -f "$fixture_dir/reads-$namespace-$3" ]]; then reads=$(cat "$fixture_dir/reads-$namespace-$3"); fi
        reads=$((reads + 1)); printf '%s' "$reads" > "$fixture_dir/reads-$namespace-$3"
        if [[ $FAIL == secret-cross-token || $FAIL == secret-cross-spec ]]; then
          first=$(jq -sr '[.[] | select(.kind == "ExternalSecret")][0] | .metadata.namespace + "/" + .spec.target.name' "$fixture_dir/applied")
          if [[ $namespace/$3 != "$first" && -f "$fixture_dir/reads-${first/\//-}" ]]; then : > "$fixture_dir/cross-change"; fi
        fi
        if [[ $FAIL == secret-missing-recover && $reads == 1 ]]; then return; fi
        jq -c --arg ns "$namespace" --arg n "$3" --arg fail "$FAIL" '
          select(.kind == "ExternalSecret" and .metadata.namespace == $ns and .spec.target.name == $n) |
          {metadata:{uid:"target-uid",deletionTimestamp:($fail == "secret-deleting"),marker:(if $fail == "secret-marker" then "old" else .spec.target.template.metadata.annotations["chaimir.io/release-sync"] end),
            ownerReferences:[{kind:"ExternalSecret",controller:true,uid:(if $fail == "secret-owner" then "other" else .metadata.uid end)}]},
           type:(if $fail == "secret-type" then "wrong" else (.spec.target.template.type // "Opaque") end),
           keys:([""] + [.spec.data[].secretKey] + (if $fail == "secret-extra" then ["RETIRED"] else [] end))}
        ' "$fixture_dir/applied" | jq -c --arg fail "$FAIL" --argjson reads "$reads" '
          if $fail == "secret-delayed-recover" and $reads == 1 then .metadata.marker="old" else . end'
        return
      fi
      [[ $namespace == "$expected_tls_namespace" ]] || return 1
      printf 'tls:%s\n' "$3" >> "$trace"
      [[ $FAIL != tls ]] || return 1
      [[ $3 == "$expected_tls_secret" && $4 == -o && $5 == json ]] || return 1
      local cert=$tls_cert key=key type=kubernetes.io/tls
      case "$FAIL" in
        wrong-san|expiring|future-cert) cert=$FAIL ;;
        wrong-key) key=other-key ;;
        encrypted-key) key=$FAIL ;;
        wrong-secret-type) type=Opaque ;;
        tls-late) SECONDS=$((SECONDS + 301)) ;;
      esac
      jq -n --arg ns "$namespace" --arg name "$3" --arg fail "$FAIL" --arg type "$type" \
        --arg cert "$(base64 -w0 "$fixture_dir/$cert")" --arg key "$(base64 -w0 "$fixture_dir/$key")" '
        {apiVersion:"v1",kind:"Secret",metadata:{namespace:$ns,name:$name},
         type:$type,data:{"tls.crt":$cert,"tls.key":$key}}
        | if $fail == "tls-deleting" then .metadata.deletionTimestamp = "2026-01-01T00:00:00Z"
          elif $fail == "wrong-tls-namespace" then .metadata.namespace = "unrelated"
          else . end' ;;
    *) echo "unexpected kubectl: $*" >&2; return 1 ;;
  esac
}
sleep() {
  if [[ $FAIL == policy-recover || $FAIL == job-pending ]]; then return; fi
  if [[ $FAIL == secret-same-recover || $FAIL == secret-old-multiround || $FAIL == secret-delayed-recover || $FAIL == secret-missing-recover ]]; then command sleep 2; return; fi
  echo 'test stopped polling' >&2; return 1
}
export -f kubectl sleep

scenario() {
  local overlay=$1 expected=$2 result=ok
  export FAIL=$3
  shift 3
  : > "$trace"
  rm -f -- "$fixture_dir"/token-*
  rm -f -- "$fixture_dir"/reads-*
  rm -f -- "$fixture_dir"/policy-reads-*
  rm -f -- "$fixture_dir/conflict"
  rm -f -- "$fixture_dir/cross-change" "$fixture_dir/late-query"
  if [[ $overlay == prod-school ]]; then set -- --school-profile "$tmp/school.json" "$@"; fi
  (cd -- "$repo" && bash deploy/scripts/release.sh "deploy/overlays/$overlay" "$@") > "$tmp/output" 2>&1 || result=error
  if [[ $result != "$expected" ]]; then cat "$tmp/output" >&2; exit 1; fi
  if grep -q SECRET_MARKER "$tmp/output"; then cat "$tmp/output" >&2; exit 1; fi
  echo "PASS $overlay ${*:-refresh} (expected $expected${FAIL:+ at $FAIL})"
}
check_jobs() {
  local events
  events=$(grep -E '^(create|wait):(migrate-and-seed|seed-acceptance)$' "$trace" | paste -sd ' ' -)
  [[ $events == "$1" ]] || { cat "$trace" >&2; exit 1; }
}
no_app() { if grep -Eq '^apply:.*(Deployment|CronJob|HorizontalPodAutoscaler)' "$trace"; then cat "$trace" >&2; exit 1; fi; }
init='create:migrate-and-seed wait:migrate-and-seed'
seed='create:seed-acceptance wait:seed-acceptance'
cp "$tmp/acceptance" "$tmp/images-original"
jq -c 'if .kind == "StatefulSet" and .metadata.name == "clamav" then
  .spec.template.spec.containers[0].image |= sub("@sha256:.*"; ":placeholder") else . end' "$tmp/images-original" > "$tmp/acceptance"
scenario acceptance error ''
[[ ! -s $trace ]]
grep -Fq 'StatefulSet/clamav/clamav: infra/clamav' "$tmp/output" || { cat "$tmp/output" >&2; exit 1; }
cp "$tmp/images-original" "$tmp/acceptance"

# Exercise the actual release gate with mutations of the four rendered overlays.
budget_mutation() {
  local env=$1 mutation=$2 expected=$3 message=$4
  cp "$tmp/$env" "$tmp/budget-original"
  jq -cs "
    def backend: .[] | select(.kind == \"StatefulSet\" and .metadata.name == \"chaimir-backend\");
    def server: backend | .spec.template.spec.containers[] | select(.name == \"server\");
    def hpa: .[] | select(.kind == \"HorizontalPodAutoscaler\" and .spec.scaleTargetRef.name == \"chaimir-backend\");
    def backend_config:
      (server | .envFrom[0].configMapRef.name) as \$ref |
      .[] | select(.kind == \"ConfigMap\" and .metadata.name == \$ref and .metadata.namespace == \"chaimir-system\");
    ($mutation) | .[]
  " "$tmp/budget-original" > "$tmp/$env"
  scenario "$env" "$expected" ''
  grep -Fq "$message" "$tmp/output" || { cat "$tmp/output" >&2; exit 1; }
  if [[ $expected == error ]]; then [[ ! -s $trace ]] || { cat "$trace" >&2; exit 1; }; fi
  cp "$tmp/budget-original" "$tmp/$env"
}
over_budget='PostgreSQL connection budget exceeded:'
budget_mutation acceptance '(backend | .spec.replicas) = 24' error "$over_budget replicas=24,"
budget_mutation staging '(backend_config | .data.PG_DATABASE_MAX_CONNECTIONS) = "35"' error "$over_budget replicas=2,"
budget_mutation prod-saas '(hpa | .spec.maxReplicas) = 24' error "$over_budget replicas=24,"
budget_mutation prod-saas '(backend | .spec.replicas) = 24' error "$over_budget replicas=24,"
budget_mutation prod-school '(backend_config | .data.PG_PRIV_MAX_CONNS) = "69"' error "$over_budget replicas=2,"
budget_mutation prod-school '(backend_config | .data.PG_DATABASE_MAX_CONNECTIONS) = "36"' ok 'replicas=2, total=36/36'
budget_mutation prod-saas 'hpa |= (.spec.scaleTargetRef.name = "other-deployment" | .spec.maxReplicas = 999)' ok 'replicas=3, total=39/100'
budget_mutation prod-saas '. + [hpa | .metadata.name = "duplicate-autoscaler"]' error 'expected exactly one HPA targeting the backend StatefulSet'
budget_mutation acceptance 'del(backend | .spec.replicas)' error 'invalid integer: backend StatefulSet replicas'
budget_mutation acceptance '(server | .envFrom[0].configMapRef.name) = "missing"' error 'expected exactly one referenced backend ConfigMap'
budget_mutation acceptance '. + [backend_config]' error 'expected exactly one referenced backend ConfigMap'
budget_mutation acceptance '(server | .envFrom) += [{secretRef: {name: "other"}}]' error 'expected exactly one backend envFrom source'
budget_mutation acceptance '(server | .envFrom[0].prefix) = "OTHER_"' error 'expected a required, unprefixed backend ConfigMap reference'
budget_mutation acceptance '(server | .envFrom[0].configMapRef.optional) = true' error 'expected a required, unprefixed backend ConfigMap reference'
budget_mutation acceptance '(server | .env) += [{name: "PG_APP_MAX_CONNS", value: "1"}]' error 'backend env overrides PostgreSQL budget: PG_APP_MAX_CONNS'
budget_mutation acceptance 'del(backend_config | .data.PG_RESERVED_CONNECTIONS)' error 'invalid integer: PG_RESERVED_CONNECTIONS'
budget_mutation acceptance '(backend_config | .data.PG_CONNECTION_SAFETY_MARGIN) = "10\n"' error 'invalid integer: PG_CONNECTION_SAFETY_MARGIN'
budget_mutation acceptance '(backend_config | .data.PG_APP_MAX_CONNS) = "2147483648"' error 'invalid integer: PG_APP_MAX_CONNS'
budget_mutation acceptance '(backend_config | .data) |= (.PG_APP_MAX_CONNS = "0" | .PG_PRIV_MAX_CONNS = "0")' error 'invalid integer: PG_APP_MAX_CONNS'
budget_mutation acceptance '(backend | .spec.replicas) = 1022 | (backend_config | .data.PG_APP_MAX_CONNS) = "2147483647"' error "$over_budget replicas=1022,"
budget_mutation acceptance '(backend | .spec.ordinals.start) = 1022' error 'overlap reserved Snowflake nodes'
budget_mutation prod-saas '(hpa | .spec.scaleTargetRef.kind) = "Deployment"' error 'invalid backend HPA target'
budget_mutation staging '(server | .env[] | select(.name == "SNOWFLAKE_NODE_ID")) |= {name: .name, value: "1"}' error 'Snowflake node must use the Pod index'
budget_mutation staging '(backend_config | .data.SNOWFLAKE_NODE_ID) = "1"' error 'shared ConfigMap contains a Snowflake node'
for failure in old-backend old-backend-read old-replica pods-read; do
  scenario staging error "$failure"
  [[ ! -s $trace ]]
done

for failure in issuer-read issuer-stale issuer-missing-generation issuer-not-ready issuer-conflicting-status issuer-deleting \
  issuer-ingress-class issuer-controller-unavailable issuer-controller-image issuer-controller-stale; do
  scenario prod-saas error "$failure"
  if grep -Eq '^(apply:|create:|policy:)' "$trace"; then cat "$trace" >&2; exit 1; fi
  case "$failure" in
    issuer-ingress-class|issuer-controller-*) [[ ! -s $trace ]] ;;
    *) [[ $(cat "$trace") == "issuer:$expected_issuer" ]] ;;
  esac
  grep -Fq 'prod-saas 证书前置检查失败:' "$tmp/output"
done
binding_filter="$repo/deploy/scripts/ingress-tls-binding.jq"
for env in acceptance staging prod-saas prod-school; do
  jq -ces --argjson requireClusterIssuer false -f "$binding_filter" "$tmp/$env" |
    jq -e 'keys == ["hosts", "namespace", "secret"] and (.hosts | length > 0)' >/dev/null
done
jq -ces --argjson requireClusterIssuer true -f "$binding_filter" "$tmp/prod-saas" |
  jq -e --arg issuer "$expected_issuer" --arg class "$expected_ingress_class" '
    .clusterIssuer == $issuer and .ingressClass == $class and
    .namespace == "chaimir-system" and .secret == "chaimir-tls" and
    .hosts == ["tools.chaimir.io", "www.chaimir.io"]' >/dev/null
echo 'PASS rendered TLS binding projects one Secret and selects an issuer only for external issuance'
cp "$tmp/prod-saas" "$tmp/prod-saas-original"
for mutation in 'del(.metadata.annotations["cert-manager.io/cluster-issuer"])' \
  '.metadata.annotations["cert-manager.io/issuer"]="conflicting"' '.spec.ingressClassName="--invalid"'; do
  jq -c "if .kind == \"Ingress\" then $mutation else . end" "$tmp/prod-saas-original" > "$tmp/prod-saas"
  scenario prod-saas error ''
  [[ ! -s $trace ]]
  grep -Fq '渲染结果必须声明唯一有效的 ClusterIssuer 和 IngressClass 引用' "$tmp/output"
done
jq -c 'if .kind == "Ingress" then
  .metadata.annotations["cert-manager.io/cluster-issuer"] = "duplicate-issuer" else . end' \
  "$tmp/prod-saas-original" > "$tmp/prod-saas"
scenario prod-saas error ''
[[ ! -s $trace ]]
grep -Fq '渲染结果必须声明唯一有效的 ClusterIssuer 和 IngressClass 引用' "$tmp/output"
jq -c 'if .kind == "Ingress" and (.metadata.annotations["cert-manager.io/cluster-issuer"] | not) then
  .metadata.annotations["cert-manager.io/issuer"] = "other-issuer" else . end' \
  "$tmp/prod-saas-original" > "$tmp/prod-saas"
scenario prod-saas error ''
[[ ! -s $trace ]]
grep -Fq '渲染结果必须声明唯一有效的 ClusterIssuer 和 IngressClass 引用' "$tmp/output"
jq -c 'if .kind == "Ingress" and .metadata.annotations["cert-manager.io/cluster-issuer"] then
  .metadata.annotations["cert-manager.io/cluster-issuer"] = "release-issuer" | .spec.ingressClassName = "release-ingress"
  else . end' "$tmp/prod-saas-original" > "$tmp/prod-saas"
expected_issuer=release-issuer expected_ingress_class=release-ingress scenario prod-saas ok ''
[[ $(head -1 "$trace") == issuer:release-issuer && $(grep -c '^issuer:' "$trace") == 1 ]]
cp "$tmp/prod-saas-original" "$tmp/prod-saas"
for env in acceptance staging prod-saas prod-school; do
  scenario "$env" ok ''
  case "$env" in
    acceptance) budget_summary='replicas=1, total=33/100' ;;
    staging|prod-school) budget_summary='replicas=2, total=36/100' ;;
    prod-saas) budget_summary='replicas=20, total=90/100' ;;
  esac
  grep -Fq "PostgreSQL connection budget: $budget_summary" "$tmp/output"
  check_jobs "$init"
  [[ $(tail -1 "$trace") == rollout:Deployment,StatefulSet ]]
  expected_start='policy:webhook policy:dryrun apply:ClusterImagePolicy'
  if [[ $env == prod-saas ]]; then expected_start="issuer:$expected_issuer $expected_start"; fi
  [[ $(head -n "$(wc -w <<< "$expected_start")" "$trace" | paste -sd ' ' -) == "$expected_start" ]]
  [[ $(grep -c '^apply:.*ClusterImagePolicy' "$trace") == 1 ]]
done
scenario staging ok job-pending
check_jobs "$init wait:migrate-and-seed"
for failure in job-replaced job-deleting job-read-error job-no-uid job-conflicting; do
  scenario acceptance error "$failure" --seed-acceptance
  no_app
  if [[ $failure == job-no-uid ]]; then check_jobs 'create:migrate-and-seed'; else check_jobs "$init"; fi
  if grep -q '^tls:' "$trace"; then cat "$trace" >&2; exit 1; fi
  case "$failure" in
    job-replaced|job-deleting) grep -Fq '本次初始化 Job 已删除或身份失效' "$tmp/output" ;;
    job-read-error) grep -Fq '无法读取本次初始化 Job' "$tmp/output" ;;
    job-no-uid) grep -Fq '无法确认本次初始化 Job 身份或时限' "$tmp/output" ;;
    job-conflicting) grep -Fq '本次初始化 Job 已失败' "$tmp/output" ;;
  esac
done
for recovery in policy-recover policy-list; do
  scenario staging ok "$recovery"
  check_jobs "$init"
done
for failure in policy-rollout policy-dryrun policy-apply policy-native policy-old policy-missing-observed policy-false policy-uid policy-generation policy-spec policy-deleting; do
  scenario staging error "$failure"
  if grep -Eq '^(create:|apply:.*(ExternalSecret|StatefulSet|Deployment))' "$trace"; then cat "$trace" >&2; exit 1; fi
done
# Exercise all shared modes without release: initial webhook check needs no live policy.
jq -sc '{apiVersion:"v1",kind:"List",items:[.[] | select(.kind == "ClusterImagePolicy")]}' "$tmp/staging" > "$tmp/policy-input"
export FAIL=''
: > "$trace"
rm -f -- "$fixture_dir/policies"
bash deploy/scripts/check-image-policy.sh test-release webhook "$tmp/policy-input"
[[ $(paste -sd ' ' "$trace") == 'policy:webhook policy:dryrun' ]]
[[ ! -f "$fixture_dir/policies" ]]
bash deploy/scripts/check-image-policy.sh test-release apply "$tmp/policy-input"
bash deploy/scripts/check-image-policy.sh test-release check "$tmp/policy-input"
jq -c '.spec.mode="warn"' "$fixture_dir/policies" > "$tmp/warn-policy"
cp "$tmp/warn-policy" "$fixture_dir/policies"
if bash deploy/scripts/check-image-policy.sh test-release check "$tmp/policy-input" > "$tmp/output" 2>&1; then
  echo 'warn policy accepted by recovery check' >&2; exit 1
fi
bash deploy/scripts/check-image-policy.sh test-release apply "$tmp/policy-input"
jq -se 'all(.[]; .spec.mode == "enforce")' "$fixture_dir/policies" >/dev/null
# The second complete round must detect first-policy mutation in a multi-policy set.
cp "$tmp/staging" "$tmp/policy-original"
jq -c '., (select(.kind == "ClusterImagePolicy") | .metadata.name="zz-second-policy")' "$tmp/policy-original" > "$tmp/staging"
scenario staging error policy-cross
[[ $(grep -c '^policy:get:' "$trace") -ge 3 ]]
if grep -Eq '^(create:|apply:.*ExternalSecret)' "$trace"; then cat "$trace" >&2; exit 1; fi
cp "$tmp/policy-original" "$tmp/staging"
export FAIL=policy-late
if bash deploy/scripts/check-image-policy.sh test-release apply "$tmp/policy-input" 8 > "$tmp/output" 2>&1; then
  echo 'late policy success accepted' >&2; exit 1
fi
[[ -f "$fixture_dir/policy-late-query" ]]
if grep -q '当前签名准入策略已就绪' "$tmp/output"; then exit 1; fi
echo 'PASS shared policy modes, current generation, final recheck and deadline'
for recovery in secret-same-recover secret-old-multiround secret-delayed-recover secret-missing-recover secret-list secret-rv-recover; do
  scenario staging ok "$recovery"
  check_jobs "$init"
  if [[ $recovery == secret-same-recover || $recovery == secret-old-multiround ]]; then
    [[ $(grep -c '^sync:' "$trace") == 2 ]]
  else
    [[ $(grep -c '^sync:' "$trace") == 1 ]]
  fi
done
for failure in secret-cross-token secret-cross-spec; do
  scenario acceptance error "$failure"
  [[ -f "$fixture_dir/cross-change" ]]
  no_app
  if grep -Eq '^(create:|apply:.*StatefulSet)' "$trace"; then cat "$trace" >&2; exit 1; fi
done
# The injection must preserve the two ESO metadata modes, including a custom type.
cp "$tmp/staging" "$tmp/metadata-original"
jq -c 'if .kind == "ExternalSecret" then del(.spec.target.template) |
  .metadata.labels["test-inherited"]="keep" | .metadata.annotations["test-inherited"]="keep" else . end' "$tmp/metadata-original" > "$tmp/staging"
scenario staging ok ''
jq -se 'any(.[]; .kind == "ExternalSecret" and
  .spec.target.template.metadata.labels["test-inherited"] == "keep" and
  .spec.target.template.metadata.annotations["test-inherited"] == "keep" and
  (.spec.target.template.metadata.annotations["chaimir.io/release-sync"] | test("^[a-f0-9]{32}$")))' "$fixture_dir/applied" >/dev/null
jq -c 'if .kind == "ExternalSecret" then .metadata.labels["test-inherited"]="ignore" |
  .spec.target.template={type:"example.com/custom",metadata:{labels:{"test-custom":"keep"},annotations:{"test-custom":"keep"}}} else . end' "$tmp/metadata-original" > "$tmp/staging"
scenario staging ok ''
jq -se 'any(.[]; .kind == "ExternalSecret" and .spec.target.template.type == "example.com/custom" and
  .spec.target.template.metadata.labels["test-custom"] == "keep" and
  .spec.target.template.metadata.labels["test-inherited"] == null and
  .spec.target.template.metadata.annotations["test-custom"] == "keep" and
  (.spec.target.template.metadata.annotations["chaimir.io/release-sync"] | test("^[a-f0-9]{32}$")))' "$fixture_dir/applied" >/dev/null
cp "$tmp/metadata-original" "$tmp/staging"
echo 'PASS inherited and explicit template metadata/type preserved'
for failure in secret-stale secret-same-second secret-owner secret-type secret-marker secret-extra secret-deleting secret-concurrent secret-trigger secret-not-ready secret-store secret-native secret-invalid; do
  scenario staging error "$failure"
  no_app
  if grep -Eq '^(create:|apply:.*StatefulSet)' "$trace"; then cat "$trace" >&2; exit 1; fi
done
# Exercise the deadline in the production waiter, rather than replacing its clock.
# The previous successful apply fixture is independent of the helper's timeout.
scenario staging ok ''
plans=$(jq -sc '{foundation:.}' "$tmp/staging" | jq -c -f deploy/scripts/release-secret-plan.jq)
applied=$(jq -sc '[.[] | select(.kind == "ExternalSecret")]' "$fixture_dir/applied")
marker=$(jq -r '.[0].spec.target.template.metadata.annotations["chaimir.io/release-sync"]' <<< "$applied")
rm -f -- "$fixture_dir"/token-*
export FAIL=secret-late
if bash deploy/scripts/wait-release-secrets.sh test-release "$plans" "$applied" "$marker" 12 > "$tmp/output" 2>&1; then
  echo 'late matching response was accepted' >&2; exit 1
fi
[[ -f "$fixture_dir/late-query" ]] || { echo 'deadline test never reached the delayed lookup' >&2; cat "$tmp/output" >&2; exit 1; }
if grep -q '本次发布密钥映射已协调' "$tmp/output"; then exit 1; fi
echo 'PASS late matching response cannot pass deadline'
cp "$tmp/staging" "$tmp/secret-preflight-original"
for mutation in '.spec.refreshPolicy="CreatedOnce"' '.spec.refreshInterval="0s"' '.spec.dataFrom=[{extract:{key:"x"}}]' '.spec.target.creationPolicy="Merge"'; do
  jq -c "if .kind == \"ExternalSecret\" then $mutation else . end" "$tmp/secret-preflight-original" > "$tmp/staging"
  scenario staging error ''
  [[ ! -s $trace ]]
done
cp "$tmp/secret-preflight-original" "$tmp/staging"
scenario acceptance ok '' --seed-acceptance
check_jobs "$init $seed"
[[ $(grep -E '^(rollout:Deployment,StatefulSet|create:seed-acceptance|wait:seed-acceptance)$' "$trace" | paste -sd ' ' -) == "rollout:Deployment,StatefulSet $seed" ]]
scenario acceptance error app-rollout --seed-acceptance
check_jobs "$init"
for failure in migrate-and-seed tls tls-late tls-deleting wrong-tls-namespace wrong-secret-type wrong-san wrong-key expiring future-cert encrypted-key seed-acceptance; do
  scenario acceptance error "$failure" --seed-acceptance
  if [[ $failure == seed-acceptance ]]; then
    grep -Fxq 'rollout:Deployment,StatefulSet' "$trace"
    check_jobs "$init $seed"
  else
    no_app
    check_jobs "$init"
  fi
  if [[ $failure == migrate-and-seed || $failure == seed-acceptance ]]; then
    grep -Fq '本次初始化 Job 已失败' "$tmp/output"
  fi
  if [[ $failure == tls-late ]]; then
    grep -Fq '等待 TLS Secret chaimir-system/chaimir-tls 超时' "$tmp/output"
    if grep -Fq 'TLS Secret chaimir-system/chaimir-tls 已就绪' "$tmp/output"; then exit 1; fi
  fi
  if [[ $failure == tls-deleting || $failure == wrong-tls-namespace ]]; then
    grep -Fxq 'tls:chaimir-tls' "$trace"
    grep -Fq '未通过对象身份、状态或证书材料校验' "$tmp/output"
  fi
done
scenario staging error '' --seed-acceptance
[[ ! -s $trace ]]
cp "$tmp/staging" "$tmp/staging-original"
jq -c 'if .kind == "Ingress" then
  .metadata.namespace = "project-edge"
  | .spec.tls[] |= (.secretName = "release-tls" | .hosts[0] = "www.chaimir.io.invalid")
  | .spec.rules[0].host = "www.chaimir.io.invalid" else . end' "$tmp/staging-original" > "$tmp/staging"
export expected_tls_namespace=project-edge expected_tls_secret=release-tls
tls_cert=wrong-san scenario staging ok ''
[[ $(grep -c '^tls:release-tls$' "$trace") == 1 ]]
check_jobs "$init"
scenario staging error ''
[[ $(grep -c '^tls:release-tls$' "$trace") == 1 ]]
no_app
local_hosts=(www.chaimir.io.invalid www.chaimir.io tools.chaimir.io registry-test.invalid)
for pass in generate reuse future-cert; do
  if [[ $pass == future-cert ]]; then
    cp "$tmp/future-cert" "$tmp/tls.crt"
    cp "$tmp/key" "$tmp/tls.key"
  fi
  bash deploy/scripts/ensure-local-tls-certificate.sh "$tmp" "${local_hosts[@]}"
  bash deploy/scripts/check-tls-certificate.sh "$tmp/tls.crt" "$tmp/tls.key" "${local_hosts[@]}"
  if [[ $pass == reuse ]]; then
    cmp "$tmp/tls.crt" "$tmp/generated.crt"
  else
    if cmp -s "$tmp/tls.crt" "$tmp/future-cert"; then echo 'future certificate was reused' >&2; exit 1; fi
    cp "$tmp/tls.crt" "$tmp/generated.crt"
  fi
  echo "PASS local TLS $pass (matches all required SANs and private key)"
done
jq -c 'if .kind == "Ingress" and .metadata.name == "chaimir-public-deny" then
  .spec.tls[0].secretName = "other-tls" else . end' "$tmp/staging-original" > "$tmp/staging"
scenario staging error ''
[[ ! -s $trace ]]
jq -c 'if .kind == "Ingress" then .spec.tls[0].hosts |= .[1:] else . end' "$tmp/staging-original" > "$tmp/staging"
scenario staging error ''
[[ ! -s $trace ]]
jq -c 'select(.kind != "Ingress")' "$tmp/staging-original" > "$tmp/staging"
scenario staging error ''
[[ ! -s $trace ]]
jq -c 'if .kind == "Ingress" then .metadata.namespace = "invalid.namespace" else . end' "$tmp/staging-original" > "$tmp/staging"
scenario staging error ''
[[ ! -s $trace ]]
cp "$tmp/staging-original" "$tmp/staging"
jq -c 'if .kind == "ConfigMap" and .data.APP_ENV == "test" then .data.APP_ENV = "prod" else . end' "$tmp/acceptance" > "$tmp/not-test"
cp "$tmp/acceptance" "$tmp/acceptance-original"
for mutation in 'del(.env[] | select(.name == "APP_ENV"))' \
  '.env += [.env[] | select(.name == "APP_ENV")]' \
  '(.env[] | select(.name == "APP_ENV").valueFrom.configMapKeyRef.key) = "MISSING"' \
  '.envFrom = [{secretRef:{name:"chaimir-secret"}}]'; do
  jq -c "if .kind == \"Job\" then .spec.template.spec.containers[0] |= ($mutation) else . end" \
    "$tmp/acceptance-original" > "$tmp/acceptance"
  scenario acceptance error '' --seed-acceptance
  [[ ! -s $trace ]]
done
cp "$tmp/not-test" "$tmp/acceptance"
scenario acceptance error '' --seed-acceptance
[[ ! -s $trace ]]
printf '{"apiVersion":"v1","kind":"Unknown"}\n' >> "$tmp/staging"
scenario staging error ''
[[ ! -s $trace ]]
