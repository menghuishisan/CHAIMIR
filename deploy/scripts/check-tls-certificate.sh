#!/usr/bin/env bash
# Verify the leaf certificate, its exact DNS SANs, and its unencrypted private key.
set -euo pipefail
(( $# >= 3 )) || { echo 'usage: check-tls-certificate.sh CERT KEY HOST [HOST ...]' >&2; exit 2; }
cert=$1 key=$2
shift 2

openssl x509 -in "$cert" -checkend 86400 -noout >/dev/null
sans="$(openssl x509 -in "$cert" -noout -ext subjectAltName | tr ',' '\n' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')"
for host; do
  grep -Fqx -- "DNS:$host" <<< "$sans" || exit 1
done
cert_pubkey="$(openssl x509 -in "$cert" -pubkey -noout | openssl pkey -pubin -pubout)"
key_pubkey="$(openssl pkey -in "$key" -passin pass: -pubout)"
[[ -n "$cert_pubkey" && "$cert_pubkey" == "$key_pubkey" ]]
