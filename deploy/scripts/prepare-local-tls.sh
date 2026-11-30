#!/usr/bin/env bash
set -euo pipefail

(( $# == 3 )) || { echo 'usage: prepare-local-tls.sh OVERLAY TLS_DIR HARBOR_HOST' >&2; exit 2; }
overlay=$1 tls_dir=$2 harbor_host=$3
scripts_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
context="$(kubectl config current-context)"
kube() { kubectl --context "$context" --request-timeout=10s "$@"; }
local_binding() { kubectl patch --local -f "$1" --type merge -p '{}' -o json | jq -cesf "$scripts_dir/ingress-tls-binding.jq"; }
binding="$(kubectl kustomize "$overlay" | local_binding -)"
edge="$(local_binding "$scripts_dir/../clusters/cilium-kind/external-edge-gateway.yaml")"
namespace="$(jq -ej '.namespace' <<< "$binding")"
secret="$(jq -ej '.secret' <<< "$binding")"
hosts_lines="$(jq -bej --argjson edge "$edge" --arg harbor "$harbor_host" '.hosts + $edge.hosts + [$harbor] | unique | join("\n")' <<< "$binding")"
mapfile -t hosts <<< "$hosts_lines"

bash "$scripts_dir/ensure-local-tls-certificate.sh" "$tls_dir" "${hosts[@]}"
kube create namespace "$namespace" --dry-run=client -o yaml | kube apply -f -
kube -n "$namespace" create secret tls "$secret" --cert="$tls_dir/tls.crt" --key="$tls_dir/tls.key" \
  --dry-run=client -o yaml | kube apply -f -
