"""Verify offline Foundry and Hardhat Solidity judgments against a private EVM runtime."""

import argparse
import hashlib
import json
import os
import re
from pathlib import Path
import subprocess
import time
import uuid

import yaml

from evm_runtime import TEST_MNEMONIC, kube_environment, runtime_environment, start_chains


FOUNDRY_FILES = {
    "foundry.toml": '''[profile.default]\nsrc = "src"\ntest = "test"\nlibs = []\nsolc_version = "0.8.26"\noffline = true\n''',
    "src/Probe.sol": '''// SPDX-License-Identifier: MIT\npragma solidity ^0.8.0;\ncontract Probe { function value() external pure returns (uint256) { return 42; } }\n''',
}
FOUNDRY_PASS = '''// SPDX-License-Identifier: MIT\npragma solidity ^0.8.0;\nimport "../src/Probe.sol";\ncontract ProbeTest { function testValue() public { require(new Probe().value() == 42); } }\n'''
FOUNDRY_FAIL = FOUNDRY_PASS.replace("== 42", "== 43")
HARDHAT_FILES = {
    "package.json": '{"type":"module"}\n',
    "hardhat.config.js": 'export default { solidity: "0.8.26" };\n',
    "contracts/Probe.sol": '''// SPDX-License-Identifier: MIT\npragma solidity ^0.8.0;\ncontract Probe { function value() external pure returns (uint256) { return 42; } }\n''',
}
HARDHAT_PASS = '''// SPDX-License-Identifier: MIT\npragma solidity ^0.8.0;\nimport "./Probe.sol";\ncontract ProbeTest { function testValue() public { require(new Probe().value() == 42); } }\n'''
HARDHAT_FAIL = HARDHAT_PASS.replace("== 42", "== 43")
MANIFEST = Path(__file__).resolve().parents[2] / "images/judger/testcase-evm/manifest.yaml"


def run(docker, *args, timeout=30, check=True, **kwargs):
    return subprocess.run([docker, *args], check=check, capture_output=True, text=True,
                          timeout=timeout, **kwargs)


def docker_image_id(docker, image):
    image_id = run(docker, "image", "inspect", "--format", "{{.Id}}", image).stdout.strip()
    if not image_id.startswith("sha256:") or len(image_id) != 71:
        raise RuntimeError(f"Docker returned an invalid immutable image ID for {image}: {image_id!r}")
    return image_id


def require_image_user(docker, image_id):
    user = run(docker, "image", "inspect", "--format", "{{.Config.User}}", image_id).stdout.strip()
    if user != "1000:1000":
        raise RuntimeError(f"{image_id} must run as 1000:1000, got {user!r}")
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
                chain_id = int(json.loads(probe.stdout.strip()), 16)
                if chain_id != 31337:
                    raise RuntimeError(f"unexpected private chain ID: {chain_id}")
                return chain_id
            except (ValueError, TypeError):
                last_error = probe.stdout.strip() or probe.stderr.strip()
        else:
            last_error = probe.stderr.strip() or probe.stdout.strip()
        time.sleep(0.25)
    raise RuntimeError(f"private Anvil runtime did not become ready: {last_error}")


