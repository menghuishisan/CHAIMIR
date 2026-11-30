#!/usr/bin/env bash
set -euo pipefail
context="${1:?missing release context}"
plans="${2:?missing release secret plans}"
applied="${3:?missing applied ExternalSecrets}"
marker="${4:?missing release marker}"
timeout="${5:-180}"
[[ $timeout =~ ^[0-9]+$ ]] && (( timeout >= 1 && timeout <= 180 )) || exit 2
fail() { echo '发布密钥协调失败或超时' >&2; exit 1; }
deadline=$((SECONDS + timeout))
budget() { (( SECONDS < deadline )) || fail; }
kube() {
  budget
  local remaining=$((deadline - SECONDS))
  (( remaining <= 10 )) || remaining=10
  kubectl --context "$context" --request-timeout="${remaining}s" "$@" 2>/dev/null || fail
}
# Project only metadata, type and key names at the API client: encoded values
# never enter the shell. Empty key is a delimiter and is not a valid Secret key.
projection='{"metadata":{"uid":{{with .metadata.uid}}{{printf "%q" .}}{{else}}""{{end}},"deletionTimestamp":{{if .metadata.deletionTimestamp}}true{{else}}false{{end}},"marker":{{with .metadata.annotations}}{{with index . "chaimir.io/release-sync"}}{{printf "%q" .}}{{else}}""{{end}}{{else}}""{{end}},"ownerReferences":[{{range $i,$o := .metadata.ownerReferences}}{{if $i}},{{end}}{"uid":{{printf "%q" $o.uid}},"kind":{{printf "%q" $o.kind}},"controller":{{if $o.controller}}true{{else}}false{{end}}}{{end}}]},"type":{{printf "%q" .type}},"keys":[""{{range $key,$value := .data}},{{printf "%q" $key}}{{end}}]}'
count=$(jq -er 'length' <<< "$plans") || fail
[[ $(jq -er 'length' <<< "$applied") == "$count" ]] || fail
attempt=0
tokens='{}'
retried='{}'
retry_after=$((SECONDS + 2))
trigger() {
  local external=$1 name=$2 namespace=$3 token=$4 rv current retry remaining
  for retry in 1 2 3; do
    budget
    rv=$(jq -er '.metadata.resourceVersion | strings | select(length > 0)' <<< "$external") || fail
    remaining=$((deadline - SECONDS)); (( remaining <= 10 )) || remaining=10
    if kubectl --context "$context" --request-timeout="${remaining}s" -n "$namespace" annotate externalsecret "$name" \
        "force-sync=$token" --overwrite --resource-version="$rv" >/dev/null 2>&1; then return; fi
    current=$(kube -n "$namespace" get externalsecret "$name" -o json) || fail
    # Status-only writes may advance resourceVersion. Retry without accepting
    # changed mapping identity/spec or another publisher's force-sync token.
    jq -e --argjson e "$external" --arg token "$token" '
      .metadata.uid == $e.metadata.uid and .metadata.generation == $e.metadata.generation and .spec == $e.spec and
      .metadata.deletionTimestamp == null and
      (.metadata.annotations["force-sync"] == $e.metadata.annotations["force-sync"] or .metadata.annotations["force-sync"] == $token)
    ' <<< "$current" >/dev/null 2>&1 || fail
    if [[ $(jq -r '.metadata.annotations["force-sync"] // ""' <<< "$current") == "$token" ]]; then return; fi
    external=$current
  done
  fail
}
for ((i=0; i<count; i++)); do
  plan=$(jq -c ".[$i]" <<< "$plans")
  name=$(jq -r '.name' <<< "$plan"); namespace=$(jq -r '.namespace' <<< "$plan")
  baseline=$(jq -ce --arg n "$name" --arg ns "$namespace" '[.[] | select(.metadata.name == $n and .metadata.namespace == $ns)] | select(length == 1) | .[0]
    | select(.metadata.uid != null and .metadata.generation != null and .metadata.deletionTimestamp == null)' <<< "$applied") || fail
  current=$(kube -n "$namespace" get externalsecret "$name" -o json) || fail
  jq -e --argjson b "$baseline" '
    .metadata.uid == $b.metadata.uid and .metadata.generation == $b.metadata.generation and
    .spec == $b.spec and .metadata.deletionTimestamp == null and
    .metadata.annotations["force-sync"] == $b.metadata.annotations["force-sync"]
  ' <<< "$current" >/dev/null 2>&1 || fail
  token="$marker-$attempt"
  trigger "$current" "$name" "$namespace" "$token"
  tokens=$(jq -c --arg key "$namespace/$name" --arg value "$token" '.[$key]=$value' <<< "$tokens")
done
while :; do
  budget
  complete=true
  for ((i=0; i<count; i++)); do
    plan=$(jq -c ".[$i]" <<< "$plans")
    name=$(jq -r '.name' <<< "$plan"); namespace=$(jq -r '.namespace' <<< "$plan")
    target=$(jq -r '.target' <<< "$plan"); store=$(jq -r '.store' <<< "$plan"); kind=$(jq -r '.storeKind' <<< "$plan")
    baseline=$(jq -c --arg n "$name" --arg ns "$namespace" '.[] | select(.metadata.name == $n and .metadata.namespace == $ns)' <<< "$applied")
    token=$(jq -r --arg key "$namespace/$name" '.[$key]' <<< "$tokens")
    external=$(kube -n "$namespace" get externalsecret "$name" -o json) || fail
    # Compare the API-defaulted apply response rather than reconstructing defaults.
    jq -e --argjson b "$baseline" --arg token "$token" '
      .metadata.uid == $b.metadata.uid and .metadata.generation == $b.metadata.generation and
      .spec == $b.spec and .metadata.deletionTimestamp == null and .metadata.annotations["force-sync"] == $token
    ' <<< "$external" >/dev/null 2>&1 || fail
    store_state=$(kube -n "$namespace" get "$kind" "$store" --ignore-not-found -o json) || fail
    secret=$(kube -n "$namespace" get secret "$target" --ignore-not-found -o "go-template=$projection") || fail
    after=$(kube -n "$namespace" get externalsecret "$name" -o json) || fail
    jq -e --argjson e "$external" --arg token "$token" '
      .metadata.uid == $e.metadata.uid and .metadata.generation == $e.metadata.generation and
      .spec == $e.spec and .metadata.deletionTimestamp == null and .metadata.annotations["force-sync"] == $token
    ' <<< "$after" >/dev/null 2>&1 || fail
    if ! jq -en --argjson e "$after" --argjson b "$baseline" --argjson s "${secret:-null}" \
        --argjson store "${store_state:-null}" --argjson p "$plan" --arg marker "$marker" '
      def ready: .metadata.deletionTimestamp == null and any(.status.conditions[]?; .type == "Ready" and .status == "True");
      def timestamp: fromdateiso8601;
      ($store | ready) and ($e | ready) and
      ($e.status.refreshTime | timestamp) > (($b.status.refreshTime // "1970-01-01T00:00:00Z") | timestamp) and
      ($s.metadata.uid | type == "string" and length > 0) and $s.metadata.deletionTimestamp == false and
      $s.metadata.marker == $marker and $s.type == $p.type and
      any($s.metadata.ownerReferences[]?; .uid == $e.metadata.uid and .kind == "ExternalSecret" and .controller == true) and
      (($s.keys | map(select(. != "")) | sort) == $p.keys)
    ' >/dev/null 2>&1; then
      complete=false
      # Only a completed target update with an unchanged timestamp needs a
      # second trigger. Never churn annotations while a slow reconcile runs.
      if (( SECONDS >= retry_after )) &&
          [[ $(jq -r --arg key "$namespace/$name" '.[$key] // false' <<< "$retried") == false ]] &&
          jq -en --argjson e "$after" --argjson b "$baseline" --argjson s "${secret:-null}" --arg marker "$marker" '
            $s.metadata.marker == $marker and
            any($e.status.conditions[]?; .type == "Ready" and .status == "True") and
            $e.status.refreshTime != null and $e.status.refreshTime == $b.status.refreshTime
          ' >/dev/null 2>&1; then
        attempt=$((attempt + 1)); token="$marker-$attempt"
        trigger "$after" "$name" "$namespace" "$token"
        tokens=$(jq -c --arg key "$namespace/$name" --arg value "$token" '.[$key]=$value' <<< "$tokens")
        retried=$(jq -c --arg key "$namespace/$name" '.[$key]=true' <<< "$retried")
      fi
    fi
  done
  budget
  if [[ $complete == true ]]; then
    # A mapping checked early in the round must still belong to this release
    # after the remaining targets have been inspected.
    for ((i=0; i<count; i++)); do
      plan=$(jq -c ".[$i]" <<< "$plans")
      name=$(jq -r '.name' <<< "$plan"); namespace=$(jq -r '.namespace' <<< "$plan")
      baseline=$(jq -c --arg n "$name" --arg ns "$namespace" '.[] | select(.metadata.name == $n and .metadata.namespace == $ns)' <<< "$applied")
      token=$(jq -r --arg key "$namespace/$name" '.[$key]' <<< "$tokens")
      external=$(kube -n "$namespace" get externalsecret "$name" -o json) || fail
      jq -e --argjson b "$baseline" --arg token "$token" '
        .metadata.uid == $b.metadata.uid and .metadata.generation == $b.metadata.generation and
        .spec == $b.spec and .metadata.deletionTimestamp == null and .metadata.annotations["force-sync"] == $token and
        any(.status.conditions[]?; .type == "Ready" and .status == "True") and
        (.status.refreshTime | fromdateiso8601) > (($b.status.refreshTime // "1970-01-01T00:00:00Z") | fromdateiso8601)
      ' <<< "$external" >/dev/null 2>&1 || fail
    done
    budget
    echo '本次发布密钥映射已协调'; exit 0
  fi
  sleep 2 || fail
done
