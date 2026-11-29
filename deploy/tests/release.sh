#!/usr/bin/env bash
# Run from any directory with kubectl, jq, OpenSSL and Python/PyYAML on PATH.
set -euo pipefail
cd "$(dirname "$0")/../.."
tmp=$(mktemp -d)
trap 'rm -f -- "$tmp"/*; rmdir -- "$tmp"' EXIT
export KUBECONFIG="$tmp/empty-config" trace="$tmp/trace" fixture_dir="$tmp"
export expected_tls_namespace=chaimir-system expected_tls_secret=chaimir-tls tls_cert=cert
printf 'apiVersion: v1\nkind: Config\n' > "$KUBECONFIG"
for env in acceptance staging prod-saas prod-school; do
  kubectl kustomize "deploy/overlays/$env" | python -c 'import json,sys,yaml; [print(json.dumps(x)) for x in yaml.safe_load_all(sys.stdin.buffer) if x]' > "$tmp/$env"
done
MSYS2_ARG_CONV_EXCL='/CN=' openssl req -x509 -newkey rsa:2048 -nodes -days 3 -subj /CN=release-test \
  -addext 'subjectAltName=DNS:www.chaimir.io,DNS:tools.chaimir.io' -keyout "$tmp/key" -out "$tmp/cert" 2>/dev/null
MSYS2_ARG_CONV_EXCL='/CN=' openssl req -x509 -key "$tmp/key" -days 3 -subj /CN=release-test \
  -addext 'subjectAltName=DNS:www.chaimir.io.invalid,DNS:tools.chaimir.io' -out "$tmp/wrong-san" 2>/dev/null
MSYS2_ARG_CONV_EXCL='/CN=' openssl req -x509 -key "$tmp/key" -days 1 -subj /CN=release-test \
  -addext 'subjectAltName=DNS:www.chaimir.io,DNS:tools.chaimir.io' -out "$tmp/expiring" 2>/dev/null
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -out "$tmp/other-key"

# Real render above; all discovery, reads and writes below terminate in this double.
kubectl() {
  if [[ $1 == config && $2 == current-context ]]; then printf 'test-release\n'; return; fi
  if [[ $1 == kustomize ]]; then cat "$fixture_dir/${2##*/}"; return; fi
  [[ $1 == --context && $2 == test-release ]] || { echo 'wrong context' >&2; return 1; }
  shift 2
  if [[ $1 == --request-timeout=* ]]; then shift; fi
  local namespace=''
  if [[ $1 == -n ]]; then namespace=$2; shift 2; fi
  case "$1 $2" in
    'create --dry-run=client') cat ;;
    'create namespace')
      [[ $3 == "$expected_tls_namespace" && $4 == --dry-run=client ]] || return 1
      printf '{"items":[{"kind":"Namespace"}]}\n' ;;
    'create secret')
      [[ $namespace == "$expected_tls_namespace" && $3 == tls && $4 == "$expected_tls_secret" && $7 == --dry-run=client ]] || return 1
      bash deploy/scripts/check-tls-certificate.sh "${5#--cert=}" "${6#--key=}" "$expected_local_host" tools.chaimir.io "$harbor" || return 1
      printf '{"items":[{"kind":"Secret"}]}\n' ;;
    'apply -f'|'rollout status'|'wait --for=condition=Ready')
      jq -er --arg op "$1" '.items | map(.kind) | unique | ($op + ":" + join(","))' | tr -d '\r' >> "$trace" ;;
    'create -n')
      [[ $3 == chaimir-system ]] || { printf 'invalid namespace: %q\n' "$3" >&2; return 1; }
      local name cmd
      cat > "$fixture_dir/job"
      name=$(jq -ej 'select(.kind == "Job" and .metadata.name == null and .metadata.namespace == "chaimir-system") | .metadata.generateName' "$fixture_dir/job") || return 1
      cmd=$(jq -ej '.spec.template.spec.containers[0].args | select(length == 1) | first' "$fixture_dir/job") || return 1
      jq -ej '.spec.activeDeadlineSeconds + 60' "$fixture_dir/job" > "$fixture_dir/timeout" || return 1
      printf '%s' "$cmd" > "$fixture_dir/cmd"
      printf 'create:%s\n' "$cmd" >> "$trace"
      printf 'job.batch/%s%s' "$name" "$RANDOM" > "$fixture_dir/created"
      cat "$fixture_dir/created"
      ;;
    'wait --for=condition=Complete')
      [[ $namespace == chaimir-system ]] || return 1
      [[ $3 == "$(cat "$fixture_dir/created")" && $4 == "--timeout=$(cat "$fixture_dir/timeout")s" ]] || return 1
      printf 'wait:%s\n' "$(cat "$fixture_dir/cmd")" >> "$trace"
      [[ $FAIL != "$(cat "$fixture_dir/cmd")" ]] ;;
    'get secret')
      [[ $namespace == "$expected_tls_namespace" ]] || return 1
      printf 'tls:%s\n' "$3" >> "$trace"
      [[ $FAIL != tls ]] || return 1
      [[ $3 == "$expected_tls_secret" && $4 == -o && $5 == json ]] || return 1
      local cert=$tls_cert key=key type=kubernetes.io/tls
      case "$FAIL" in
        wrong-san|expiring) cert=$FAIL ;;
        wrong-key) key=other-key ;;
        wrong-secret-type) type=Opaque ;;
      esac
      jq -n --arg type "$type" --arg cert "$(base64 -w0 "$fixture_dir/$cert")" --arg key "$(base64 -w0 "$fixture_dir/$key")" \
        '{type:$type,data:{"tls.crt":$cert,"tls.key":$key}}' ;;
    *) echo "unexpected kubectl: $*" >&2; return 1 ;;
  esac
}
sleep() { echo 'test stopped TLS polling' >&2; return 1; }
export -f kubectl sleep

