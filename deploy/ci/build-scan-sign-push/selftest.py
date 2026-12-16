"""Run the manifest's independent checks before publishing the candidate image."""

import os
import re
from pathlib import Path
import subprocess
import sys
import tempfile
import uuid

import yaml


def behavioral_acceptance_specs(manifest):
    spec = manifest.get("selftest")
    if not isinstance(spec, dict):
        raise ValueError("manifest selftest must be an object")
    checks = spec.get("behavioral", [])
    if not isinstance(checks, list):
        raise ValueError("selftest.behavioral must be a list")
    root = Path(__file__).resolve().parents[3]
    names = set()
    resolved = []
    for check in checks:
        if not isinstance(check, dict):
            raise ValueError("behavioral acceptance must be an object")
        name, script, timeout = check.get("name"), check.get("script"), check.get("timeout_seconds")
        if (not isinstance(name, str) or not name.strip() or name in names
                or not isinstance(script, str) or not script or Path(script).is_absolute()
                or not isinstance(timeout, int) or isinstance(timeout, bool) or timeout <= 0):
            raise ValueError("behavioral acceptance requires a unique name, relative script and positive timeout")
        names.add(name)
        script_path = (root / script).resolve()
        try:
            script_path.relative_to(root)
        except ValueError as error:
            raise ValueError(f"behavioral acceptance script escapes repository: {script}") from error
        if not script_path.is_file():
            raise ValueError(f"behavioral acceptance script does not exist: {script}")
        resolved.append((name, script_path, timeout))
    return resolved


def selftest_commands(manifest):
    spec = manifest["selftest"]
    behavioral_acceptance_specs(manifest)
    commands = spec.get("commands")
    if commands == [] and manifest["source"]["type"] == "build-base" and spec.get("note"):
        return []
    if commands is None and spec.get("upstream_healthcheck"):
        return []
    if not isinstance(commands, list) or not commands:
        raise ValueError("manifest must declare selftest commands or an upstream health check")
    names = set()
    for check in commands:
        name = check["name"]
        argv = check["command"]
        if not isinstance(name, str) or not name.strip() or name in names:
            raise ValueError("selftest names must be nonempty and unique")
        names.add(name)
        if not isinstance(argv, list) or not argv or any(
                not isinstance(v, str) or not v.strip() or any(c in v for c in "\x00\r\n") for v in argv):
            raise ValueError(f"selftest {name}: expected a nonempty argv")
    return commands


def run_checks(manifest, image):
    commands = selftest_commands(manifest)
    if not commands:
        reason = "upstream health check requires deployment" if manifest["selftest"].get("upstream_healthcheck") else "build base verified by downstream images"
        print(f'{manifest["image"]}: {reason}', flush=True)
    for check in commands:
        name = "chaimir-image-selftest-" + uuid.uuid4().hex
        print(f'{manifest["image"]}: {check["name"]}', flush=True)
        argv = check["command"]
        subprocess.run([
            "docker", "create", "--name", name,
            "--label", "chaimir.io/purpose=image-selftest",
            "--network", "none", "--read-only", "--cap-drop", "ALL",
            "--security-opt", "no-new-privileges=true",
            "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,mode=1777,size=512m",
            "--tmpfs", "/workspace:rw,noexec,nosuid,nodev,mode=1777,size=512m",
            "--entrypoint", argv[0], image, *argv[1:],
        ], check=True, stdout=subprocess.DEVNULL, timeout=60)
        try:
            subprocess.run(["docker", "start", "--attach", name], check=True, timeout=180)
            wait = subprocess.run(["docker", "wait", name], check=True, capture_output=True, text=True, timeout=30)
            exit_code = int(wait.stdout.strip())
            if exit_code != 0:
                raise subprocess.CalledProcessError(exit_code, argv)
        finally:
            subprocess.run(["docker", "rm", "--force", "--volumes", name], check=True, stdout=subprocess.DEVNULL, timeout=60)


def run_behavioral_acceptances(manifest, image):
    root = Path(__file__).resolve().parents[3]
    runtime_args = []
    judger = manifest.get("judger", {})
    if "runtime_binding" in judger:
        ref = os.environ.get("SELFTEST_RUNTIME_IMAGE", "")
        if not re.fullmatch(r"[^@]+/runtime/" + re.escape(judger["runtime_code"]) + r"@sha256:[0-9a-f]{64}", ref):
            raise ValueError("behavioral acceptance requires the declared runtime by immutable digest")
        runtime_args = ["--runtime-image", ref]
    elif manifest.get("category") == "runtime":
        runtime_args = ["--runtime-code", manifest["name"]]
    for name, script_path, timeout in behavioral_acceptance_specs(manifest):
        evidence_parent = root / ".tmp" / "image-acceptance"
        evidence_parent.mkdir(parents=True, exist_ok=True)
        evidence_dir = Path(tempfile.mkdtemp(prefix=f"chaimir-{name}-", dir=evidence_parent))
        print(f"{manifest['image']}: behavioral acceptance {name} ({evidence_dir})", flush=True)
        subprocess.run(
            [sys.executable, str(script_path), "--image", image, "--evidence-dir", str(evidence_dir), *runtime_args],
            check=True, cwd=root, timeout=timeout,
        )


if __name__ == "__main__":
    if len(sys.argv) != 3 or not sys.argv[2] or sys.argv[2].startswith("-"):
        raise SystemExit("usage: selftest.py MANIFEST CANDIDATE_IMAGE")
    manifest = yaml.safe_load(Path(sys.argv[1]).read_text(encoding="utf-8-sig"))
    run_checks(manifest, sys.argv[2])
    run_behavioral_acceptances(manifest, sys.argv[2])
