#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -f -- "$tmp/lock" "$tmp/render"; rmdir -- "$tmp"' EXIT
# Make may launch native Windows PowerShell: use a path it can open as well.
lock="$tmp/lock"
if command -v cygpath >/dev/null; then lock=$(cygpath -am "$lock"); fi
digest="sha256:$(printf '%064d' 1)"
for image in infra/external-secrets infra/ingress-nginx infra/kube-webhook-certgen base/chain-tools infra/snapshot-controller; do
  printf '%s %s\n' "$image" "$digest" >> "$tmp/lock"
done
dry_run() { make -n "IMAGE_DIGEST_LOCK=$lock" "$@" > "$tmp/render" 2>&1; }
dry_run external-secrets-up ingress-up gvisor-check snapshot-up || { cat "$tmp/render" >&2; exit 1; }
for image in infra/external-secrets base/chain-tools infra/snapshot-controller; do
  grep -Fq "$image@$digest" "$tmp/render"
done
grep -Fq "INGRESS_NGINX_DIGEST=$digest" "$tmp/render"
grep -Fq "INGRESS_WEBHOOK_CERTGEN_DIGEST=$digest" "$tmp/render"
grep -Eq 'external-secrets/external-secrets --version "[0-9]+\.[0-9]+\.[0-9]+[^"]*"' "$tmp/render"
printf 'base/chain-tools sha256:%064d\n' 2 >> "$tmp/lock"
if dry_run gvisor-check; then echo 'conflicting image lock accepted' >&2; exit 1; fi
grep -Fq 'missing or invalid digest for base/chain-tools' "$tmp/render"
: > "$tmp/lock"
if dry_run snapshot-up; then echo 'absent snapshot image accepted' >&2; exit 1; fi
dry_run release-acceptance-seed
grep -Fq 'bash scripts/release.sh overlays/acceptance --seed-acceptance' "$tmp/render"
if grep -q 'check-image-policy.sh' "$tmp/render"; then echo 'release has duplicate policy gate' >&2; exit 1; fi
dry_run policy-controller-webhook-check policy-controller-check
grep -Fq '" webhook base/admission/image-signature-policy.yaml' "$tmp/render"
grep -Fq '" check base/admission/image-signature-policy.yaml' "$tmp/render"
if grep -q -- '--for=condition=Ready clusterimagepolicy/' "$tmp/render"; then exit 1; fi
dry_run policy-controller-up
[[ $(grep -c 'check-image-policy.sh' "$tmp/render") == 1 ]]
grep -Fq '" apply base/admission/image-signature-policy.yaml' "$tmp/render"
dry_run existing-workloads-wait
grep -Fq '" check base/admission/image-signature-policy.yaml' "$tmp/render"
echo 'Bootstrap metadata: valid, conflicting, absent and unrelated inputs passed'
