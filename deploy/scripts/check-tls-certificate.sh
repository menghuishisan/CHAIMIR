#!/usr/bin/env bash
# Verify the leaf certificate, its exact DNS SANs, and its unencrypted private key.
set -euo pipefail
(( $# >= 3 )) || { echo 'usage: check-tls-certificate.sh CERT KEY HOST [HOST ...]' >&2; exit 2; }
cert=$1 key=$2
shift 2

not_before="$(openssl x509 -inform PEM -in "$cert" -noout -startdate)"
[[ $not_before == notBefore=* ]]
starts_at="$(LC_ALL=C date -u -d "${not_before#notBefore=}" +%s)"
now="$(date -u +%s)"
(( starts_at <= now ))
openssl x509 -in "$cert" -checkend 86400 -noout >/dev/null
sans="$(openssl x509 -in "$cert" -noout -ext subjectAltName | tr ',' '\n' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')"
for host; do
  grep -Fqx -- "DNS:$host" <<< "$sans" || exit 1
done
cert_pubkey="$(openssl x509 -in "$cert" -pubkey -noout | openssl pkey -pubin -pubout)"
if grep -Eq '^-----BEGIN ENCRYPTED PRIVATE KEY-----|^Proc-Type:[[:space:]]*4,[[:space:]]*ENCRYPTED' "$key"; then exit 1; fi
key_pubkey="$(openssl pkey -inform PEM -in "$key" -passin pass: -pubout)"
[[ -n "$cert_pubkey" && "$cert_pubkey" == "$key_pubkey" ]]
