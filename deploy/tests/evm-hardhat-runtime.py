"""Verify the Hardhat runtime's native RPC actions against its real Anvil process."""

import argparse
import json
import os
from pathlib import Path
import subprocess
import time
import uuid


TEST_MNEMONIC = "test test test test test test test test test test test junk"
DEPLOY_BYTECODE = "0x6005600c60003960056000f3600060005500"
REVERT_BYTECODE = "0x6001600c60003960016000f3fe"


def run(docker, *args, timeout=30, check=True, input=None):
    return subprocess.run([docker, *args], check=check, capture_output=True, text=True,
                          timeout=timeout, input=input)


def image_identity(docker, image):
    result = run(docker, "image", "inspect", "--format", "{{.Id}} {{.Config.User}}", image).stdout.strip()
    image_id, user = result.rsplit(" ", 1)
    if not image_id.startswith("sha256:") or len(image_id) != 71 or user != "1000:1000":
        raise RuntimeError(f"runtime image must have immutable ID and run as 1000:1000: {result!r}")
    return image_id


def wait_for_rpc(docker, container, timeout=45):
    deadline = time.monotonic() + timeout
    last_error = "RPC is not ready"
    while time.monotonic() < deadline:
        state = run(docker, "inspect", "--format", "{{.State.Running}}", container,
                    check=False, timeout=10)
        if state.returncode != 0 or state.stdout.strip() != "true":
            logs = run(docker, "logs", container, check=False, timeout=10)
            raise RuntimeError(f"Hardhat runtime exited before RPC readiness: {logs.stdout}{logs.stderr}")
        probe = run(docker, "exec", container, "/usr/local/bin/cast", "rpc", "--rpc-url",
                    "http://127.0.0.1:8545", "eth_chainId", check=False, timeout=10)
        if probe.returncode == 0:
            try:
                chain_id = int(json.loads(probe.stdout.strip()), 16)
                if chain_id == 31337:
                    return chain_id
                last_error = f"unexpected chain ID {chain_id}"
            except (ValueError, json.JSONDecodeError):
                last_error = probe.stdout.strip() or probe.stderr.strip()
        else:
            last_error = probe.stderr.strip() or probe.stdout.strip()
        time.sleep(0.25)
    raise RuntimeError(f"Hardhat runtime RPC did not become ready: {last_error}")


def adapter(docker, container, action, payload, expected_success=True):
    completed = run(docker, "exec", "-i", container, "/usr/local/bin/chaimir-hardhat-adapter", action,
                    check=False, timeout=60, input=json.dumps(payload, separators=(",", ":")))
    if expected_success and completed.returncode != 0:
        raise RuntimeError(f"runtime adapter {action} failed: {completed.stderr.strip()}")
    if not expected_success:
        if completed.returncode == 0:
            raise RuntimeError(f"runtime adapter accepted an EVM-reverted transaction: {completed.stdout}")
        output = completed.stdout.strip() + "\n" + completed.stderr.strip()
        if "InvalidFEOpcode" not in output:
            raise RuntimeError(f"revert transaction failed for an unexpected reason: {output.strip()}")
        return {"rejected": True, "exit_code": completed.returncode,
                "stdout": completed.stdout.strip(), "error": completed.stderr.strip()}
    try:
        return json.loads(completed.stdout.strip())
    except json.JSONDecodeError as error:
        raise RuntimeError(f"runtime adapter {action} did not return JSON: {completed.stdout!r}") from error


