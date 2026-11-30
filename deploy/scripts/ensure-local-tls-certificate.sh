#!/usr/bin/env bash
set -euo pipefail
(( $# >= 2 )) || { echo 'usage: ensure-local-tls-certificate.sh TLS_DIR HOST [HOST ...]' >&2; exit 2; }
tls_dir=$1
shift
for host; do
  [[ $host =~ ^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$ ]] || { echo 'invalid local TLS host' >&2; exit 2; }
done
scripts_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
command -v openssl >/dev/null 2>&1 || { echo 'missing openssl' >&2; exit 2; }
umask 077
mkdir -p -- "$tls_dir"
cert="$tls_dir/tls.crt" key="$tls_dir/tls.key"
if bash "$scripts_dir/check-tls-certificate.sh" "$cert" "$key" "$@" 2>/dev/null; then
  echo '复用现有 canonical TLS 证书'
  exit 0
fi

stage="$(mktemp -d "$tls_dir/.tls.XXXXXXXX")"
trap 'rm -f -- "$stage/tls.crt" "$stage/tls.key"; rmdir -- "$stage"' EXIT
san="$(printf 'DNS:%s,' "$@")"
MSYS2_ARG_CONV_EXCL='/CN=' openssl req -x509 -nodes -newkey rsa:2048 -days 825 \
  -keyout "$stage/tls.key" -out "$stage/tls.crt" -subj '/CN=Chaimir local TLS' -addext "subjectAltName=${san%,}" 2>/dev/null
bash "$scripts_dir/check-tls-certificate.sh" "$stage/tls.crt" "$stage/tls.key" "$@"
mv -f -- "$stage/tls.key" "$key"
mv -f -- "$stage/tls.crt" "$cert"
