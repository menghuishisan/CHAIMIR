#!/usr/bin/env bash
# Shared bootstrap, recovery and release admission gate; input is the caller's
# policy manifest (a file or stdin), never an independently rendered overlay.
set -euo pipefail
context="${1:?missing context}"
mode="${2:?missing webhook/check/apply mode}"
path="${3:?missing policy manifest}"
timeout="${4:-420}"
[[ $mode == webhook || $mode == check || $mode == apply ]] || exit 2
[[ -n "$context" && $timeout =~ ^[0-9]+$ ]] && (( timeout >= 1 && timeout <= 420 )) || exit 2
fail() { echo '签名准入策略检查失败或超时' >&2; exit 1; }
deadline=$((SECONDS + timeout))
budget() { (( SECONDS < deadline )) || fail; }
kube() {
  local cap=$1 remaining=$(($2 - SECONDS)); shift 2
  (( remaining > 0 )) || return 1
  (( remaining <= cap )) || remaining=$cap
  kubectl --context "$context" --request-timeout="${remaining}s" "$@" 2>/dev/null
}
if [[ $path == - ]]; then manifest=$(cat) || fail; else manifest=$(cat -- "$path") || fail; fi
normalize='[.[] | (if .kind == "List" then .items[] else . end)] |
  if length > 0 and all(.[]; .apiVersion == "policy.sigstore.dev/v1beta1" and .kind == "ClusterImagePolicy" and
    (.metadata.name | type == "string" and test("^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$")) and
    (.metadata.namespace // "") == "" and (.spec | type) == "object" and .spec.mode == "enforce") and
    (map(.metadata.name) | unique | length) == length then . else error("invalid policy input") end'
# Decode and validate all input before any mutation (dry-run is read-only).
decoded=$(kube 10 "$deadline" create --dry-run=client --validate=false -f - -o json <<< "$manifest" |
  jq -cs "$normalize" 2>/dev/null) || fail
budget
remaining=$((deadline - SECONDS)); (( remaining <= 180 )) || remaining=180
kube "$((remaining + 10))" "$deadline" -n cosign-system rollout status deployment/policy-controller-webhook --timeout="${remaining}s" >/dev/null || fail
budget
dry_deadline=$((SECONDS + 120)); (( dry_deadline <= deadline )) || dry_deadline=$deadline
while :; do
  if effective=$(kube 5 "$dry_deadline" apply --dry-run=server -f - -o json <<< "$manifest" | jq -cs "$normalize" 2>/dev/null); then
    (( SECONDS < dry_deadline )) || fail
    break
  fi
  remaining=$((dry_deadline - SECONDS))
  (( remaining > 0 )) || fail
  (( remaining <= 5 )) || remaining=5
  sleep "$remaining" || fail
done
budget
if [[ $mode == webhook ]]; then echo '签名准入 webhook 已就绪'; exit 0; fi
if [[ $mode == apply ]]; then
  baseline=$(kube 30 "$deadline" apply -f - -o json <<< "$manifest" | jq -cs "$normalize" 2>/dev/null) || fail
else
  baseline='[]'
  while IFS= read -r name; do
    current=$(kube 10 "$deadline" get clusterimagepolicy "$name" -o json) || fail
    baseline=$(jq -c --argjson current "$current" '. + [$current]' <<< "$baseline" 2>/dev/null) || fail
  done < <(jq -r '.[].metadata.name' <<< "$effective" | tr -d '\r')
fi
budget
# API defaulting may add fields; the server dry-run is the authoritative spec.
jq -en --argjson e "$effective" --argjson b "$baseline" '
  ($b | length) == ($e | length) and all($e[]; . as $p |
    [$b[] | select(.metadata.name == $p.metadata.name and .spec == $p.spec and
      .metadata.deletionTimestamp == null and (.metadata.uid | type == "string" and length > 0) and
      (.metadata.generation | type == "number" and . > 0))] | length == 1)
' >/dev/null 2>&1 || fail
while :; do
  budget
  complete=true
  # Every round rechecks all policies; a second complete round is the final
  # cross-policy identity/spec/Ready check before protected consumers may run.
  for ((i=0; i<$(jq 'length' <<< "$baseline"); i++)); do
    expected=$(jq -c ".[$i]" <<< "$baseline")
    name=$(jq -r '.metadata.name' <<< "$expected")
    current=$(kube 10 "$deadline" get clusterimagepolicy "$name" -o json) || fail
    jq -e --argjson b "$expected" '
      .metadata.uid == $b.metadata.uid and .metadata.generation == $b.metadata.generation and
      .spec == $b.spec and .metadata.deletionTimestamp == null
    ' <<< "$current" >/dev/null 2>&1 || fail
    if ! jq -e '.status.observedGeneration == .metadata.generation and
      any(.status.conditions[]?; .type == "Ready" and .status == "True")' <<< "$current" >/dev/null 2>&1; then complete=false; fi
  done
  budget
  if [[ $complete == true && ${confirmed:-false} == true ]]; then echo '当前签名准入策略已就绪'; exit 0; fi
  confirmed=$complete
  if [[ $complete != true ]]; then sleep 2 || fail; fi
done
