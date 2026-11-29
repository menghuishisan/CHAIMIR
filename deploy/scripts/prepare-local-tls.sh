#!/usr/bin/env bash
set -euo pipefail

(( $# == 3 )) || { echo 'usage: prepare-local-tls.sh OVERLAY TLS_DIR HARBOR_HOST' >&2; exit 2; }
overlay=$1 tls_dir=$2 harbor_host=$3
[[ $harbor_host =~ ^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$ ]] || { echo 'invalid Harbor host' >&2; exit 2; }
scripts_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
context="$(kubectl config current-context)"
kube() { kubectl --context "$context" --request-timeout=10s "$@"; }
binding="$(kubectl kustomize "$overlay" | kube create --dry-run=client --validate=false -f - -o json |
  jq -cesf "$scripts_dir/ingress-tls-binding.jq")"
namespace="$(jq -ej '.namespace' <<< "$binding")"
secret="$(jq -ej '.secret' <<< "$binding")"
hosts_lines="$(jq -bej --arg harbor "$harbor_host" '.hosts + [$harbor] | unique | join("\n")' <<< "$binding")"
mapfile -t hosts <<< "$hosts_lines"

command -v openssl >/dev/null 2>&1 || { echo 'missing openssl' >&2; exit 2; }
mkdir -p -- "$tls_dir"
cert="$tls_dir/tls.crt" key="$tls_dir/tls.key"
if bash "$scripts_dir/check-tls-certificate.sh" "$cert" "$key" "${hosts[@]}" 2>/dev/null; then
  echo '复用现有 canonical TLS 证书'
else
  san="$(printf 'DNS:%s,' "${hosts[@]}")"
  MSYS2_ARG_CONV_EXCL='/CN=' openssl req -x509 -nodes -newkey rsa:2048 -days 825 \
    -keyout "$key" -out "$cert" -subj '/CN=Chaimir local TLS' -addext "subjectAltName=${san%,}" 2>/dev/null
  bash "$scripts_dir/check-tls-certificate.sh" "$cert" "$key" "${hosts[@]}"
fi
kube create namespace "$namespace" --dry-run=client -o yaml | kube apply -f -
kube -n "$namespace" create secret tls "$secret" --cert="$cert" --key="$key" \
  --dry-run=client -o yaml | kube apply -f -
