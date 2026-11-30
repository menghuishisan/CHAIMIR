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
# Parse actual rendered objects; Python/PyYAML is shared with release checks.
python - <<'PY'
from pathlib import Path
import shutil
import subprocess
import tempfile
import yaml

root = Path.cwd().parent
names = ('acceptance', 'staging', 'prod-saas', 'prod-school')
def backup_budget(base, overlay):
    result = subprocess.run(['kubectl', 'kustomize', str(base / 'deploy/overlays' / overlay)], capture_output=True, check=True)
    objects = [obj for obj in yaml.safe_load_all(result.stdout) if obj]
    config = next(obj['data'] for obj in objects if obj['kind'] == 'ConfigMap' and obj['metadata'].get('namespace') == 'chaimir-system' and obj['metadata']['name'].startswith('chaimir-config-'))
    job = next(obj for obj in objects if obj['kind'] == 'CronJob' and obj['metadata']['name'] == 'chaimir-daily-backup')['spec']['jobTemplate']['spec']
    pod = job['template']['spec']
    total, shutdown = int(config['ADMIN_BACKUP_TIMEOUT_SECONDS']), int(config['ADMIN_BACKUP_SHUTDOWN_TIMEOUT_SECONDS'])
    assert 3 <= shutdown < total <= 2147483647, overlay + ': invalid backup budget'
    assert type(job['activeDeadlineSeconds']) is int and job['activeDeadlineSeconds'] == total, overlay + ': Job budget drift'
    assert type(pod['terminationGracePeriodSeconds']) is int and pod['terminationGracePeriodSeconds'] == shutdown, overlay + ': shutdown budget drift'
    assert pod['automountServiceAccountToken'] is False, overlay + ': backup token exposed'
    backup = next(container for container in pod['containers'] if container['name'] == 'backup')
    assert backup['args'] == ['--task=backup'], overlay + ': backup entry changed'
    return total, shutdown

for name in names:
    backup_budget(root, name)
with tempfile.TemporaryDirectory(prefix='chaimir-backup-render-') as directory:
    copy = Path(directory)
    tracked = subprocess.check_output(['git', 'ls-files', '-z', '--', 'deploy'], cwd=root).decode('utf-8').split('\0')
    for relative in filter(None, tracked):
        source = root / relative
        if source.is_file():
            target = copy / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(source, target)
    env = copy / 'deploy/config/chaimir.env'
    values = {'ADMIN_BACKUP_TIMEOUT_SECONDS': '71', 'ADMIN_BACKUP_SHUTDOWN_TIMEOUT_SECONDS': '9'}
    lines = env.read_text(encoding='utf-8').splitlines()
    env.write_text('\n'.join(key + '=' + values[key] if (key := line.partition('=')[0]) in values else line for line in lines) + '\n', encoding='utf-8')
    for name in names:
        assert backup_budget(copy, name) == (71, 9), name + ': changed budget not propagated'
print('PASS backup budgets, Job grace, token boundary and changed-env propagation across four overlays')
PY
echo 'Bootstrap metadata: valid, conflicting, absent and unrelated inputs passed'
