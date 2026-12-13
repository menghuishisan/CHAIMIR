"""Verify real clean and vulnerable Solidity judgments in the restricted Docker image."""

import argparse
import json
import os
from pathlib import Path
import re
import subprocess

import yaml


ROOT = Path(__file__).resolve().parents[2]
CLEAN_SOURCE = """// SPDX-License-Identifier: MIT
pragma solidity __SOLIDITY_VERSION__;
contract Clean {
    function value() external pure returns (uint256) { return 7; }
}
"""
VULNERABLE_SOURCE = """// SPDX-License-Identifier: MIT
pragma solidity __SOLIDITY_VERSION__;
contract Reentrant {
    mapping(address => uint256) public balances;
    function withdraw() external {
        uint256 amount = balances[msg.sender];
        require(amount > 0);
        (bool ok,) = msg.sender.call{value: amount}("");
        require(ok);
        balances[msg.sender] = 0;
    }
}
"""


def latest_declared_solidity_version():
    manifest = yaml.safe_load((ROOT / "images/judger/static-scan/manifest.yaml").read_text(encoding="utf-8-sig"))
    versions = [str(item["version"]) for item in manifest["toolchain"]["compiler_versions"]]
    if not versions or any(not re.fullmatch(r"\d+\.\d+\.\d+", version) for version in versions):
        raise RuntimeError("static-scan manifest must declare numeric compiler versions")
    return max(versions, key=lambda version: tuple(map(int, version.split("."))))


def docker_image_id(docker, image):
    inspected = subprocess.run(
        [docker, "image", "inspect", "--format", "{{.Id}}", image],
        check=True, capture_output=True, text=True, timeout=30,
    )
    image_id = inspected.stdout.strip()
    if not image_id.startswith("sha256:") or len(image_id) != 71:
        raise RuntimeError(f"Docker returned an invalid immutable image ID for {image}: {image_id!r}")
    return image_id


def inspect_image_user(docker, image_id):
    inspected = subprocess.run(
        [docker, "image", "inspect", "--format", "{{.Config.User}}", image_id],
        check=True, capture_output=True, text=True, timeout=30,
    )
    user = inspected.stdout.strip()
    if user != "1000:1000":
        raise RuntimeError(f"static-scan must run as 1000:1000, got {user!r}")
    return user


def run_case(docker, image_id, evidence_dir, name, source, solidity_version):
    fixture_dir = evidence_dir / f"submission-{name}"
    fixture_dir.mkdir()
    (fixture_dir / f"{name}.sol").write_text(source.replace("__SOLIDITY_VERSION__", solidity_version), encoding="utf-8")
    source_path = str(fixture_dir.resolve()).replace("\\", "/")
    log_path = evidence_dir / f"static-scan-{name}.log"
    command = [
        docker, "run", "--rm", "--network", "none", "--read-only", "--cap-drop", "ALL",
        "--security-opt", "no-new-privileges=true",
        "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,mode=1777,size=512m",
        "--tmpfs", "/workspace:rw,noexec,nosuid,nodev,mode=1777,size=512m",
        "--tmpfs", "/judge:rw,noexec,nosuid,nodev,mode=1777,size=512m",
        "--mount", f"type=bind,source={source_path},target=/judge-private,readonly",
        "--env", "HOME=/judge/home",
        "--env", "CHAIMIR_SUBMISSION_DIR=/judge-private",
        "--env", f"CHAIMIR_SOLIDITY_VERSION={solidity_version}",
        image_id,
    ]
    completed = subprocess.run(command, capture_output=True, text=True, timeout=180)
    output = completed.stdout.strip()
    log_path.write_text(
        json.dumps({"exit_code": completed.returncode, "stdout": output, "stderr": completed.stderr},
                   ensure_ascii=False, indent=2) + "\n",
        encoding="utf-8",
    )
    if completed.returncode != 0:
        raise RuntimeError(f"{name} judging container exited {completed.returncode}; see {log_path}")
    try:
        result = json.loads(output)
    except json.JSONDecodeError as error:
        raise RuntimeError(f"{name} judging output is not the result contract; see {log_path}") from error
    if not isinstance(result.get("details"), list) or result.get("max_score") != 1:
        raise RuntimeError(f"{name} judgment omitted the normalized score contract: {result!r}")
    return result


def verify(docker, image, evidence_dir):
    evidence_dir.mkdir(parents=True, exist_ok=True)
    image_id = docker_image_id(docker, image)
    image_user = inspect_image_user(docker, image_id)
    solidity_version = latest_declared_solidity_version()
    clean = run_case(docker, image_id, evidence_dir, "clean", CLEAN_SOURCE, solidity_version)
    vulnerable = run_case(docker, image_id, evidence_dir, "vulnerable", VULNERABLE_SOURCE, solidity_version)
    detectors = {detail.get("source") for detail in vulnerable["details"]}
    if clean.get("passed") is not True or clean.get("score") != 1:
        raise RuntimeError(f"clean contract was not accepted: {clean!r}")
    if vulnerable.get("passed") is not False or vulnerable.get("score") != 0 or "reentrancy-eth" not in detectors:
        raise RuntimeError(f"reentrancy contract was not rejected with its detector: {vulnerable!r}")
    result = {
        "status": "PASS",
        "image": image,
        "image_id": image_id,
        "user": image_user,
        "security": {"network": "none", "read_only_root": True, "capabilities": "ALL dropped",
                     "no_new_privileges": True, "workspace_mount": "read-only judge-private bind",
                     "writable_paths": ["/tmp", "/workspace", "/judge"]},
        "solidity_version": solidity_version,
        "clean": clean,
        "vulnerable": vulnerable,
        "evidence_logs": ["static-scan-clean.log", "static-scan-vulnerable.log"],
    }
    (evidence_dir / "static-scan-runtime.json").write_text(
        json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8",
    )
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True, help="Local immutable image reference to test")
    parser.add_argument("--evidence-dir", required=True, type=Path)
    parser.add_argument("--docker", default=os.environ.get("DOCKER", "docker"))
    args = parser.parse_args()
    result = verify(args.docker, args.image, args.evidence_dir.resolve())
    print(json.dumps(result, ensure_ascii=False, indent=2))


if __name__ == "__main__":
    main()
