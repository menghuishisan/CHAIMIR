"""Exercise a real subgraph and its backing images in an isolated Kubernetes namespace."""

import argparse
import hashlib
import http.client
import json
from pathlib import Path
import re
import secrets
import socket
import subprocess
import time
from urllib.error import URLError
from urllib.request import Request, urlopen

import yaml


ROOT = Path(__file__).resolve().parents[2]
LOADER_IMAGE = "docker.io/kindest/kindnetd:v20260528-9350166c"
REPOSITORIES = {
    "graph": "registry.chaimir.io/infra/thegraph-node",
    "database": "registry.chaimir.io/infra/postgres-graph",
    "ipfs": "registry.chaimir.io/infra/ipfs",
    "chain": "registry.chaimir.io/runtime/evm-geth",
}
MANIFESTS = {
    "graph": ROOT / "images/infra/thegraph-node/manifest.yaml",
    "database": ROOT / "images/infra/postgres-graph/manifest.yaml",
    "ipfs": ROOT / "images/infra/ipfs/manifest.yaml",
    "chain": ROOT / "images/runtime/evm-geth/manifest.yaml",
}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--context", default="docker-desktop")
    parser.add_argument("--node", default="desktop-control-plane")
    parser.add_argument("--subgraph-build", type=Path,
        default=Path(__file__).resolve().parent / "fixtures/graph-subgraph/build")
    parser.add_argument("--evidence-dir", type=Path, required=True)
    for name in REPOSITORIES:
        parser.add_argument("--" + name + "-image", required=True)
    args = parser.parse_args()
    build = args.subgraph_build.resolve()
    if not (build / "subgraph.yaml").is_file():
        parser.error("build the fixture with pnpm install --frozen-lockfile and pnpm run build")
    subgraph = yaml.safe_load((build / "subgraph.yaml").read_text(encoding="utf-8"))
    args.evidence_dir.mkdir(parents=True, exist_ok=True)
    namespace = "chaimir-graph-" + secrets.token_hex(5)
    loader_namespace = namespace + "-loader"
    password = secrets.token_hex(20) + ':@/?#%+&=! 中文 "\\'
    poi_token, deploy_key = secrets.token_hex(32), secrets.token_hex(32)
    images, created_refs, forwards = {}, set(), []
    namespace_created = loader_namespace_created = loader_created = False
    result = {"result": "RUNNING", "context": args.context, "namespace": namespace,
        "network_policy_enforcement": "UNVERIFIED"}

    def redact(value):
        for secret in (password, poi_token, deploy_key):
            value = value.replace(secret, "[redacted]")
        return re.sub(r"postgres(?:ql)?://[^\s@]+@", "postgresql://[redacted]@", value)

    def run(command, data=None, timeout=120, check=True):
        try:
            options = {"input": data, "capture_output": True, "timeout": timeout}
            if data is None:
                options.update(text=True, encoding="utf-8", errors="replace")
            p = subprocess.run(command, **options)
        except subprocess.TimeoutExpired:
            raise RuntimeError("timed out: " + " ".join(command[:5])) from None
        out = p.stdout if isinstance(p.stdout, str) else p.stdout.decode(errors="replace")
        err = p.stderr if isinstance(p.stderr, str) else p.stderr.decode(errors="replace")
        if check and p.returncode:
            raise RuntimeError(redact((err + out)[-3000:]))
        return out

    def kubectl(*args_, data=None, timeout=120, check=True):
        return run(["kubectl", "--context", args.context, *args_], data, timeout, check)

    def ns(*args_, data=None, timeout=120, check=True):
        return kubectl("-n", namespace, *args_, data=data, timeout=timeout, check=check)

    def apply(obj, *, in_business_namespace=True):
        cmd = ("-n", namespace, "apply", "-f", "-") if in_business_namespace else ("apply", "-f", "-")
        kubectl(*cmd, data=json.dumps(obj).encode(), timeout=60)

    def local_image(ref):
        return json.loads(run(["docker", "image", "inspect", ref]))[0]

    def refs_on_node():
        out = kubectl("-n", loader_namespace, "exec", "image-loader", "--",
            "/node-local-bins/ctr", "--address", "/run/containerd/containerd.sock",
            "--namespace", "k8s.io", "images", "ls", "-q", timeout=60)
        return {line.strip() for line in out.splitlines() if line.strip()}

    def loader_pod():
        nonlocal loader_created, loader_namespace_created
        apply({"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": loader_namespace,
            "labels": {"chaimir.io/purpose": "temporary-image-cache-acceptance"}}}, in_business_namespace=False)
        loader_namespace_created = True
        pod = {"apiVersion": "v1", "kind": "Pod", "metadata": {"name": "image-loader", "namespace": loader_namespace},
            "spec": {"nodeSelector": {"kubernetes.io/hostname": args.node},
                "tolerations": [{"key": "node-role.kubernetes.io/control-plane", "operator": "Exists", "effect": "NoSchedule"}],
                "automountServiceAccountToken": False, "restartPolicy": "Never", "terminationGracePeriodSeconds": 2,
                "securityContext": {"seccompProfile": {"type": "RuntimeDefault"}},
                "containers": [{"name": "loader", "image": LOADER_IMAGE, "imagePullPolicy": "Never",
                    "command": ["/bin/sleep", "1800"], "securityContext": {"runAsUser": 0, "runAsGroup": 0,
                        "allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True,
                        "capabilities": {"drop": ["ALL"]}},
                    "volumeMounts": [{"name": "tools", "mountPath": "/node-local-bins", "readOnly": True},
                        {"name": "libs", "mountPath": "/node-libs", "readOnly": True},
                        {"name": "lib64", "mountPath": "/node-lib64", "readOnly": True},
                        {"name": "usr-libs", "mountPath": "/node-usr-libs", "readOnly": True},
                        {"name": "socket", "mountPath": "/run/containerd/containerd.sock"}]}],
                "volumes": [{"name": "tools", "hostPath": {"path": "/usr/local/bin", "type": "DirectoryOrCreate"}},
                    {"name": "libs", "hostPath": {"path": "/lib", "type": "Directory"}},
                    {"name": "lib64", "hostPath": {"path": "/lib64", "type": "DirectoryOrCreate"}},
                    {"name": "usr-libs", "hostPath": {"path": "/usr/lib", "type": "Directory"}},
                    {"name": "socket", "hostPath": {"path": "/run/containerd/containerd.sock", "type": "Socket"}}]}}
        apply(pod, in_business_namespace=False)
        try:
            kubectl("-n", loader_namespace, "wait", "--for=condition=Ready", "pod/image-loader", "--timeout=90s", timeout=100)
        except Exception:
            (args.evidence_dir / "image-loader-pod.yaml").write_text(
                kubectl("-n", loader_namespace, "get", "pod/image-loader", "-o", "yaml", check=False), encoding="utf-8")
            (args.evidence_dir / "image-loader-events.txt").write_text(
                kubectl("-n", loader_namespace, "get", "events", "--sort-by=.lastTimestamp", check=False), encoding="utf-8")
            raise
        loader_created = True

    def preload(name, local_ref):
        info = local_image(local_ref)
        identity = info["Id"]
        canonical = next((v for v in info.get("RepoDigests", []) if v.startswith(REPOSITORIES[name] + "@sha256:")), None)
        if not canonical or canonical.rsplit("@", 1)[1] not in identity:
            raise RuntimeError(name + " image lacks its canonical immutable digest")
        before = refs_on_node()
        saved = subprocess.Popen(["docker", "save", local_ref], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        imported = subprocess.Popen(["kubectl", "--context", args.context, "-n", loader_namespace,
            "exec", "-i", "image-loader", "--", "/node-local-bins/ctr", "--address",
            "/run/containerd/containerd.sock", "--namespace", "k8s.io", "images", "import", "-"],
            stdin=saved.stdout, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        saved.stdout.close()
        try:
            _, import_err = imported.communicate(timeout=600)
            saved.wait(timeout=60)
            save_err = saved.stderr.read()
        except subprocess.TimeoutExpired:
            imported.kill()
            saved.kill()
            raise RuntimeError(name + " containerd import timed out") from None
        if imported.returncode or saved.returncode:
            raise RuntimeError(name + " image import failed: " + redact((import_err + save_err).decode(errors="replace")[-2000:]))
        if canonical not in before:
            kubectl("-n", loader_namespace, "exec", "image-loader", "--", "/node-local-bins/ctr",
                "--address", "/run/containerd/containerd.sock", "--namespace", "k8s.io",
                "images", "tag", "--force", local_ref, canonical, timeout=90)
        after = refs_on_node()
        created_refs.update(after - before)
        if canonical not in after:
            raise RuntimeError(name + " digest alias is missing from the target node")
        images[name] = {"source": local_ref, "id": identity, "reference": canonical}

    def manifest(name):
        return yaml.safe_load(MANIFESTS[name].read_text(encoding="utf-8"))

    def component_deployment(name, *, env=None, port, pvc=None, args_list=None):
        spec = manifest(name)
        if name == "chain":
            flat = spec["resources"]
            resources = {"requests": {"cpu": flat["cpu_request"], "memory": flat["memory_request"]},
                "limits": {"cpu": flat["cpu_limit"], "memory": flat["memory_limit"]}}
            defaults = {"CHAIMIR_RUNTIME_RPC_PORT": "8545", "CHAIMIR_CHAIN_STATE_DIR": "/runtime-state",
                "CHAIMIR_CHAIN_RPC_URL": "http://127.0.0.1:8545"}
        else:
            component = spec["infra"]["resource_spec"]["components"][0]
            resources = component["resources"]
            defaults = {x["name"]: x["value"] for x in component.get("env", [])}
        defaults.update(env or {})
        limits = {k: str(v) for k, v in resources["limits"].items()}
        limits["ephemeral-storage"] = spec["resources"].get("ephemeral_storage_limit", "8Gi")
        requests = {k: str(v) for k, v in resources["requests"].items()}
        envs = [{"name": k, "value": v} for k, v in defaults.items()]
        secret_keys = {"POSTGRES_PASSWORD": "database-password", "POSTGRES_TLS_CERTIFICATE": "database-certificate",
            "POSTGRES_TLS_PRIVATE_KEY": "database-private-key", "GRAPH_POI_ACCESS_TOKEN": "graph-poi-token"}
        for key, secret_key in secret_keys.items():
            if key in defaults:
                envs = [e for e in envs if e["name"] != key]
                envs.append({"name": key, "valueFrom": {"secretKeyRef": {"name": "graph-secrets", "key": secret_key}}})
        if name == "database":
            envs.append({"name": "PGDATA", "value": "/runtime-state/postgres/data"})
        mounts = [{"name": "tmp", "mountPath": "/tmp"}]
        volumes = [{"name": "tmp", "emptyDir": {"sizeLimit": "128Mi"}}]
        if name == "database":
            mounts.append({"name": "socket-dir", "mountPath": "/var/run/postgresql"})
            volumes.append({"name": "socket-dir", "emptyDir": {"sizeLimit": "16Mi"}})
        if pvc:
            mounts.append({"name": "runtime-state", "mountPath": "/runtime-state"})
            volumes.append({"name": "runtime-state", "persistentVolumeClaim": {"claimName": pvc}})
        container = {"name": name, "image": images[name]["reference"], "imagePullPolicy": "Never", "env": envs,
            "resources": {"requests": requests, "limits": limits}, "volumeMounts": mounts,
            "securityContext": {"runAsNonRoot": True, "runAsUser": 1000, "runAsGroup": 1000,
                "allowPrivilegeEscalation": False, "readOnlyRootFilesystem": True,
                "capabilities": {"drop": ["ALL"]}},
            "ports": [{"name": "port-" + str(port), "containerPort": port, "protocol": "TCP"}],
            "readinessProbe": {"tcpSocket": {"port": port}, "periodSeconds": 2, "failureThreshold": 60}}
        if args_list is not None:
            container["args"] = list(args_list)
        obj = {"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": name, "namespace": namespace,
            "labels": {"app": name}}, "spec": {"replicas": 1, "selector": {"matchLabels": {"app": name}},
            "template": {"metadata": {"labels": {"app": name}}, "spec": {
                "nodeSelector": {"kubernetes.io/hostname": args.node},
                "tolerations": [{"key": "node-role.kubernetes.io/control-plane", "operator": "Exists", "effect": "NoSchedule"}],
                "automountServiceAccountToken": False, "enableServiceLinks": False,
                "securityContext": {"runAsNonRoot": True, "runAsUser": 1000, "runAsGroup": 1000,
                    "fsGroup": 1000, "seccompProfile": {"type": "RuntimeDefault"}},
                "containers": [container], "volumes": volumes}}}}
        return obj

    def service(name, ports):
        return {"apiVersion": "v1", "kind": "Service", "metadata": {"name": name, "namespace": namespace,
            "labels": {"app": name}}, "spec": {"selector": {"app": name}, "ports": [
                {"name": "p" + str(port), "port": port, "targetPort": port, "protocol": "TCP"} for port in ports]}}

    def apply_pvc(name, size):
        apply({"apiVersion": "v1", "kind": "PersistentVolumeClaim", "metadata": {"name": name, "namespace": namespace,
            "labels": {"chaimir.io/purpose": "architecture-validation"}}, "spec": {"accessModes": ["ReadWriteOnce"],
            "resources": {"requests": {"storage": size}}}})

    def can_connect(port):
        try:
            with socket.create_connection(("127.0.0.1", port), timeout=0.25):
                return True
        except OSError:
            return False

    def wait(predicate, label, seconds=240):
        stop = time.monotonic() + seconds
        last = None
        while time.monotonic() < stop:
            try:
                value = predicate()
                if value:
                    return value
            except (URLError, TimeoutError, ConnectionError, http.client.RemoteDisconnected, OSError) as exc:
                last = exc
            time.sleep(0.5)
        raise RuntimeError(label + " timed out: " + redact(str(last or "no response")))

    def request(url, value=None, content_type="application/json"):
        body = value if isinstance(value, bytes) else json.dumps(value).encode() if value is not None else None
        with urlopen(Request(url, data=body, headers={"Content-Type": content_type}), timeout=20) as response:
            return json.load(response)

    def request_bytes(url):
        with urlopen(Request(url, data=b"", method="POST"), timeout=20) as response:
            return response.read()

    def forward(name, mappings):
        stop_forward(name)
        ports, pairs = {}, []
        for remote in mappings:
            with socket.socket() as sock:
                sock.bind(("127.0.0.1", 0))
                local = sock.getsockname()[1]
            ports[remote] = local
            pairs.append(str(local) + ":" + str(remote))
        output = (args.evidence_dir / ("port-forward-" + name + ".log")).open("wb")
        proc = subprocess.Popen(["kubectl", "--context", args.context, "-n", namespace,
            "port-forward", "svc/" + name, *pairs, "--address", "127.0.0.1"],
            stdout=output, stderr=subprocess.STDOUT, creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0))
        forwards.append((name, proc, output))
        wait(lambda: proc.poll() is None and all(can_connect(p) for p in ports.values()), "port-forward " + name, 30)
        return {remote: "http://127.0.0.1:" + str(local) for remote, local in ports.items()}

    def stop_forward(name):
        for index in range(len(forwards) - 1, -1, -1):
            current, process, stream = forwards[index]
            if current != name:
                continue
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=5)
            stream.close()
            del forwards[index]

    def rpc(url, method, params):
        response = request(url, {"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
        if "error" in response or "result" not in response:
            raise RuntimeError("JSON-RPC rejected " + method + ": " + json.dumps(response))
        return response["result"]

    def action(name, payload):
        output = run(["kubectl", "--context", args.context, "-n", namespace, "exec", "-i", "deployment/chain", "--",
            "/usr/local/bin/chaimir-geth-adapter", name], json.dumps(payload).encode(), timeout=120)
        return json.loads(output)

    def upload(ipfs_url, data, filename):
        boundary = "chaimir" + secrets.token_hex(16)
        body = ("--" + boundary + '\r\nContent-Disposition: form-data; name="file"; filename="'
            + filename + '"\r\nContent-Type: application/octet-stream\r\n\r\n').encode() + data + (
                '\r\n--' + boundary + '--\r\n').encode()
        added = request(ipfs_url + "/api/v0/add?pin=true", body, "multipart/form-data; boundary=" + boundary)
        return {"/": "/ipfs/" + added["Hash"]}

    def fixture_file(ipfs_url, relative):
        path = (build / relative.replace("\\", "/")).resolve()
        if not path.is_relative_to(build):
            raise RuntimeError("fixture asset escaped its build directory")
        return upload(ipfs_url, path.read_bytes(), path.name)

    def graph_rows(graph_url):
        response = request(graph_url + "/subgraphs/name/school/probe", {"query":
            "{ pingEvents(orderBy: blockNumber) { value blockNumber transactionHash } }"})
        if response.get("errors"):
            if any("has not started syncing yet" in error.get("message", "") for error in response["errors"]):
                return []
            if all("database unavailable" in error.get("message", "").lower() for error in response["errors"]):
                return []
            raise RuntimeError("GraphQL error: " + json.dumps(response["errors"], ensure_ascii=False))
        return (response.get("data") or {}).get("pingEvents", [])

    def pod_for(app):
        pods = json.loads(ns("get", "pods", "-l", "app=" + app, "-o", "json"))["items"]
        if len(pods) != 1:
            raise RuntimeError(app + " must have exactly one Pod")
        return pods[0]

    def ready_replacement(app, old_uid):
        pod = pod_for(app)
        statuses = pod.get("status", {}).get("containerStatuses", [])
        return pod if pod["metadata"]["uid"] != old_uid and pod.get("status", {}).get("phase") == "Running" \
            and statuses and statuses[0].get("ready") else None

    def replace_pod(app):
        old = pod_for(app)
        ns("delete", "pod", old["metadata"]["name"], "--wait=true", "--timeout=90s", timeout=100)
        return wait(lambda: ready_replacement(app, old["metadata"]["uid"]), app + " PVC-backed Pod recovery", 180)

    def save_failure():
        try:
            pods = json.loads(ns("get", "pods", "-o", "json", timeout=30))["items"]
            for pod in pods:
                name = pod["metadata"]["name"]
                logs = ns("logs", name, "--all-containers=true", "--tail=1000", check=False, timeout=30)
                (args.evidence_dir / ("failure-" + name + ".log")).write_text(redact(logs), encoding="utf-8")
            output = ns("get", "pods", "-o", "wide", check=False, timeout=30)
            (args.evidence_dir / "failure-pods.txt").write_text(redact(output), encoding="utf-8")
        except Exception:
            pass

    try:
        for name, repo in REPOSITORIES.items():
            info = local_image(getattr(args, name + "_image"))
            if not any(v.startswith(repo + "@sha256:") for v in info.get("RepoDigests", [])):
                raise RuntimeError(name + " image lacks a repo digest")
        loader_pod()
        for name in REPOSITORIES:
            preload(name, getattr(args, name + "_image"))
        result["images"] = images
        kubectl("-n", loader_namespace, "delete", "pod", "image-loader", "--wait=true", "--timeout=120s", timeout=130)
        loader_created = False

        kubectl("create", "namespace", namespace)
        namespace_created = True
        kubectl("label", "namespace", namespace, "pod-security.kubernetes.io/enforce=restricted",
            "pod-security.kubernetes.io/enforce-version=latest", "chaimir.io/purpose=architecture-validation", "--overwrite")
        for policy_name, spec in (("default-deny", {"podSelector": {}, "policyTypes": ["Ingress", "Egress"]}),
            ("same-namespace-and-dns", {"podSelector": {}, "policyTypes": ["Ingress", "Egress"],
                "ingress": [{"from": [{"podSelector": {}}]}], "egress": [
                    {"to": [{"podSelector": {}}]},
                    {"to": [{"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "kube-system"}}}],
                     "ports": [{"protocol": "UDP", "port": 53}, {"protocol": "TCP", "port": 53}]}]})):
            apply({"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy",
                "metadata": {"name": policy_name, "namespace": namespace}, "spec": spec})
        output = run(["docker", "run", "--rm", "--pull", "never", "--network", "none", "--read-only",
            "--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777,size=16m", "--entrypoint", "sh", args.database_image, "-c",
            "openssl req -x509 -nodes -newkey rsa:2048 -days 1 -subj /CN=database "
            "-addext subjectAltName=DNS:database -keyout /tmp/key -out /tmp/cert 2>/dev/null && cat /tmp/cert /tmp/key"], timeout=60)
        cert, key = output.split("-----BEGIN PRIVATE KEY-----", 1)
        key = "-----BEGIN PRIVATE KEY-----" + key
        apply({"apiVersion": "v1", "kind": "Secret", "metadata": {"name": "graph-secrets", "namespace": namespace},
            "type": "Opaque", "stringData": {"database-password": password, "database-certificate": cert,
                "database-private-key": key, "graph-poi-token": poi_token}})
        for name, size in (("database-state", "4Gi"), ("ipfs-state", "2Gi"), ("chain-state", "2Gi")):
            apply_pvc(name, size)
        resources = [
            component_deployment("database", env={"POSTGRES_PASSWORD": password, "POSTGRES_TLS_CERTIFICATE": cert,
                "POSTGRES_TLS_PRIVATE_KEY": key}, port=5432, pvc="database-state", args_list=("-c", "max_connections=200")),
            service("database", (5432,)),
            component_deployment("ipfs", port=5001, pvc="ipfs-state", args_list=("daemon",)), service("ipfs", (5001,)),
            component_deployment("chain", env={"CHAIMIR_EVM_DEPLOYER_PRIVATE_KEY": deploy_key}, port=8545, pvc="chain-state"),
            service("chain", (8545,)),
            component_deployment("graph", env={"CHAIMIR_GRAPH_RPC_URL": "http://chain:8545",
                "CHAIMIR_GRAPH_POSTGRES_ADDRESS": "database:5432", "CHAIMIR_GRAPH_IPFS_ADDRESS": "http://ipfs:5001",
                "POSTGRES_PASSWORD": password, "GRAPH_POI_ACCESS_TOKEN": poi_token}, port=8000),
        ]
        # The Graph exposes three distinct internal services on one Pod.
        graph_service = service("graph", (8000,))
        graph_service["spec"]["ports"] += [{"name": "admin", "port": 8020, "targetPort": 8020},
            {"name": "index-status", "port": 8030, "targetPort": 8030}]
        resources.append(graph_service)
        # Add admin/status container ports to the declared Graph container contract.
        resources[-2]["spec"]["template"]["spec"]["containers"][0]["ports"] += [
            {"name": "admin", "containerPort": 8020}, {"name": "index-status", "containerPort": 8030}]
        for obj in resources:
            apply(obj)
        result["network_policy_objects_applied"] = ["default-deny", "same-namespace-and-dns"]
        for name in ("database", "ipfs", "chain", "graph"):
            ns("rollout", "status", "deployment/" + name, "--timeout=600s", timeout=610)
        result["deployments_ready"] = True
        graph_ports = forward("graph", (8000, 8020, 8030))
        ipfs_url = forward("ipfs", (5001,))[5001]
        chain_url = forward("chain", (8545,))[8545]
        graph_url, admin_url, status_url = graph_ports[8000], graph_ports[8020], graph_ports[8030]
        wait(lambda: rpc(chain_url, "eth_chainId", []), "Geth JSON-RPC ready", 180)
        wait(lambda: request(status_url + "/graphql", {"query": "{ indexingStatuses { subgraph } }"}).get("data"),
            "Graph indexing endpoint ready", 300)
        topic = rpc(chain_url, "web3_sha3", ["0x" + b"Ping(uint256)".hex()])
        runtime = "6000356000527f" + topic[2:] + "60206000a100"
        size = format(len(bytes.fromhex(runtime)), "02x")
        contract = action("deploy", {"bytecode": "0x60" + size + "600c60003960" + size + "6000f3" + runtime})["contract_address"]
        subgraph["dataSources"][0]["source"]["address"] = contract
        subgraph["schema"]["file"] = fixture_file(ipfs_url, subgraph["schema"]["file"])["/"]
        mapping = subgraph["dataSources"][0]["mapping"]
        for abi in mapping["abis"]:
            abi["file"] = fixture_file(ipfs_url, abi["file"])["/"]
        wasm = (build / mapping["file"].replace("\\", "/")).resolve()
        if not wasm.is_relative_to(build):
            raise RuntimeError("mapping path escaped the built fixture")
        result["mapping_sha256"] = hashlib.sha256(wasm.read_bytes()).hexdigest()
        mapping["file"] = fixture_file(ipfs_url, mapping["file"])["/"]
        manifest_bytes = yaml.safe_dump(subgraph, sort_keys=False).encode()
        cid = upload(ipfs_url, manifest_bytes, "subgraph.yaml")["/"].removeprefix("/ipfs/")
        rpc(admin_url, "subgraph_create", {"name": "school/probe"})
        rpc(admin_url, "subgraph_deploy", {"name": "school/probe", "ipfs_hash": cid})
        first = action("tx", {"to": contract, "data": "0x" + format(7, "064x")})
        wait(lambda: len(graph_rows(graph_url)) == 1 and graph_rows(graph_url)[0]["value"] == "7", "first event indexed")
        large = (1 << 200) + 9007199254740993
        second = action("tx", {"to": contract, "data": "0x" + format(large, "064x")})
        wait(lambda: len(graph_rows(graph_url)) == 2 and graph_rows(graph_url)[1]["value"] == str(large), "large event indexed")
        ipfs_id = request(ipfs_url + "/api/v0/id", {})["ID"]
        stop_forward("ipfs")
        replace_pod("ipfs")
        ipfs_url = forward("ipfs", (5001,))[5001]
        wait(lambda: request(ipfs_url + "/api/v0/id", {}).get("ID") == ipfs_id, "Kubo identity after PVC restart", 120)
        # The root manifest CID is pinned by Kubo and must remain readable after replacement.
        root_manifest = request_bytes(ipfs_url + "/api/v0/cat?arg=" + cid)
        if root_manifest != manifest_bytes:
            raise RuntimeError("Kubo PVC replacement changed subgraph manifest content")
        replace_pod("graph")
        graph_ports = forward("graph", (8000, 8020, 8030))
        graph_url, admin_url, status_url = graph_ports[8000], graph_ports[8020], graph_ports[8030]
        wait(lambda: len(graph_rows(graph_url)) == 2 and graph_rows(graph_url)[1]["value"] == str(large), "Graph history after Pod restart")
        stop_forward("chain")
        replace_pod("chain")
        chain_url = forward("chain", (8545,))[8545]
        chain_id = wait(lambda: rpc(chain_url, "eth_chainId", []), "Geth state after PVC restart", 180)
        if rpc(chain_url, "eth_getCode", [contract, "latest"]) == "0x":
            raise RuntimeError("Geth PVC restart lost the deployed contract")
        third = action("tx", {"to": contract, "data": "0x" + format(42, "064x")})
        wait(lambda: len(graph_rows(graph_url)) == 3 and graph_rows(graph_url)[2]["value"] == "42", "event after chain restart")
        status = request(status_url + "/graphql", {"query":
            "{ indexingStatuses { subgraph health fatalError { message } chains { network latestBlock { number } } } }"})["data"]["indexingStatuses"][0]
        if status["health"] != "healthy":
            raise RuntimeError("subgraph is unhealthy: " + json.dumps(status, ensure_ascii=False))
        tls_query = 'PGPASSWORD="$POSTGRES_PASSWORD" PGSSLMODE=require psql -h 127.0.0.1 -U postgres -d graph -XAtq -v ON_ERROR_STOP=1 '
        tls_query += '-c "SELECT count(*) > 1 AND bool_and(ssl) FROM pg_stat_ssl JOIN pg_stat_activity USING(pid) '
        tls_query += "WHERE datname='graph' AND client_addr IS NOT NULL\""
        tls = ns("exec", "deployment/database", "--", "sh", "-c", tls_query)
        if tls.strip() != "t":
            raise RuntimeError("live Graph PostgreSQL connections are not all encrypted with TLS")
        stop_forward("graph")
        replace_pod("database")
        graph_ports = forward("graph", (8000, 8020, 8030))
        graph_url, admin_url, status_url = graph_ports[8000], graph_ports[8020], graph_ports[8030]
        wait(lambda: len(graph_rows(graph_url)) == 3 and graph_rows(graph_url)[2]["value"] == "42",
            "Graph recovers its durable index after PostgreSQL PVC replacement", 240)
        tls = ns("exec", "deployment/database", "--", "sh", "-c", tls_query)
        if tls.strip() != "t":
            raise RuntimeError("Graph database sessions are not TLS after PostgreSQL Pod replacement")
        security = {}
        for name in REPOSITORIES:
            pod = pod_for(name)
            container, pod_ctx = pod["spec"]["containers"][0], pod["spec"]["securityContext"]
            image_id = pod["status"]["containerStatuses"][0]["imageID"]
            ctx = container["securityContext"]
            if not image_id.endswith(images[name]["id"].removeprefix("sha256:")):
                raise RuntimeError(name + " Pod image digest does not match the local Docker image")
            if (pod_ctx.get("runAsUser") != 1000 or pod_ctx.get("runAsGroup") != 1000
                or pod_ctx.get("seccompProfile", {}).get("type") != "RuntimeDefault"
                or ctx.get("readOnlyRootFilesystem") is not True or ctx.get("allowPrivilegeEscalation") is not False
                or ctx.get("capabilities", {}).get("drop") != ["ALL"]
                or pod["spec"].get("automountServiceAccountToken") is not False or pod["spec"].get("nodeName") != args.node):
                raise RuntimeError(name + " Pod violates the restricted runtime contract")
            state = [m for m in container.get("volumeMounts", []) if m["mountPath"] == "/runtime-state"]
            if (name == "graph" and state) or (name != "graph" and len(state) != 1):
                raise RuntimeError(name + " has an invalid persistent-state mount")
            security[name] = {"imageID": image_id, "uid": pod_ctx["runAsUser"], "readonlyRoot": ctx["readOnlyRootFilesystem"],
                "node": pod["spec"]["nodeName"], "statePVC": state[0]["name"] if state else None}
        result.update({"result": "PASS", "images": images, "subgraph_cid": cid, "contract_address": contract,
            "transaction_hashes": [first["tx_hash"], second["tx_hash"], third["tx_hash"]],
            "graphql_values": [item["value"] for item in graph_rows(graph_url)],
            "large_integer_exact_across_restarts": str(large), "graph_indexing_status": status,
            "postgres_graph_sessions_all_tls": True, "ipfs_identity_persisted_after_pod_replacement": True,
            "ipfs_manifest_bytes_after_pod_replacement": bool(root_manifest),
            "graph_history_persisted_after_pod_replacement": True, "database_index_survives_pod_replacement": True,
            "chain_id_after_pod_replacement": chain_id,
            "restricted_runtime": security,
            "network_policy_enforcement": "UNVERIFIED; policy objects applied, CNI dataplane not exercised"})
    except Exception as error:
        message = redact(str(error))
        result.update({"result": "BLOCKED" if any(x in message.lower() for x in
            ("imagepull", "errimage", "failed to schedule", "timed out", "pending")) else "FAIL", "error": message})
        if namespace_created:
            save_failure()
        raise
    finally:
        for _, process, stream in reversed(forwards):
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait(timeout=5)
            stream.close()
        if namespace_created:
            kubectl("delete", "namespace", namespace, "--wait=true", "--timeout=120s", timeout=130, check=False)
            result["business_namespace_and_PVCs_removed"] = True
        if loader_created:
            kubectl("-n", loader_namespace, "delete", "pod", "image-loader", "--wait=true", "--timeout=30s",
                timeout=40, check=False)
            loader_created = False
        if created_refs:
            try:
                loader_pod()
                for ref in sorted(created_refs):
                    kubectl("-n", loader_namespace, "exec", "image-loader", "--", "/node-local-bins/ctr",
                        "--address", "/run/containerd/containerd.sock", "--namespace", "k8s.io", "images", "rm", ref,
                        timeout=45, check=False)
            except Exception as cleanup_error:
                result["containerd_ref_cleanup"] = "FAILED: " + redact(str(cleanup_error))
            finally:
                loader_created = False
        if loader_namespace_created:
            kubectl("delete", "namespace", loader_namespace, "--wait=true", "--timeout=60s", timeout=70, check=False)
        (args.evidence_dir / "result.json").write_text(json.dumps(result, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(result, ensure_ascii=False), flush=True)


if __name__ == "__main__":
    main()
