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

command -v openssl >/dev/null 2>&1 || { echo "缺少 openssl,无法验证 TLS Secret" >&2; exit 2; }
command -v base64 >/dev/null 2>&1 || { echo "缺少 base64,无法读取 TLS Secret" >&2; exit 2; }

tmp_dir="$(mktemp -d)"
trap 'rm -f -- "$tmp_dir/secret" "$tmp_dir/tls.crt" "$tmp_dir/tls.key"; rmdir -- "$tmp_dir"' EXIT

validate_certificate() {
  local cert_path="$tmp_dir/tls.crt"
  local key_path="$tmp_dir/tls.key"
  jq -ej --arg namespace "$namespace" --arg name "$secret_name" '
    select(.apiVersion == "v1" and .kind == "Secret" and .type == "kubernetes.io/tls" and
      .metadata.namespace == $namespace and .metadata.name == $name and .metadata.deletionTimestamp == null)
    | .data["tls.crt"] | strings
  ' "$tmp_dir/secret" | base64 --decode > "$cert_path" || return 1
  jq -ej '.data["tls.key"] | strings' "$tmp_dir/secret" | base64 --decode > "$key_path" || return 1
  bash "$scripts_dir/check-tls-certificate.sh" "$cert_path" "$key_path" "${hosts[@]}"
}

deadline=$((SECONDS + 300))
while (( (remaining = deadline - SECONDS) > 0 )); do
  (( remaining <= 10 )) || remaining=10
  if kubectl --context "$context" --request-timeout="${remaining}s" -n "$namespace" get secret "$secret_name" -o json > "$tmp_dir/secret" 2>/dev/null; then
    (( SECONDS < deadline )) || break
    if validate_certificate >/dev/null 2>&1; then
      (( SECONDS < deadline )) || break
      echo "TLS Secret $namespace/$secret_name 已就绪"
      exit 0
    fi
    echo "TLS Secret $namespace/$secret_name 未通过对象身份、状态或证书材料校验" >&2
  fi
  remaining=$((deadline - SECONDS))
  (( remaining > 0 )) || break
  (( remaining <= 5 )) || remaining=5
  sleep "$remaining"
done

echo "等待 TLS Secret $namespace/$secret_name 超时" >&2
exit 1