def compiler_cases():
    manifest = yaml.safe_load(MANIFEST.read_text(encoding="utf-8-sig"))
    compilers = manifest["toolchain"]["compiler_versions"]
    if not compilers:
        raise RuntimeError("missing Solidity compiler declarations")
    foundry = {**FOUNDRY_FILES, "test/Probe.t.sol": FOUNDRY_PASS}
    hardhat = {**HARDHAT_FILES, "contracts/Probe.t.sol": HARDHAT_PASS}
    for compiler in compilers:
        version = compiler["version"]
        yield (f"foundry-{version}-pass", {**foundry, "foundry.toml": f'[profile.default]\nsolc_version = "{version}"\n'},
               True, (f"Solc {version}", "Compiler run successful", "[PASS] testValue()"))
        yield (f"hardhat-{version}-pass", {**hardhat, "hardhat.config.js": f'export default {{ solidity: "{version}" }};\n'},
               True, (f"solc {version}", "✔ testValue()"))
    fixed = compilers[0]
    path_config = '[profile.default]\nsolc = "' + fixed["executable"] + '"\n'
    yield ("foundry-path-pass", {**foundry, "foundry.toml": path_config},
           True, (f"Solc {fixed['version']}", "[PASS] testValue()"))
    yield ("foundry-fail", {**foundry, "test/Probe.t.sol": FOUNDRY_FAIL}, False, ("[FAIL: EvmError: Revert]",))
    for name, config in [("inactive", '[profile.other]\nsolc = "0.8.26"'),
                         ("unknown", '[profile.default]\nsolc = "0.8.99"')]:
        yield (f"foundry-{name}-rejected", {**foundry, "foundry.toml": config}, None,
               ("Foundry 项目必须显式声明",))
    yield ("hardhat-fail", {**hardhat, "contracts/Probe.t.sol": HARDHAT_FAIL}, False, ("1 failing", "EvmError: Revert"))
    profiles = {"default": {"version": "0.8.20", "path": "/unused"}, "production": {"version": "0.8.24"}}
    overrides = {"contracts/Probe.sol": {"version": "0.8.24"}}
    for name, config, passed, outputs in [
        ("profile-pass", {"profiles": profiles}, True, ("✔ testValue()", "solc 0.8.20")),
        ("override-pass", {"compilers": [{"version": "0.8.20"}], "overrides": overrides}, True,
         ("✔ testValue()", "solc 0.8.20", "solc 0.8.24")),
        ("unknown-version-rejected", "0.8.99", False, ("未被 testcase-evm 镜像声明",)),
        ("missing-version-rejected", None, False, ("必须显式声明 solidity 编译器版本",)),
        ("empty-profiles-rejected", {"profiles": {}}, False, ("缺少默认编译配置",)),
    ]:
        module = json.dumps({"solidity": config} if config is not None else {})
        yield (f"hardhat-{name}", {**hardhat, "hardhat.config.js": f"export default {module};\n"}, passed, outputs)


def run_case(docker, image_id, network, evidence_dir, name, files, expected_pass, expected_outputs):
    submission = evidence_dir / f"submission-{name}"
    write_submission(submission, files)
    before = submission_digest(submission)
    source_path = submission.resolve().as_posix()
    container = f"{network}-{name}"
    command = [
        docker, "run", "--rm", "--name", container, "--network", network,
        "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges=true",
        "--pids-limit", "256", "--memory", "4g", "--cpus", "2",
        "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,mode=1777,size=64m",
        "--tmpfs", "/workspace:rw,noexec,nosuid,nodev,mode=1777,size=64m",
        "--tmpfs", "/judge:rw,noexec,nosuid,nodev,mode=1777,size=1g",
        "--mount", f"type=bind,source={source_path},target=/judge-private,readonly",
        "--env", "HOME=/judge/home",
        "--env", "CHAIMIR_SUBMISSION_DIR=/judge-private",
        "--env", "CHAIMIR_EVM_RPC_URL=http://evm:8545",
        image_id,
    ]
    try:
        completed = subprocess.run(command, capture_output=True, text=True, encoding="utf-8", timeout=240)
    except subprocess.TimeoutExpired:
        run(docker, "rm", "--force", container, check=False)
        raise
    return check_result(completed, evidence_dir, name, expected_pass, expected_outputs,
                        submission_digest(submission) == before)


