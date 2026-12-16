"""Verify workspace isolation and native process limits in a real gVisor Pod."""

import argparse
import io
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import tarfile
from contextlib import ExitStack

from kubernetes_image_identity import matches_manifest_digest


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--kubeconfig", required=True)
    parser.add_argument("--context", required=True)
    parser.add_argument("--image", required=True, help="Immutable workspace image reference")
    parser.add_argument("--probe", required=True, type=Path, help="Static Linux gvisor-limits.c binary for the node architecture")
    parser.add_argument("--output", type=Path)
    args = parser.parse_args()
    if args.output:
        args.output.unlink(missing_ok=True)
    if not re.fullmatch(r"[^\s@]+@sha256:[0-9a-f]{64}", args.image):
        parser.error("--image must be an immutable digest reference")
    repo = Path(__file__).resolve().parents[2]
    limits = {r["type"]: r["hard"] for r in json.loads((repo / "deploy/components/gvisor/process-limits.json").read_text())["rlimits"]}
    probe = args.probe.read_bytes()
    if probe[:6] != b"\x7fELF\x02\x01":
        parser.error("--probe must be a Linux ELF64 executable")
    powershell = shutil.which("pwsh") or shutil.which("powershell")
    if not powershell:
        parser.error("PowerShell is required for the native Harbor pull-secret projection")
    namespace = "chaimir-gvisor-acceptance-" + secrets.token_hex(6)

    def run(command, *, data=None, check=True, timeout=120, env=None):
        result = subprocess.run(command, input=data, capture_output=True, timeout=timeout, env=env)
        if check and result.returncode:
            raise RuntimeError(result.stderr.decode(errors="replace")[-2400:] + result.stdout.decode(errors="replace")[-2400:])
        return result

    def kube(*command, **kwargs):
        return run(["kubectl", "--kubeconfig", args.kubeconfig, "--context", args.context, *command], **kwargs)

    def apply(obj):
        kube("apply", "-f", "-", data=json.dumps(obj).encode())

    def execute(*command, **kwargs):
        return kube("-n", namespace, "exec", "-i", "workspace", "--", *command, **kwargs)

    result = {"image": args.image, "runtime_class": "gvisor", "preexisting_layer_cache_possible": True}
    with ExitStack() as cleanup:
        apply({"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": namespace,
            "labels": {"chaimir.io/purpose": "architecture-validation", "pod-security.kubernetes.io/enforce": "restricted"}}})
        cleanup.callback(kube, "delete", "namespace", namespace, "--wait=true", "--timeout=120s", timeout=130)
        apply({"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy", "metadata": {"name": "deny-all", "namespace": namespace},
            "spec": {"podSelector": {}, "policyTypes": ["Ingress", "Egress"]}})
        projection = ("$ErrorActionPreference='Stop'; Import-Module (Join-Path $env:CHAIMIR_TEST_REPO 'deploy/scripts/lib/HarborPullSecret.psm1'); "
            "Sync-HarborPullSecrets -CredentialPath (Get-HarborPullConfigPath -ConfigPath (Join-Path $env:CHAIMIR_TEST_REPO 'deploy/config/chaimir.env')) "
            "-Context $env:CHAIMIR_TEST_CONTEXT -KubeconfigPath $env:CHAIMIR_TEST_KUBECONFIG -Namespaces $env:CHAIMIR_TEST_NAMESPACE")
        run([powershell, "-NoProfile", "-Command", projection], env=os.environ | {
            "CHAIMIR_TEST_REPO": str(repo), "CHAIMIR_TEST_CONTEXT": args.context,
            "CHAIMIR_TEST_KUBECONFIG": str(Path(args.kubeconfig).resolve()), "CHAIMIR_TEST_NAMESPACE": namespace})
        apply({"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "workspace", "namespace": namespace}, "spec": {
            "runtimeClassName": "gvisor", "automountServiceAccountToken": False, "enableServiceLinks": False,
            "imagePullSecrets": [{"name": "chaimir-harbor-pull"}],
            "securityContext": {"runAsNonRoot": True, "runAsUser": 1000, "runAsGroup": 1000, "fsGroup": 1000, "seccompProfile": {"type": "RuntimeDefault"}},
            "containers": [{"name": "workspace", "image": args.image, "imagePullPolicy": "Always", "command": ["sleep", "3600"],
                "securityContext": {"allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True, "capabilities": {"drop": ["ALL"]}},
                "resources": {"requests": {"cpu": "50m", "memory": "64Mi"}, "limits": {"cpu": "1", "memory": "256Mi"}},
                "volumeMounts": [{"name": "workspace", "mountPath": "/workspace"}, {"name": "tmp", "mountPath": "/tmp"}]}],
            "volumes": [{"name": "workspace", "emptyDir": {"sizeLimit": "128Mi"}}, {"name": "tmp", "emptyDir": {"sizeLimit": "32Mi"}}]}})
        try:
            kube("-n", namespace, "wait", "--for=condition=Ready", "pod/workspace", "--timeout=180s", timeout=190)
            status = json.loads(kube("-n", namespace, "get", "pod/workspace", "-o", "json").stdout)
            node = status["spec"]["nodeName"]
            image_id = status["status"]["containerStatuses"][0]["imageID"]
            assert matches_manifest_digest(image_id, args.image), (
                f"CRI imageID does not prove the requested manifest digest: {image_id!r}"
            )
            node_config = json.loads(kube("get", "--raw", f"/api/v1/nodes/{node}/proxy/configz").stdout)["kubeletconfig"]
            assert type(node_config["podPidsLimit"]) is int and node_config["podPidsLimit"] >= limits["RLIMIT_NPROC"] * 4
            assert all(int(node_config[k]["pid"]) > 0 for k in ("systemReserved", "kubeReserved"))
            result["host_pid_policy"] = {k: node_config[k] for k in ("podPidsLimit", "systemReserved", "kubeReserved")}
            initial = execute("cat", "/proc/1/limits").stdout.decode()
            security = execute("cat", "/proc/1/status").stdout.decode()
            assert re.search(r"^CapEff:\s+0+$", security, re.M)
            assert re.search(r"^CapBnd:\s+0+$", security, re.M)
            for label, value in (("Max processes", limits["RLIMIT_NPROC"]), ("Max open files", limits["RLIMIT_NOFILE"])):
                assert re.search(r"^" + label + r"\s+" + str(value) + r"\s+" + str(value) + r"\s+", initial, re.M), initial
            assert execute("/usr/local/bin/chaimir-workspace", "selftest").stdout.strip() == b"workspace_selftest_ok"
            content = ("真实隔离工作区验证\n" + secrets.token_hex(32) + "\n").encode()
            execute("/usr/local/bin/chaimir-workspace", "write", "/workspace", "src/contract.txt", "new", data=content)
            assert execute("/usr/local/bin/chaimir-workspace", "read", "/workspace", "src/contract.txt").stdout == content
            assert b"/workspace\n1000\nterminal_ok" in execute("/usr/local/bin/chaimir-workspace", "terminal", "/workspace", data=b"pwd; id -u; printf terminal_ok; exit\n").stdout
            for path in ("../etc/passwd", "/etc/passwd"):
                assert execute("/usr/local/bin/chaimir-workspace", "read", "/workspace", path, check=False).returncode != 0
            assert execute("dmesg", check=False).returncode != 0
            assert execute("touch", "/etc/acceptance-probe", check=False).returncode != 0
            execute("sh", "-c", "test ! -e /var/run/secrets/kubernetes.io/serviceaccount/token && test ! -e /root/.docker/config.json")
            assert execute("curl", "--silent", "--connect-timeout", "2", "--max-time", "3", "https://1.1.1.1", check=False).returncode != 0
            archive = io.BytesIO()
            with tarfile.open(fileobj=archive, mode="w") as output:
                entry = tarfile.TarInfo("resource-probe")
                entry.size, entry.mode, entry.uid, entry.gid = len(probe), 0o755, 1000, 1000
                output.addfile(entry, io.BytesIO(probe))
            execute("tar", "-xf", "-", "-C", "/workspace", data=archive.getvalue())
            result["limits"] = []
            for mode in ("files", "processes", "threads"):
                maximum = limits["RLIMIT_NOFILE" if mode == "files" else "RLIMIT_NPROC"]
                outcome = json.loads(execute("/workspace/resource-probe", mode, str(maximum), timeout=90).stdout)
                assert outcome["passed"] is True
                result["limits"].append(outcome)
                print(json.dumps(outcome), flush=True)
            assert execute("/usr/local/bin/chaimir-workspace", "selftest").stdout.strip() == b"workspace_selftest_ok"
            after = json.loads(kube("-n", namespace, "get", "pod/workspace", "-o", "json").stdout)
            assert after["status"]["containerStatuses"][0]["restartCount"] == 0
            assert after["status"]["containerStatuses"][0]["containerID"] == status["status"]["containerStatuses"][0]["containerID"]
            kube("wait", "--for=condition=Ready", "node/" + node, "--timeout=60s")
            result.update(initial_process_limits=True, exec_and_child_limits=True, workspace_isolation=True, workload_not_restarted=True, node_ready=True)
        except BaseException:
            print(kube("-n", namespace, "describe", "pod/workspace", check=False).stdout.decode(errors="replace"))
            raise
    result.update(result="PASS", namespace_and_credentials_removed=True)
    if args.output:
        args.output.write_text(json.dumps(result, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(result), flush=True)


if __name__ == "__main__":
    main()