scenario() {
  local overlay=$1 expected=$2 result=ok
  export FAIL=$3
  shift 3
  : > "$trace"
  bash deploy/scripts/release.sh "deploy/overlays/$overlay" "$@" > "$tmp/output" 2>&1 || result=error
  if [[ $result != "$expected" ]]; then cat "$tmp/output" >&2; exit 1; fi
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
for env in acceptance staging prod-saas prod-school; do
  scenario "$env" ok ''
  check_jobs "$init"
  [[ $(tail -1 "$trace") == rollout:Deployment ]]
done
scenario acceptance ok '' --seed-acceptance
check_jobs "$init $seed"
[[ $(tail -1 "$trace") == rollout:Deployment ]]
for failure in migrate-and-seed tls wrong-secret-type wrong-san wrong-key expiring seed-acceptance; do
  scenario acceptance error "$failure" --seed-acceptance
  no_app
  if [[ $failure == seed-acceptance ]]; then check_jobs "$init $seed"; else check_jobs "$init"; fi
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
export harbor=registry-test.invalid expected_local_host=www.chaimir.io.invalid
for pass in generate reuse; do
  : > "$trace"
  bash deploy/scripts/prepare-local-tls.sh deploy/overlays/staging "$tmp" "$harbor"
  [[ $(paste -sd ' ' "$trace") == 'apply:Namespace apply:Secret' ]]
  if [[ $pass == generate ]]; then cp "$tmp/tls.crt" "$tmp/generated.crt"; else cmp "$tmp/tls.crt" "$tmp/generated.crt"; fi
  echo "PASS local TLS $pass (rendered namespace, Secret and SANs plus Harbor)"
done
jq -c 'if .kind == "Ingress" and .metadata.name == "chaimir-public-deny" then
  .spec.tls[0].secretName = "other-tls" else . end' "$tmp/staging-original" > "$tmp/staging"
scenario staging error ''
[[ ! -s $trace ]]
jq -c 'if .kind == "Ingress" then .spec.tls[0].hosts |= .[1:] else . end' "$tmp/staging-original" > "$tmp/staging"
scenario staging error ''
[[ ! -s $trace ]]
if bash deploy/scripts/prepare-local-tls.sh deploy/overlays/staging "$tmp" "$harbor"; then exit 1; fi
[[ ! -s $trace ]]
cmp "$tmp/tls.crt" "$tmp/generated.crt"
echo 'PASS local TLS rejects invalid binding before certificate generation or cluster writes'
jq -c 'select(.kind != "Ingress")' "$tmp/staging-original" > "$tmp/staging"
scenario staging error ''
[[ ! -s $trace ]]
jq -c 'if .kind == "Ingress" then .metadata.namespace = "invalid.namespace" else . end' "$tmp/staging-original" > "$tmp/staging"
scenario staging error ''
[[ ! -s $trace ]]
cp "$tmp/staging-original" "$tmp/staging"
jq -c 'if .kind == "ConfigMap" and .data.APP_ENV == "test" then .data.APP_ENV = "prod" else . end' "$tmp/acceptance" > "$tmp/not-test"
cp "$tmp/not-test" "$tmp/acceptance"
scenario acceptance error '' --seed-acceptance
[[ ! -s $trace ]]
printf '{"apiVersion":"v1","kind":"Unknown"}\n' >> "$tmp/staging"
scenario staging error ''
[[ ! -s $trace ]]
