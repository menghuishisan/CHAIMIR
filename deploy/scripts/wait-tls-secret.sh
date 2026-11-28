#!/usr/bin/env bash
# 等待 Ingress 使用的 TLS Secret 就绪，并确认类型、证书有效期、SAN 与私钥匹配。
set -euo pipefail

context="${1:?missing release context}"
namespace=chaimir-system
secret_name=chaimir-tls
timeout_seconds=300

command -v openssl >/dev/null 2>&1 || { echo "缺少 openssl,无法验证 TLS Secret" >&2; exit 2; }
command -v base64 >/dev/null 2>&1 || { echo "缺少 base64,无法读取 TLS Secret" >&2; exit 2; }

tmp_dir="$(mktemp -d)"
trap 'rm -rf "$tmp_dir"' EXIT

validate_certificate() {
  local cert_path="$tmp_dir/tls.crt"
  local key_path="$tmp_dir/tls.key"
  local cert_pubkey key_pubkey san_output host

  jq -ej 'select(.type == "kubernetes.io/tls") | .data["tls.crt"] | strings' "$tmp_dir/secret" | base64 --decode > "$cert_path" || return 1
  jq -ej '.data["tls.key"] | strings' "$tmp_dir/secret" | base64 --decode > "$key_path" || return 1
  openssl x509 -in "$cert_path" -checkend 86400 -noout >/dev/null 2>&1 || return 1
  san_output="$(openssl x509 -in "$cert_path" -noout -ext subjectAltName 2>/dev/null | tr ',' '\n' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')" || return 1
  for host in www.chaimir.io tools.chaimir.io; do
    grep -Fqx "DNS:$host" <<< "$san_output" || return 1
  done
  cert_pubkey="$(openssl x509 -in "$cert_path" -pubkey -noout | openssl pkey -pubin -outform DER 2>/dev/null | sha256sum | awk '{print $1}')" || return 1
  key_pubkey="$(openssl pkey -in "$key_path" -pubout 2>/dev/null | openssl pkey -pubin -outform DER 2>/dev/null | sha256sum | awk '{print $1}')" || return 1
  [ -n "$cert_pubkey" ] && [ "$cert_pubkey" = "$key_pubkey" ]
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
