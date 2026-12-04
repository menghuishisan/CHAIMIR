#!/usr/bin/env bash
set -euo pipefail
if (( $# != 1 )); then echo 'usage: render-school.sh SCHOOL.json' >&2; exit 2; fi
overlays=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../overlays" && pwd -P)
site=$(mktemp -d "$overlays/.site-XXXXXXXX")
trap 'rm -f -- "$site/kustomization.yaml"; rmdir -- "$site"' EXIT
python - "$1" "$site/kustomization.yaml" <<'PY'
import ipaddress
import json
from pathlib import Path
import re
import sys


def unique_fields(pairs):
    if len(dict(pairs)) != len(pairs):
        raise ValueError("duplicate school profile field")
    return dict(pairs)


profile = json.loads(Path(sys.argv[1]).read_text(encoding="utf-8-sig"), object_pairs_hook=unique_fields)
if not isinstance(profile, dict) or set(profile) != {"tenantId", "appHost", "toolHost"}:
    sys.exit("school profile requires tenantId, appHost and toolHost")
tenant = profile["tenantId"]
if type(tenant) is not int or not 0 < tenant < 2**63:
    sys.exit("invalid school tenantId")
app, tool = profile["appHost"], profile["toolHost"]
label = r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?"
for host in (app, tool):
    if not isinstance(host, str) or len(host) > 253 or not re.fullmatch(rf"{label}(?:\.{label})+", host):
        sys.exit("invalid school DNS host")
    try:
        ipaddress.ip_address(host)
    except ValueError:
        pass
    else:
        sys.exit("school hosts must be DNS names")
if app == tool:
    sys.exit("appHost and toolHost must be distinct")

patch = []
for i, host in enumerate((app, tool)):
    for path in (f"/spec/rules/{i}/host", f"/spec/tls/0/hosts/{i}"):
        patch.append({"op": "replace", "path": path, "value": host})

site = {
    "apiVersion": "kustomize.config.k8s.io/v1beta1", "kind": "Kustomization",
    "resources": ["../prod-school"],
    "configMapGenerator": [{"name": name, "namespace": ns, "behavior": "merge", "literals": [
        "DEPLOY_MODE=school", f"SCHOOL_TENANT_ID={tenant}", f"SANDBOX_TOOL_ORIGIN=https://{tool}",
        f"IDENTITY_SSO_ALLOWED_SERVICE_ORIGINS=https://{app}", f"DOCKER_RUNTIME_APP_ORIGIN=https://{app}",
    ]} for name, ns in (("chaimir-config", "chaimir-system"), ("chaimir-data-config", "chaimir-data"))],
    "patches": [{"target": {"kind": "Ingress", "namespace": "chaimir-system", "name": "chaimir(-public-deny)?"},
                 "patch": json.dumps(patch)}],
}
Path(sys.argv[2]).write_text(json.dumps(site), encoding="utf-8")
PY
kubectl kustomize "$site"