def verify(docker, image, evidence_dir):
    evidence_dir.mkdir(parents=True, exist_ok=True)
    image_id = image_identity(docker, image)
    suffix = uuid.uuid4().hex[:12]
    network = f"chaimir-evm-hardhat-{suffix}"
    container = f"chaimir-evm-hardhat-runtime-{suffix}"
    run(docker, "network", "create", "--internal", network)
    try:
        run(docker, "run", "--detach", "--name", container, "--network", network,
            "--network-alias", "evm", "--read-only", "--cap-drop", "ALL",
            "--security-opt", "no-new-privileges=true", "--pids-limit", "256",
            "--memory", "2g", "--cpus", "2",
            "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,mode=1777,size=64m",
            "--tmpfs", "/workspace:rw,noexec,nosuid,nodev,mode=1777,size=64m",
            "--tmpfs", "/runtime-state:rw,nosuid,nodev,uid=1000,gid=1000,mode=0700,size=256m",
            "--env", "CHAIMIR_CHAIN_RPC_URL=http://127.0.0.1:8545",
            "--env", "CHAIMIR_RUNTIME_RPC_PORT=8545",
            "--env", "CHAIMIR_CHAIN_STATE_DIR=/runtime-state",
            "--env", "FOUNDRY_TRANSACTION_TIMEOUT=30",
            "--env", "CHAIMIR_EVM_DEPLOYER_MNEMONIC=" + TEST_MNEMONIC,
            image_id)
        chain_id = wait_for_rpc(docker, container)
        chain = adapter(docker, container, "query", {"target": "chainId"})
        if chain.get("chain_id") != str(chain_id):
            raise RuntimeError(f"adapter returned the wrong chain ID: {chain!r}")

        deployed = adapter(docker, container, "deploy", {"bytecode": DEPLOY_BYTECODE})
        address = deployed.get("contract_address")
        receipt = deployed.get("receipt", {})
        if (not isinstance(address, str) or len(address) != 42 or not address.startswith("0x")
                or receipt.get("status") != "0x1"):
            raise RuntimeError(f"adapter did not verify a successful contract deployment: {deployed!r}")

        contract = adapter(docker, container, "query", {"target": "code:" + address})
        if str(contract.get("code", "")).lower() != "0x6000600055":
            raise RuntimeError(f"deployed bytecode was not queryable: {contract!r}")

        transaction = adapter(docker, container, "tx", {"to": address, "data": "0x00"})
        if transaction.get("receipt", {}).get("status") != "0x1":
            raise RuntimeError(f"adapter did not verify the successful transaction receipt: {transaction!r}")
        revert_deployed = adapter(docker, container, "deploy", {"bytecode": REVERT_BYTECODE})
        revert_address = revert_deployed.get("contract_address")
        if not isinstance(revert_address, str) or len(revert_address) != 42:
            raise RuntimeError(f"adapter did not deploy the revert fixture: {revert_deployed!r}")
        failed_transaction = adapter(docker, container, "tx", {"to": revert_address, "data": "0x00"},
                                     expected_success=False)
        latest = adapter(docker, container, "query", {"target": "blockNumber"})
        if not latest.get("block_number", "").isdigit() or int(latest["block_number"]) < 3:
            raise RuntimeError(f"runtime did not expose the mined transaction state: {latest!r}")

        result = {
            "status": "PASS",
            "image": image,
            "image_id": image_id,
            "user": "1000:1000",
            "security": {"network": "internal with no external routing", "read_only_root": True,
                         "capabilities": "ALL dropped", "no_new_privileges": True,
                         "writable_paths": ["/tmp", "/workspace", "/runtime-state"]},
            "chain_id": chain_id,
            "contract_address": address,
            "deployment_receipt": receipt,
            "code_query": contract,
            "successful_transaction": transaction,
            "revert_contract_address": revert_address,
            "revert_deployment_receipt": revert_deployed.get("receipt"),
            "reverted_transaction": failed_transaction,
            "latest_block": latest,
        }
        (evidence_dir / "evm-hardhat-runtime.json").write_text(
            json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        return result
    finally:
        logs = run(docker, "logs", container, check=False, timeout=15)
        (evidence_dir / "runtime.log").write_text(logs.stdout + logs.stderr, encoding="utf-8")
        run(docker, "rm", "--force", container, check=False, timeout=30)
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
