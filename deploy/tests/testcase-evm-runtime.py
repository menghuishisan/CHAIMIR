"""Verify offline Foundry and Hardhat Solidity judgments against a private EVM runtime."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import time
import uuid


FOUNDRY_FILES = {
    "foundry.toml": '''[profile.default]\nsrc = "src"\ntest = "test"\nlibs = []\nsolc_version = "0.8.26"\noffline = true\n''',
    "src/Probe.sol": '''// SPDX-License-Identifier: MIT\npragma solidity 0.8.26;\ncontract Probe { function value() external pure returns (uint256) { return 42; } }\n''',
}
FOUNDRY_PASS = '''// SPDX-License-Identifier: MIT\npragma solidity 0.8.26;\nimport "../src/Probe.sol";\ncontract ProbeTest { function testValue() public { require(new Probe().value() == 42); } }\n'''
FOUNDRY_FAIL = FOUNDRY_PASS.replace("== 42", "== 43")
HARDHAT_FILES = {
    "package.json": '{"type":"module"}\n',
    "hardhat.config.js": 'export default { solidity: "0.8.26" };\n',
    "contracts/Probe.sol": '''// SPDX-License-Identifier: MIT\npragma solidity 0.8.26;\ncontract Probe { function value() external pure returns (uint256) { return 42; } }\n''',
}
HARDHAT_PASS = '''// SPDX-License-Identifier: MIT\npragma solidity 0.8.26;\nimport "./Probe.sol";\ncontract ProbeTest { function testValue() public { require(new Probe().value() == 42); } }\n'''
HARDHAT_FAIL = HARDHAT_PASS.replace("== 42", "== 43")
TEST_MNEMONIC = "test test test test test test test test test test test junk"


def run(docker, *args, timeout=30, check=True, **kwargs):
    return subprocess.run([docker, *args], check=check, capture_output=True, text=True,
                          timeout=timeout, **kwargs)


def docker_image_id(docker, image):
    image_id = run(docker, "image", "inspect", "--format", "{{.Id}}", image).stdout.strip()
    if not image_id.startswith("sha256:") or len(image_id) != 71:
        raise RuntimeError(f"Docker returned an invalid immutable image ID for {image}: {image_id!r}")
    return image_id


def require_judger_user(docker, image_id):
    user = run(docker, "image", "inspect", "--format", "{{.Config.User}}", image_id).stdout.strip()
    if user != "1000:1000":
        raise RuntimeError(f"testcase-evm must run as 1000:1000, got {user!r}")
    return user


def write_submission(path, files):
    path.mkdir()
    for relative, content in files.items():
        target = path / relative
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(content, encoding="utf-8")


def submission_digest(path):
    digest = hashlib.sha256()
    for file in sorted(path.rglob("*")):
        if file.is_file():
            digest.update(file.relative_to(path).as_posix().encode("utf-8"))
            digest.update(b"\0")
            digest.update(file.read_bytes())
    return digest.hexdigest()


def wait_for_runtime(docker, container, timeout=30):
    deadline = time.monotonic() + timeout
    last_error = "runtime has not replied"
    while time.monotonic() < deadline:
        state = run(docker, "inspect", "--format", "{{.State.Running}}", container,
                    check=False, timeout=10)
        if state.returncode != 0 or state.stdout.strip() != "true":
            logs = run(docker, "logs", container, check=False, timeout=10)
            raise RuntimeError(f"private Anvil runtime exited before readiness: {logs.stdout}{logs.stderr}")
        probe = run(docker, "exec", container, "/usr/local/bin/cast", "rpc", "--rpc-url",
                    "http://127.0.0.1:8545", "eth_chainId", check=False, timeout=10)
        if probe.returncode == 0 and probe.stdout.strip():
            try:
                if int(json.loads(probe.stdout.strip()), 16) > 0:
                    return
            except (ValueError, json.JSONDecodeError):
                last_error = probe.stdout.strip() or probe.stderr.strip()
        else:
            last_error = probe.stderr.strip() or probe.stdout.strip()
        time.sleep(0.25)
    raise RuntimeError(f"private Anvil runtime did not become ready: {last_error}")


def run_case(docker, image_id, network, evidence_dir, name, files, test_file, test_source, expected_pass):
    submission = evidence_dir / f"submission-{name}"
    write_submission(submission, {**files, test_file: test_source})
    before = submission_digest(submission)
    source_path = submission.resolve().as_posix()
    command = [
        docker, "run", "--rm", "--network", network,
        "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges=true",
        "--pids-limit", "256", "--memory", "4g", "--cpus", "2",
        "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,mode=1777,size=64m",
        "--tmpfs", "/workspace:rw,noexec,nosuid,nodev,mode=1777,size=64m",
        "--tmpfs", "/judge:rw,nosuid,nodev,mode=1777,size=1g",
        "--mount", f"type=bind,source={source_path},target=/judge-private,readonly",
        "--env", "HOME=/judge/home",
        "--env", "CHAIMIR_SUBMISSION_DIR=/judge-private",
        "--env", "CHAIMIR_EVM_RPC_URL=http://evm:8545",
        image_id,
    ]
    completed = subprocess.run(command, capture_output=True, text=True, timeout=240)
    log_path = evidence_dir / f"{name}.json"
    try:
        result = json.loads(completed.stdout.strip())
    except json.JSONDecodeError:
        result = None
    unchanged = submission_digest(submission) == before
    log_path.write_text(json.dumps({
        "exit_code": completed.returncode,
        "stdout": completed.stdout,
        "stderr": completed.stderr,
        "result": result,
        "submission_read_only": unchanged,
    }, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    if completed.returncode != 0:
        raise RuntimeError(f"{name} judgment container exited {completed.returncode}; see {log_path}")
    if (not isinstance(result, dict) or not isinstance(result.get("details"), list)
            or result.get("max_score") != 1 or result.get("passed") is not expected_pass
            or result.get("score") != (1 if expected_pass else 0)):
        raise RuntimeError(f"{name} did not produce the expected judgment contract; see {log_path}")
    if not unchanged:
        raise RuntimeError(f"{name} modified its read-only submission; see {log_path}")
    return result


def verify(docker, image, evidence_dir):
    evidence_dir.mkdir(parents=True, exist_ok=True)
    image_id = docker_image_id(docker, image)
    user = require_judger_user(docker, image_id)
    suffix = uuid.uuid4().hex[:12]
    network = f"chaimir-testcase-evm-{suffix}"
    runtime = f"chaimir-testcase-evm-runtime-{suffix}"
    run(docker, "network", "create", "--internal", network)
    try:
        run(docker, "run", "--detach", "--name", runtime, "--network", network,
            "--network-alias", "evm", "--read-only", "--cap-drop", "ALL",
            "--security-opt", "no-new-privileges=true", "--pids-limit", "256",
            "--memory", "2g", "--cpus", "2",
            "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,mode=1777,size=64m",
            "--tmpfs", "/runtime-state:rw,nosuid,nodev,uid=1000,gid=1000,mode=0700,size=128m",
            "--env", "HOME=/tmp", "--entrypoint", "/usr/local/bin/anvil",
            image_id, "--quiet", "--host", "0.0.0.0", "--port", "8545", "--mnemonic", TEST_MNEMONIC)
        wait_for_runtime(docker, runtime)
        cases = [
            ("foundry-pass", FOUNDRY_FILES, "test/Probe.t.sol", FOUNDRY_PASS, True),
            ("foundry-fail", FOUNDRY_FILES, "test/Probe.t.sol", FOUNDRY_FAIL, False),
            ("hardhat-pass", HARDHAT_FILES, "contracts/Probe.t.sol", HARDHAT_PASS, True),
            ("hardhat-fail", HARDHAT_FILES, "contracts/Probe.t.sol", HARDHAT_FAIL, False),
        ]
        judgments = {}
        for name, files, test_file, source, expected in cases:
            judgments[name] = run_case(docker, image_id, network, evidence_dir, name,
                                       files, test_file, source, expected)
        result = {
            "status": "PASS",
            "image": image,
            "image_id": image_id,
            "user": user,
            "runtime": {"image_id": image_id, "container": runtime, "rpc": "http://evm:8545",
                        "network": "isolated internal Docker network", "chain_id": 31337},
            "security": {"network": "internal; no external routing", "read_only_root": True,
                         "capabilities": "ALL dropped", "no_new_privileges": True,
                         "submission_mount": "read-only", "judge_workdir": "ephemeral /judge tmpfs"},
            "judgments": judgments,
            "evidence_logs": [f"{name}.json" for name, *_ in cases],
        }
        (evidence_dir / "testcase-evm-runtime.json").write_text(
            json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        return result
    finally:
        runtime_logs = run(docker, "logs", runtime, check=False, timeout=15)
        (evidence_dir / "anvil.log").write_text(
            runtime_logs.stdout + runtime_logs.stderr, encoding="utf-8")
        run(docker, "rm", "--force", runtime, check=False, timeout=30)
        run(docker, "network", "rm", network, check=False, timeout=30)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True, help="Local candidate image reference")
    parser.add_argument("--evidence-dir", required=True, type=Path)
    parser.add_argument("--docker", default=os.environ.get("DOCKER", "docker"))
    args = parser.parse_args()
    result = verify(args.docker, args.image, args.evidence_dir.resolve())
    print(json.dumps(result, ensure_ascii=False, indent=2))


if __name__ == "__main__":
    main()