def check_result(completed, evidence_dir, name, expected_pass, expected_outputs, unchanged):
    log_path = evidence_dir / f"{name}.json"
    try:
        result = json.loads(completed.stdout.strip())
    except json.JSONDecodeError:
        result = None
    log_path.write_text(json.dumps({
        "exit_code": completed.returncode,
        "stdout": completed.stdout,
        "stderr": completed.stderr,
        "result": result,
        "submission_read_only": unchanged,
    }, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    if not unchanged:
        raise RuntimeError(f"{name} modified its read-only submission; see {log_path}")
    if expected_pass is None:
        if completed.returncode != 64 or completed.stdout or not all(t in completed.stderr for t in expected_outputs):
            raise RuntimeError(f"{name} expected configuration rejection before compilation; see {log_path}")
        return {"rejected": True, "exit_code": completed.returncode}
    if completed.returncode != 0:
        raise RuntimeError(f"{name} judgment container exited {completed.returncode}; see {log_path}")
    if (not isinstance(result, dict) or not isinstance(result.get("details"), list)
            or result.get("max_score") != 1 or result.get("passed") is not expected_pass
            or result.get("score") != (1 if expected_pass else 0)):
        raise RuntimeError(f"{name} did not produce the expected judgment contract; see {log_path}")
    if len(result["details"]) != 1 or result["details"][0].get("source") != name.split("-")[0]:
        raise RuntimeError(f"{name} incorrect judgment source; see {log_path}")
    actual = result["details"][0].get("actual", "")
    missing_outputs = [fragment for fragment in expected_outputs if fragment not in actual]
    if missing_outputs:
        raise RuntimeError(f"{name} did not reach expected compiler/test result {missing_outputs!r}; see {log_path}")
    return result


def runtime_contract():
    judge = yaml.safe_load(MANIFEST.read_text(encoding="utf-8-sig"))
    judger = judge["judger"]
    manifest = MANIFEST.parents[2] / "runtime" / judger["runtime_code"] / "manifest.yaml"
    runtime = yaml.safe_load(manifest.read_text(encoding="utf-8-sig"))
    binding = judger["runtime_binding"]
    if (binding["runtime_instance"] != "source-chain" or binding["protocol"] != "HTTP"
            or binding["config_binding"] != "env:CHAIMIR_EVM_RPC_URL"
            or not any(p["name"] == binding["target_endpoint"] and p["container_port"] == 8545
                       for p in runtime["ports"])):
        raise RuntimeError("invalid EVM runtime binding")
    return judge, runtime


def verify(docker, image, foundry_image, evidence_dir):
    evidence_dir.mkdir(parents=True, exist_ok=True)
    image_id = docker_image_id(docker, image)
    user = require_image_user(docker, image_id)
    runtime_id = docker_image_id(docker, foundry_image)
    if runtime_id == image_id:
        raise RuntimeError("the runtime and judge must use distinct images")
    require_image_user(docker, runtime_id)
    judge, manifest = runtime_contract()
    env = [arg for v in manifest["runtime"]["workload"]["env"] for arg in ("--env", v["name"] + "=" + v["value"])]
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
            "--tmpfs", "/runtime-state:rw,noexec,nosuid,nodev,uid=1000,gid=1000,mode=0700,size=128m",
            *env, "--env", "CHAIMIR_EVM_DEPLOYER_MNEMONIC=" + TEST_MNEMONIC, runtime_id)
        chain_id = wait_for_runtime(docker, runtime)
        probe = judge["judger"]["runtime_selftest"]["command"]
        run(docker, "run", "--rm", "--network", network, "--read-only", "--cap-drop", "ALL",
            "--env", "CHAIMIR_EVM_RPC_URL=http://evm:8545", "--entrypoint", probe[0], image_id, *probe[1:])
        for rpc, marker in [(None, "CHAIMIR_EVM_RPC_URL is required"),
                            ("http://evm:1", "EVM runtime RPC 未返回有效 chainId")]:
            rejected = run(docker, "run", "--rm", "--network", network, "--read-only", "--cap-drop", "ALL",
                           "--tmpfs", "/judge:rw,noexec,mode=1777", "--env", "CHAIMIR_SUBMISSION_DIR=/workspace",
                           *(["--env", "CHAIMIR_EVM_RPC_URL=" + rpc] if rpc else []), image_id,
                           check=False, encoding="utf-8")
            if not rejected.returncode or marker not in rejected.stderr or rejected.stdout:
                raise RuntimeError(f"expected pre-compilation RPC rejection: {rejected.stderr}")
        judgments = {case[0]: run_case(docker, image_id, network, evidence_dir, *case)
                     for case in compiler_cases()}
        result = {
            "status": "PASS",
            "image": image,
            "image_id": image_id,
            "user": user,
            "rpc_rejections": ["missing", "unreachable"],
            "runtime": {"image": foundry_image, "image_id": runtime_id, "container": runtime, "rpc": "http://evm:8545",
                        "network": "isolated internal Docker network", "chain_id": chain_id},
            "security": {"network": "internal; no external routing", "read_only_root": True,
                         "capabilities": "ALL dropped", "no_new_privileges": True,
                         "submission_mount": "read-only", "judge_workdir": "ephemeral noexec /judge tmpfs"},
            "judgments": judgments,
            "evidence_logs": [f"{name}.json" for name in judgments],
        }
        (evidence_dir / "testcase-evm-runtime.json").write_text(
            json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        return result
    finally:
        try:
            runtime_logs = run(docker, "logs", runtime, check=False, timeout=15)
            (evidence_dir / "anvil.log").write_text(
                runtime_logs.stdout + runtime_logs.stderr, encoding="utf-8")
        finally:
            run(docker, "rm", "--force", runtime, check=False)
            run(docker, "network", "rm", network)


def verify_kubernetes(kubeconfig, image, foundry_image, evidence_dir):
    evidence_dir.mkdir(parents=True, exist_ok=True)
    judge_manifest, runtime = runtime_contract()
    judger = judge_manifest["judger"]
    cases = list(compiler_cases())
    inputs = {f"file-{i}-{j}": (f"{name}/{path}", content)
              for i, (name, files, _, _) in enumerate(cases)
              for j, (path, content) in enumerate(files.items())}

    refs = {"judge": image, "evm": foundry_image}
    with kube_environment(kubeconfig, refs) as (ns, kube, create, pod, wait_ready):
        create("Service", "evm", spec={"selector": {"app": "evm"}, "ports": [{"port": 8545}]})
        runtimes = {"evm": runtime}
        start_chains(pod, runtimes, runtime_environment(runtimes))
        pod("judge", judge_manifest, [*judger["env"], {"name": "CHAIMIR_EVM_RPC_URL", "value": "http://evm:8545"}],
            ["tmp", "workspace", "judge"], files=inputs, command=judger["sidecar_command"])
        identities = wait_ready()
        deadline = time.monotonic() + 30
        while True:
            chain = kube("exec", "judge", "--", "cast", "rpc", "--rpc-url", "http://evm:8545",
                         "--rpc-timeout", "5", "eth_chainId", check=False)
            if chain.returncode == 0:
                break
            if time.monotonic() >= deadline:
                raise RuntimeError(f"judge could not reach EVM Service: {chain.stderr}")
            time.sleep(0.5)
        chain_id = int(json.loads(chain.stdout), 16)
        if chain_id != 31337:
            raise RuntimeError(f"unexpected private chain ID: {chain_id}")

        kube("exec", "judge", "--", *judger["runtime_selftest"]["command"])

        def read_inputs():
            script = ("const fs = require('node:fs'); process.stdout.write(JSON.stringify("
                      "process.argv.slice(1).map(p => fs.readFileSync(p, 'utf8'))))")
            paths = ["/judge-private/" + path for path, _ in inputs.values()]
            return json.loads(kube("exec", "judge", "--", "node", "-e", script, *paths).stdout)

        expected_files = [content for _, content in inputs.values()]
        if read_inputs() != expected_files:
            raise RuntimeError("private input projection differs from fixtures")
        judgments = {}
        for name, _, expected, markers in cases:
            completed = kube("exec", "judge", "--", "env", f"CHAIMIR_SUBMISSION_DIR=/judge-private/{name}",
                             *judger["command"], check=False)
            judgments[name] = check_result(completed, evidence_dir, name, expected, markers,
                                           read_inputs() == expected_files)
    result = {"status": "PASS", "namespace_deleted": ns, "images": identities,
              "chain_id": chain_id, "judgments": judgments}
    (evidence_dir / "testcase-evm-kubernetes.json").write_text(
        json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True, help="Local candidate image reference")
    parser.add_argument("--evidence-dir", required=True, type=Path)
    parser.add_argument("--docker", default=os.environ.get("DOCKER", "docker"))
    parser.add_argument("--kubeconfig", type=Path)
    parser.add_argument("--runtime-image", required=True)
    args = parser.parse_args()
    if args.kubeconfig:
        result = verify_kubernetes(args.kubeconfig, args.image, args.runtime_image, args.evidence_dir.resolve())
    else:
        result = verify(args.docker, args.image, args.runtime_image, args.evidence_dir.resolve())
    print(json.dumps(result, ensure_ascii=False, indent=2))


if __name__ == "__main__":
    main()
