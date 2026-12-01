#!/usr/bin/env bash
set -euo pipefail

if (( $# < 1 || $# > 2 )) || [[ $# == 2 && $2 != --check-projection ]]; then
  echo 'usage: check-rendered-overlay-images.sh OVERLAY [--check-projection]' >&2
  exit 2
fi
overlay=$1
mode=()
if [[ $# == 2 ]]; then mode=(-CheckProjection); fi
scripts_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
if command -v pwsh >/dev/null; then powershell=pwsh; else powershell=powershell; fi

resources=$(kubectl kustomize "$overlay" |
  python -c 'import json, sys, yaml
for obj in yaml.safe_load_all(sys.stdin.buffer):
    if obj is not None:
        print(json.dumps(obj))')
"$powershell" -NoProfile -File "$scripts_dir/verify-overlay-image-lock.ps1" -OverlayPath "$overlay" "${mode[@]}" <<< "$resources"
