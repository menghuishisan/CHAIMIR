#!/usr/bin/env bash
# Wait for the TLS binding validated from this release's rendered Ingress.
set -euo pipefail

context="${1:?missing release context}"
binding="${2:?missing Ingress TLS binding}"
namespace="$(jq -ej '.namespace' <<< "$binding")"
secret_name="$(jq -ej '.secret' <<< "$binding")"
hosts_lines="$(jq -bej '.hosts | join("\n")' <<< "$binding")"
mapfile -t hosts <<< "$hosts_lines"
scripts_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
timeout_seconds=300

command -v openssl >/dev/null 2>&1 || { echo "缺少 openssl,无法验证 TLS Secret" >&2; exit 2; }
command -v base64 >/dev/null 2>&1 || { echo "缺少 base64,无法读取 TLS Secret" >&2; exit 2; }

tmp_dir="$(mktemp -d)"
trap 'rm -f -- "$tmp_dir/secret" "$tmp_dir/tls.crt" "$tmp_dir/tls.key"; rmdir -- "$tmp_dir"' EXIT

validate_certificate() {
  local cert_path="$tmp_dir/tls.crt"
  local key_path="$tmp_dir/tls.key"
  jq -ej 'select(.type == "kubernetes.io/tls") | .data["tls.crt"] | strings' "$tmp_dir/secret" | base64 --decode > "$cert_path" || return 1
  jq -ej '.data["tls.key"] | strings' "$tmp_dir/secret" | base64 --decode > "$key_path" || return 1
  bash "$scripts_dir/check-tls-certificate.sh" "$cert_path" "$key_path" "${hosts[@]}"
}

deadline=$((SECONDS + timeout_seconds))
while (( SECONDS <= deadline )); do
  if kubectl --context "$context" --request-timeout=10s -n "$namespace" get secret "$secret_name" -o json > "$tmp_dir/secret" 2>/dev/null; then
    if validate_certificate; then
      echo "TLS Secret $namespace/$secret_name 已就绪"
      exit 0
    fi
    echo "TLS Secret $namespace/$secret_name 未通过类型、有效期、SAN 或私钥匹配校验" >&2
  fi
  sleep 5
done

echo "等待 TLS Secret $namespace/$secret_name 超时" >&2
exit 1
