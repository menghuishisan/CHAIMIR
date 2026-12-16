"""Use production sandbox identities and real M7 workloads on a qualified cluster."""

import base64
import hashlib
import io
import json
import os
from pathlib import Path
from datetime import datetime, timedelta, timezone
import secrets
import shutil
import subprocess
import tarfile
import time
from urllib.parse import quote

import yaml

from kubernetes_image_identity import matches_manifest_digest


EXPERIMENT_RUNTIMES = {"first": "evm-foundry", "second": "evm-hardhat"}


def contract_matches(expected, actual):
    metadata = actual.get("metadata", {})
    if any(actual.get(key) != expected[key] for key in ("apiVersion", "kind")) or any(
            metadata.get("labels", {}).get(key) != value
            for key, value in expected["metadata"].get("labels", {}).items()):
        return False
    kind = expected["kind"]
    if kind == "Namespace":
        return metadata.get("deletionTimestamp") is None and actual.get("status", {}).get("phase") == "Active"
    if kind == "ServiceAccount":
        return (expected.get("automountServiceAccountToken", True) ==
                actual.get("automountServiceAccountToken", True) and
                expected.get("imagePullSecrets", []) == actual.get("imagePullSecrets", []))
    if kind in ("Role", "ClusterRole"):
        return expected.get("rules", []) == actual.get("rules", [])
    if kind in ("RoleBinding", "ClusterRoleBinding"):
        return (expected.get("roleRef") == actual.get("roleRef") and
                expected.get("subjects", []) == actual.get("subjects", []))
    if kind == "ValidatingAdmissionPolicy":
        spec = expected["spec"]
        match = spec["matchConstraints"]
        spec = {**spec, "matchConstraints": {
            "matchPolicy": "Equivalent", "namespaceSelector": {}, "objectSelector": {}, **match,
            "resourceRules": [{"scope": "*", **rule} for rule in match["resourceRules"]],
        }}
        return spec == actual.get("spec")
    return "spec" in expected and expected["spec"] == actual.get("spec")


def prepare(args, clean, tmp, host_env, kubectl, require, mode, runtime_mnemonic):
    root = Path(__file__).resolve().parents[2]
    deadline = time.monotonic() + 180
    while True:
        qualified = kubectl("get", "nodes", "-l", "chaimir.io/runtime-gvisor=true", "-o", "json",
                            "--request-timeout=2s", check=False)
        if qualified.returncode == 0:
            nodes = json.loads(qualified.stdout)["items"]
            if nodes and all(any(condition["type"] == "Ready" and condition["status"] == "True"
                                 for condition in node["status"].get("conditions", [])) for node in nodes):
                break
        require(time.monotonic() < deadline, "Target Kubernetes cluster did not restore its qualified Ready nodes")
        time.sleep(1)
    metrics_deadline = time.monotonic() + 90
    metrics_error = "Kubernetes metrics.k8s.io API is not available"
    ready_nodes = set()
    usage = {}
    while time.monotonic() < metrics_deadline:
        metrics_response = kubectl("get", "--raw", "/apis/metrics.k8s.io/v1beta1/nodes", check=False)
        if metrics_response.returncode == 0:
            metrics = json.loads(metrics_response.stdout)
            usage = {item.get("metadata", {}).get("name"): item.get("usage", {})
                     for item in metrics.get("items", [])}
            cluster_nodes = json.loads(kubectl("get", "nodes", "-o", "json").stdout)["items"]
            ready_nodes = {node["metadata"]["name"] for node in cluster_nodes if any(
                condition["type"] == "Ready" and condition["status"] == "True"
                for condition in node["status"].get("conditions", []))}
            if ready_nodes and ready_nodes <= usage.keys() and all(
                    usage[name].get("cpu") and usage[name].get("memory") for name in ready_nodes):
                break
            metrics_error = "Kubernetes metrics.k8s.io has no current CPU/memory usage for every Ready node"
        else:
            metrics_error = "Kubernetes metrics.k8s.io API is required before experiment/contest acceptance: " + \
                metrics_response.stderr[-800:]
        time.sleep(2)
    else:
        require(False, metrics_error)
    nodes = json.loads(kubectl("get", "nodes", "-o", "json").stdout)["items"]
    require(len(nodes) >= 3, "Real M7/M8 acceptance requires at least three Kubernetes nodes")
    docker = ["docker", "--host", "npipe:////./pipe/dockerDesktopLinuxEngine" if os.name == "nt"
              else "unix:///var/run/docker.sock"]
    for node in nodes:
        inspected = subprocess.run([*docker, "inspect", node["metadata"]["name"]], capture_output=True,
                                    text=True, encoding="utf-8", errors="replace", timeout=20)
        require(inspected.returncode == 0 and
                json.loads(inspected.stdout)[0]["Config"].get("Labels", {}).get("io.x-k8s.kind.cluster") == args.kind_cluster,
                "Selected Kubernetes context is not the explicitly named local Kind cluster")
    (args.evidence_dir / "kubernetes-node-metrics.json").write_text(json.dumps({
        "api": "/apis/metrics.k8s.io/v1beta1/nodes",
        "ready_nodes": sorted(ready_nodes),
        "metrics": {name: usage[name] for name in sorted(ready_nodes)},
    }, ensure_ascii=False, indent=2), encoding="utf-8")
    run_id = secrets.token_hex(12)
    objects = []
    shared_policy_resources = set()
    shared_rbac_resources = set()
    static_namespaces = {}
    for source in ("deploy/base/namespaces/namespaces.yaml", "deploy/base/rbac/backend-sa.yaml",
                   "deploy/base/admission/sandbox-namespace-policy.yaml"):
        rendered = kubectl("create", "--dry-run=client", "--validate=false",
                           "-f", str(root / source), "-o", "json").stdout.strip()
        decoder = json.JSONDecoder()
        while rendered:
            item, end = decoder.raw_decode(rendered)
            if item["kind"] == "Namespace":
                if item["metadata"]["name"] in ("chaimir-system", "chaimir-prepull"):
                    static_namespaces[item["metadata"]["name"]] = item
            else:
                objects.append(item)
                if source.endswith("backend-sa.yaml"):
                    shared_rbac_resources.add((item["kind"], item["metadata"]["name"]))
                if source.endswith("sandbox-namespace-policy.yaml") and item["kind"] in (
                        "ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding"):
                    shared_policy_resources.add((item["kind"], item["metadata"]["name"]))
            rendered = rendered[end:].lstrip()
    # Static project namespaces may be shared with the test cluster, but their
    # declared metadata must already match the deployment contract.
    reused_static_namespaces = []
    for name in ("chaimir-system", "chaimir-prepull"):
        current = kubectl("get", "namespace", name, "--ignore-not-found", "-o", "json")
        if not current.stdout.strip():
            objects.insert(0, static_namespaces[name])
        else:
            require(contract_matches(static_namespaces[name], json.loads(current.stdout)),
                    "Existing project namespace differs from the deployment contract: " + name)
            reused_static_namespaces.append(name)
    reused_shared_policies = []
    reused_shared_rbac = []
    reused_resource_keys = set()
    for item in objects:
        meta = item["metadata"]
        namespace = ["-n", meta["namespace"]] if "namespace" in meta else []
        current = kubectl("get", item["kind"], meta["name"], *namespace, "--ignore-not-found", "-o", "json")
        if current.stdout.strip():
            shared_key = (item["kind"], meta["name"])
            if shared_key in shared_policy_resources:
                require(contract_matches(item, json.loads(current.stdout)),
                        "Existing cluster admission policy differs from the project contract: " + meta["name"])
                reused_shared_policies.append({"kind": item["kind"], "name": meta["name"],
                                               "verification": "matches current source manifest"})
                reused_resource_keys.add(shared_key)
                continue
            if shared_key in shared_rbac_resources:
                require(contract_matches(item, json.loads(current.stdout)),
                        "Existing backend RBAC differs from the project contract: " + meta["name"])
                reused_shared_rbac.append({"kind": item["kind"], "name": meta["name"],
                                           "verification": "matches current source manifest"})
                reused_resource_keys.add(shared_key)
                continue
            require(False, "Full sandbox acceptance requires isolated test resources: " + meta["name"])
        meta.setdefault("labels", {})["chaimir.io/acceptance"] = run_id

    (args.evidence_dir / "kubernetes-shared-prerequisites.json").write_text(json.dumps({
        "reused_project_namespaces": reused_static_namespaces,
        "reused_project_admission_policies": reused_shared_policies,
        "reused_project_backend_rbac": reused_shared_rbac,
        "kind_cluster": args.kind_cluster,
        "kind_nodes": sorted(node["metadata"]["name"] for node in nodes),
        "verified_against": ["deploy/base/namespaces/namespaces.yaml",
                             "deploy/base/admission/sandbox-namespace-policy.yaml"],
    }, ensure_ascii=False, indent=2), encoding="utf-8")

    def remove(item):
        meta = item["metadata"]
        namespace = ["-n", meta["namespace"]] if "namespace" in meta else []
        current = kubectl("get", item["kind"], meta["name"], *namespace, "--ignore-not-found", "-o", "json")
        if not current.stdout.strip():
            return
        require(json.loads(current.stdout)["metadata"].get("labels", {}).get("chaimir.io/acceptance") == run_id,
                "Acceptance resource ownership changed: " + meta["name"])
        kubectl("delete", item["kind"], meta["name"], *namespace, "--wait=true", "--timeout=60s")

    for item in objects:
        if (item["kind"], item["metadata"]["name"]) in reused_resource_keys:
            continue
        kubectl("create", "-f", "-", data=json.dumps(item))
        clean.callback(remove, item)

    namespaces_to_project = []
    for name in ("chaimir-system", "chaimir-prepull"):
        if name not in reused_static_namespaces:
            namespaces_to_project.append(name)
    if reused_static_namespaces:
        powershell = shutil.which("pwsh") or shutil.which("powershell")
        require(powershell, "PowerShell is required to verify the formal Harbor pull credential")
        credential = subprocess.run([powershell, "-NoProfile", "-Command",
            "Import-Module (Join-Path $env:CHAIMIR_TEST_REPO 'deploy/scripts/lib/HarborPullSecret.psm1'); "
            "Get-HarborPullConfigPath -ConfigPath (Join-Path $env:CHAIMIR_TEST_REPO 'deploy/config/chaimir.env')"],
            capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=30,
            env={**os.environ, "CHAIMIR_TEST_REPO": str(root)})
        require(credential.returncode == 0 and credential.stdout.strip(),
                "Formal Harbor credential is unavailable for read-only comparison")
        credential_bytes = Path(credential.stdout.strip()).read_bytes()
        for name in reused_static_namespaces:
            current = json.loads(kubectl("get", "secret", "chaimir-harbor-pull", "-n", name, "-o", "json").stdout)
            require(current.get("type") == "kubernetes.io/dockerconfigjson" and
                    base64.b64decode(current.get("data", {}).get(".dockerconfigjson", ""), validate=True) == credential_bytes,
                    "Existing project Harbor pull Secret differs from the local credential: " + name)
    verified_harbor_secrets = [{"namespace": name, "verification": "matches formal credential bytes"}
                               for name in reused_static_namespaces]
    if namespaces_to_project:
        powershell = shutil.which("pwsh") or shutil.which("powershell")
        require(powershell, "PowerShell is required for the formal Harbor pull-secret projection")
        projection = ("$ErrorActionPreference='Stop'; "
                      "Import-Module (Join-Path $env:CHAIMIR_TEST_REPO 'deploy/scripts/lib/HarborPullSecret.psm1'); "
                      "Sync-HarborPullSecrets -CredentialPath (Get-HarborPullConfigPath "
                      "-ConfigPath (Join-Path $env:CHAIMIR_TEST_REPO 'deploy/config/chaimir.env')) "
                      "-Context $env:CHAIMIR_TEST_CONTEXT -KubeconfigPath $env:CHAIMIR_TEST_KUBECONFIG "
                      "-Namespaces ($env:CHAIMIR_TEST_NAMESPACES -split ',')")
        projected = subprocess.run([powershell, "-NoProfile", "-Command", projection], capture_output=True,
                                  text=True, encoding="utf-8", errors="replace", timeout=60, env={**os.environ,
                                      "CHAIMIR_TEST_REPO": str(root), "CHAIMIR_TEST_CONTEXT": args.kube_context,
                                      "CHAIMIR_TEST_KUBECONFIG": str(args.kubeconfig),
                                      "CHAIMIR_TEST_NAMESPACES": ",".join(namespaces_to_project)})
        require(projected.returncode == 0, "Harbor pull-secret projection failed: " + projected.stderr[-1200:])
    shared_prerequisites = json.loads((args.evidence_dir / "kubernetes-shared-prerequisites.json").read_text(encoding="utf-8"))
    shared_prerequisites["verified_harbor_pull_secrets"] = verified_harbor_secrets
    (args.evidence_dir / "kubernetes-shared-prerequisites.json").write_text(
        json.dumps(shared_prerequisites, ensure_ascii=False, indent=2), encoding="utf-8")

    runtime_secret_name = "chaimir-secret"
    runtime_secret_keys = sorted({key
        for manifest_path in sorted((root / "images/runtime").glob("*/manifest.yaml"))
        for key in yaml.safe_load(manifest_path.read_text(encoding="utf-8")).get("env_keys", {}).get("secret", [])})
    require(runtime_secret_keys and "CHAIMIR_EVM_DEPLOYER_MNEMONIC" in runtime_secret_keys,
            "Runtime image manifests declare no usable runtime Secret contract")
    runtime_secret_values = {
        "CHAIMIR_EVM_DEPLOYER_MNEMONIC": runtime_mnemonic,
        "CHAIMIR_EVM_DEPLOYER_PRIVATE_KEY": f"{secrets.randbelow(0xFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFEBAAEDCE6AF48A03BBFD25E8CD0364140 - 1) + 1:064x}",
        "OP_GETH_JWT_SECRET": secrets.token_hex(32),
    }
    require(all(runtime_secret_values.get(key) for key in runtime_secret_keys),
            "Runtime image manifests added a Secret key without an acceptance value generator: " +
            ", ".join(key for key in runtime_secret_keys if not runtime_secret_values.get(key)))
    external_secrets = kubectl("get", "externalsecrets.external-secrets.io", "-n", "chaimir-system",
                               "-o", "json", check=False)
    if external_secrets.returncode == 0:
        managed_targets = [item.get("spec", {}).get("target", {}).get("name")
                           for item in json.loads(external_secrets.stdout).get("items", [])]
        require(runtime_secret_name not in managed_targets,
                "Acceptance will not shadow an ExternalSecret-managed runtime credential")
    current_secret = kubectl("get", "secret", runtime_secret_name, "-n", "chaimir-system",
                             "--ignore-not-found", "-o", "json")
    runtime_secret_evidence = args.evidence_dir / (mode + "-runtime-secret.json")

    def write_runtime_secret_evidence(source, cleanup, ownership=None):
        runtime_secret_evidence.write_text(json.dumps({
            "namespace": "chaimir-system", "secret": runtime_secret_name,
            "keys": runtime_secret_keys, "source": source, "cleanup": cleanup,
            "ownership": ownership,
        }, indent=2), encoding="utf-8")

    if current_secret.stdout.strip():
        secret_object = json.loads(current_secret.stdout)
        secret_data = secret_object.get("data", {})
        require(all(isinstance(secret_data.get(key), str) and
                    bool(base64.b64decode(secret_data[key], validate=True)) for key in runtime_secret_keys),
                "Existing platform Secret lacks runtime manifest credentials; it was left unchanged")
        write_runtime_secret_evidence("existing-platform-secret", "preserved")
    else:
        require(bool(runtime_mnemonic.strip()), "A disposable EVM runtime credential is required for acceptance")
        acceptance_id = secrets.token_hex(12)
        expected_data = {key: base64.b64encode(runtime_secret_values[key].encode("utf-8")).decode("ascii")
                         for key in runtime_secret_keys}
        secret_object = {
            "apiVersion": "v1", "kind": "Secret",
            "metadata": {"name": runtime_secret_name, "namespace": "chaimir-system", "labels": {
                "app.kubernetes.io/part-of": "chaimir",
                "chaimir.io/managed-by": "chaimir-acceptance",
                "chaimir.io/acceptance": acceptance_id,
            }},
            "type": "Opaque", "data": expected_data,
        }
        created_secret = json.loads(kubectl("create", "-f", "-", "-o", "json",
                                            data=json.dumps(secret_object)).stdout)
        created_uid = created_secret["metadata"]["uid"]
        ownership = {"uid": created_uid, "acceptance_label": acceptance_id}

        def remove_runtime_secret():
            current = kubectl("get", "secret", runtime_secret_name, "-n", "chaimir-system",
                              "--ignore-not-found", "-o", "json")
            if not current.stdout.strip():
                write_runtime_secret_evidence("disposable-acceptance-secret", "already-absent", ownership)
                return
            current_object = json.loads(current.stdout)
            metadata = current_object["metadata"]
            require(metadata.get("uid") == created_uid and
                    metadata.get("labels", {}).get("chaimir.io/managed-by") == "chaimir-acceptance" and
                    metadata.get("labels", {}).get("chaimir.io/acceptance") == acceptance_id and
                    not metadata.get("ownerReferences") and current_object.get("data") == expected_data,
                    "Temporary acceptance Secret ownership or contents changed; refusing removal")
            kubectl("delete", "secret", runtime_secret_name, "-n", "chaimir-system", "--wait=true")
            write_runtime_secret_evidence("disposable-acceptance-secret", "removed", ownership)

        clean.callback(remove_runtime_secret)
        require(created_secret.get("data") == expected_data and
                created_secret["metadata"].get("labels", {}).get("chaimir.io/acceptance") == acceptance_id and
                not created_secret["metadata"].get("ownerReferences"),
                "Temporary acceptance Secret changed during creation")
        write_runtime_secret_evidence("disposable-acceptance-secret", "pending-removal", ownership)
    cluster = json.loads(kubectl("config", "view", "--minify", "--raw", "--flatten",
                                 "-o", "jsonpath={.clusters[0].cluster}").stdout)

    def identity(name):
        token = kubectl("create", "token", name, "-n", "chaimir-system", "--duration=1h").stdout.strip()
        require(token, "Scoped Kubernetes token is missing")
        path = tmp / (name + ".kubeconfig.json")
        path.write_text(json.dumps({"apiVersion": "v1", "kind": "Config", "current-context": "acceptance",
            "clusters": [{"name": "acceptance", "cluster": cluster}],
            "contexts": [{"name": "acceptance", "context": {"cluster": "acceptance", "user": name}}],
            "users": [{"name": name, "user": {"token": token}}]}), encoding="utf-8")
        return path

    backend = identity("chaimir-backend")
    provisioner = identity("chaimir-sandbox-rbac-provisioner")
    selector = "app=chaimir,chaimir.io/managed-by=chaimir-backend,chaimir.io/sandbox=true"
    tenant_sandbox_selector = selector + ",chaimir.io/tenant-id!=0"
    namespaces = json.loads(kubectl("get", "namespaces", "-l", selector, "-o", "json").stdout)["items"]
    active_platform_selftests = []
    for item in namespaces:
        meta = item["metadata"]
        labels = meta.get("labels", {})
        if labels.get("chaimir.io/tenant-id") != "0":
            require(False, "Business acceptance requires an exclusive cluster for tenant sandboxes: " + meta["name"])
        sandbox_id = labels.get("chaimir.io/sandbox-id", "")
        cleanup_after = meta.get("annotations", {}).get("chaimir.io/selftest-cleanup-after", "")
        require(meta["name"] == "sbx-selftest-" + sandbox_id and sandbox_id.isdigit() and cleanup_after and
                meta.get("deletionTimestamp") is None and item.get("status", {}).get("phase") == "Active",
                "Existing platform sandbox is not a live, cleanup-bounded selftest: " + meta["name"])
        try:
            cleanup_deadline = datetime.fromisoformat(cleanup_after.replace("Z", "+00:00"))
        except ValueError:
            cleanup_deadline = datetime.min.replace(tzinfo=timezone.utc)
        require(cleanup_deadline > datetime.now(timezone.utc),
                "Existing platform selftest exceeded its cleanup deadline: " + meta["name"])
        active_platform_selftests.append({"name": meta["name"], "uid": meta["uid"],
                                          "sandbox_id": sandbox_id, "cleanup_after": cleanup_after,
                                          "verification": "tenant-0 platform selftest with a future cleanup deadline"})
    prerequisites_path = args.evidence_dir / "kubernetes-shared-prerequisites.json"
    prerequisites = json.loads(prerequisites_path.read_text(encoding="utf-8"))
    prerequisites["active_platform_selftests"] = active_platform_selftests
    prerequisites["tenant_sandbox_isolation"] = "no tenant-owned sandbox existed before acceptance"
    prerequisites_path.write_text(json.dumps(prerequisites, ensure_ascii=False, indent=2), encoding="utf-8")

    def remove_sandboxes():
        for item in json.loads(kubectl("get", "namespaces", "-l", tenant_sandbox_selector, "-o", "json").stdout)["items"]:
            meta = item["metadata"]
            require(meta["name"].startswith("sbx-") and
                    meta["labels"].get("chaimir.io/sandbox-id", "").isdigit() and
                    meta["labels"].get("chaimir.io/tenant-id", "").isdigit(),
                    "Dynamic acceptance namespace lost its ownership identity")
            deleted = kubectl("delete", "namespace", meta["name"], "--wait=true", "--timeout=60s",
                              identity=backend, check=False)
            if deleted.returncode:
                remaining = kubectl("get", "namespace", meta["name"], "--ignore-not-found", "-o", "name")
                require(not remaining.stdout.strip(),
                        f"Kubernetes acceptance namespace cleanup failed for {meta['name']}: {deleted.stderr[-1200:]}")

    clean.callback(remove_sandboxes)
    denied = subprocess.run(["kubectl", "--kubeconfig", str(backend), "delete", "namespace", "chaimir-system",
                             "--dry-run=server"], capture_output=True, text=True, encoding="utf-8", timeout=20)
    require(denied.returncode != 0 and "Chaimir" in denied.stderr,
            "Production admission did not deny deleting a static namespace: " + denied.stderr[-800:])
    denied = subprocess.run(["kubectl", "--kubeconfig", str(backend), "auth", "can-i", "get", "pods", "-n", "default"],
                            capture_output=True, text=True, encoding="utf-8", timeout=15)
    require(denied.returncode != 0 and denied.stdout.strip() == "no", "Backend can read unrelated Pods")
    bad_binding = {"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
        "metadata": {"name": "acceptance-forbidden-binding", "namespace": "chaimir-system"},
        "roleRef": {"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole",
                    "name": "chaimir-backend-sandbox-workload"},
        "subjects": [{"kind": "ServiceAccount", "name": "chaimir-backend", "namespace": "chaimir-system"}]}
    denied = subprocess.run(["kubectl", "--kubeconfig", str(provisioner), "create", "--dry-run=server", "-f", "-"],
                            input=json.dumps(bad_binding), capture_output=True, text=True, encoding="utf-8", timeout=20)
    require(denied.returncode != 0 and "预配器" in denied.stderr,
            "Provisioner can change the authorization target: " + denied.stderr[-800:])
    log_path = args.evidence_dir / ("kubernetes-" + str(time.time_ns()) + "-provisioner.log")
    log = clean.enter_context(log_path.open("wb"))
    process = subprocess.Popen([args.provisioner], cwd=tmp, stdout=log, stderr=log,
        env={**host_env, "APP_ENV": "test", "LOG_LEVEL": "info", "LOG_FORMAT": "json", "KUBECONFIG_PATH": str(provisioner),
             "SANDBOX_RBAC_PROVISIONER_POLL_INTERVAL_SECONDS": "1"})

    def stop():
        if process.poll() is None:
            process.kill()
        process.wait(timeout=15)

    clean.callback(stop)
    require(process.poll() is None, "Native sandbox provisioner exited during startup")
    print("Kubernetes: production RBAC and admission deny unrelated namespace/Pod access and privilege binding", flush=True)
    return backend


def verify(args, cfg, http, sql, require, wait_for, teacher_token, student_token, school_admin_token, peer, kubectl, public_material, images, versions):
    tenant = http("GET", "/api/v1/me", token=student_token)["account"]["tenant_id"]
    print(f"{cfg['DEPLOY_MODE']}: starting real M7 Kubernetes workspace acceptance", flush=True)
    now = datetime.now(timezone.utc)
    semesters = http("GET", "/api/v1/grade-center/semesters", token=teacher_token) or []
    if not semesters:
        semester_start = now.date().replace(day=1)
        semester_end = semester_start + timedelta(days=120)
        created_semester = http("POST", "/api/v1/grade-center/semesters", {
            "name": "M7/M8 验收学期 " + now.strftime("%Y-%m"),
            "start_date": semester_start.isoformat(), "end_date": semester_end.isoformat(), "is_current": True,
        }, token=school_admin_token)
        semesters = [created_semester]
    semester = next((item for item in semesters if item.get("is_current")), semesters[0])
    course = http("POST", "/api/v1/teaching/courses", {
        "name": "工作区真实课堂 " + secrets.token_hex(4), "semester_id": semester["id"], "type": 2,
        "difficulty": 1, "credits": 1, "schedule": [], "start_at": (now - timedelta(hours=1)).isoformat(),
        "end_at": (now + timedelta(days=7)).isoformat(),
    }, token=teacher_token)
    course_id = course["id"]
    course_path = f"/api/v1/teaching/courses/{course_id}"
    chapter = http("POST", course_path + "/chapters", {"title": "真实工作区", "sort": 1}, token=teacher_token)
    http("POST", f"/api/v1/teaching/chapters/{chapter['id']}/lessons", {
        "title": "工作区与文件保存", "content_type": 2, "content_ref": {"markdown": "在工作区完成文件并保存。"}, "sort": 1,
    }, token=teacher_token)
    published_course = http("POST", course_path + "/publish", token=teacher_token)
    http("POST", "/api/v1/teaching/courses/join", {"invite_code": published_course["invite_code"]}, token=student_token)
    for scenario, chains in (("workspace", {}), ("evm-gas", EXPERIMENT_RUNTIMES),
                             ("evm-twins", {"ledger": "evm-foundry", "peer": "evm-foundry"})):
        verify_environment(args, cfg, http, sql, require, wait_for, teacher_token, student_token, peer,
                           kubectl, public_material, tenant, course_id, scenario, chains, images, versions)


def evm_declaration(http, teacher, require, wait_for, versions, chains):
    require(all(code in versions for code in chains.values()),
            "Missing runtime selftest for selected chain")
    path = "/api/v1/sandbox/catalog"

    def selection():
        catalog = http("GET", path, token=teacher)
        available = {item["code"]: item for item in catalog["runtimes"] or []}
        if not any(item["code"] == "gas-profiler" for item in catalog["tools"] or []):
            return None
        runtimes = []
        for instance, code in chains.items():
            runtime = available.get(code)
            if not runtime or versions[code] not in {image["version"] for image in runtime["images"]}:
                return None
            require({"deploy", "transaction", "query"} <= set(runtime["chain_operations"]),
                    f"{code} does not offer all required actions to the teacher")
            runtimes.append({"instance_code": instance, "runtime_code": code,
                             "image_version": versions[code]})
        return runtimes

    runtimes = wait_for(f"M2 teacher catalog admission of {chains} and gas-profiler", selection, timeout=300)
    declaration = {"runtimes": runtimes, "tools": [{"code": "gas-profiler", "selection": "explicit"}],
                   "infra": [], "links": []}
    preview = http("POST", path + "/composition-preview", declaration, token=teacher)
    require(preview["complete"], "M2 preview did not resolve the receipt analysis environment")
    return declaration


def ready_containers(pods, image):
    return [(pod["metadata"]["name"], container["name"]) for pod in pods for container in pod["spec"]["containers"]
            if container["image"] == image and pod["status"]["phase"] == "Running" and
            pod["spec"].get("runtimeClassName") == "gvisor" and
            any(status["name"] == container["name"] and status["ready"] and
                matches_manifest_digest(status["imageID"], image)
                for status in pod["status"].get("containerStatuses", []))]


def verify_chain_tools(http, student, peer, require, kubectl, namespace, sb_path, state, declaration, proof, previous=None):
    from evm_runtime import deploy_named_pair, ledger_identities, manifest, verify_receipt, verify_summary

    closure = {item["code"]: item["image_url"] for item in proof["image_closure"] if item["category"] == "runtime"}
    tools = {tool["tool_code"]: tool for tool in state["tool_access"]}
    require(["gas-profiler"] in tools["gas-profiler"]["allowed_argv"], "Student cannot use the declared command")
    pods = json.loads(kubectl("get", "pods", "-n", namespace, "-o", "json").stdout)["items"]
    gas, = {item["image_url"] for item in proof["image_closure"]
            if item["category"] == "tool" and item["code"] == "gas-profiler"}
    require(len(ready_containers(pods, gas)) == 1, "Missing ready Gas tool with the frozen digest")
    claims = {name: f"runtime-{name}-runtime-state" for name in proof["query_targets"]}
    ledgers = ledger_identities(lambda *args: kubectl(*args, "-n", namespace), claims)
    actions = state["capabilities"]["chain_operations"]
    results = {}
    targets = {}
    for index, runtime in enumerate(declaration["runtimes"], 1):
        name, code = runtime["instance_code"], runtime["runtime_code"]
        require({"deploy", "transaction", "query"} <= set(actions[name]), f"{name} lost student operations")
        image = closure[name + "/" + code]
        role, container = proof["query_targets"][name].split("/")
        selected = [p for p in pods if p["metadata"]["labels"].get("chaimir.io/pod-role") == role]
        matches = [(pod, c) for pod, c in ready_containers(selected, image) if c == container]
        require(len(matches) == 1 and matches[0] not in targets.values(),
                f"Expected a distinct ready gVisor target for {name} at {role}/{container} with the frozen digest")
        targets[name] = matches[0]
        pod, = [p for p in selected if p["metadata"]["name"] == matches[0][0]]
        uid = pod["metadata"]["uid"]
        require(any(volume["name"] == "runtime-state" and
                    volume.get("persistentVolumeClaim", {}).get("claimName") == claims[name]
                    for volume in pod["spec"]["volumes"]), f"{name} did not mount the expected ledger")
        query = sb_path + "/chain/query?runtime_instance=" + name + "&target="
        http("GET", query + "chainId", token=peer, expected="22023")
        chain_id = int(http("GET", query + "chainId", token=student)["chain_id"])
        if previous:
            old = previous[name]
            require(uid != old["pod_uid"] and ledgers[name] == old["ledger"], f"{name} did not resume on its original volume")
            height = int(http("GET", query + "blockNumber", token=student)["block_number"])
            require(height == int(old["receipt"]["blockNumber"], 16), f"{name} resumed at the wrong block")
            address = old["address"]
        else:
            address, _ = deploy_named_pair(http, sb_path + "/chain/deploy", name, manifest("runtime/" + code), student, peer)
        contract = http("GET", query + quote("code:" + address, safe=""), token=student)
        require(chain_id == 31337 and contract["code"].lower() == "0x6000600055", "Wrong chain or contract code")
        tx = {"runtime_instance": name, "payload": {"target_ref": "sample", "data": "0x" + ("02" if previous else "01") * index}}
        http("POST", sb_path + "/chain/tx", tx, token=peer, expected="22023")
        transaction = http("POST", sb_path + "/chain/tx", tx, token=student, timeout=90)
        receipt = transaction["receipt"]
        require(receipt["to"].lower() == address.lower(), "Wrong transaction target")
        if previous:
            require(int(receipt["blockNumber"], 16) == height + 1, f"{name} did not extend the restored chain")
        command = {"command": ["gas-profiler"], "stdin_base64": base64.b64encode(json.dumps(transaction).encode()).decode()}
        endpoint = sb_path + "/command-tools/gas-profiler/run"
        http("POST", endpoint, command, token=peer, expected="22023")
        response = http("POST", endpoint, command, token=student, timeout=90)
        require(response["exit_code"] == 0, "Analysis command failed")
        results[name] = {"image": image, "chain_id": chain_id, "receipt": receipt, "address": address,
                         "pod_uid": uid, "ledger": ledgers[name],
                         "summary": json.loads(base64.b64decode(response["stdout_base64"], validate=True))}
    for name, result in [*results.items(), *(previous or {}).items()]:
        receipt = result["receipt"]
        for target, (pod, container) in targets.items():
            ledger = json.loads(kubectl("exec", pod, "-n", namespace, "-c", container, "--", "cast", "rpc",
                               "--rpc-url", "http://127.0.0.1:8545", "eth_getTransactionReceipt", receipt["transactionHash"]).stdout)
            if target == name:
                verify_receipt(receipt, ledger)
                verify_summary(ledger, result["summary"])
            else:
                require(ledger is None, f"{name} transaction appeared on {target}")
    return results


def verify_environment(args, cfg, http, sql, require, wait_for, teacher_token, student_token, peer,
                       kubectl, public_material, tenant, course_id, scenario, chains, images, versions):
    linked = bool(chains)
    declaration = evm_declaration(http, teacher_token, require, wait_for, versions, chains) if linked else {
        "runtimes": [], "infra": [], "tools": [], "links": []}
    title = "双链交易与 Gas 分析" if linked else "真实零链工作区"
    evidence_key = cfg["DEPLOY_MODE"] + "-" + scenario
    experiment = http("POST", "/api/v1/experiment/experiments", {
        "course_id": course_id, "name": title + " " + secrets.token_hex(4), "description": "原生归档、保存和回收",
        "collab_mode": 1, "require_report": False, "wizard_step": 4,
        "components": {"envs": [{"id": scenario, **declaration,
                                  "init_assets": [public_material["asset"]],
                                  "access_profile": "experiment", "keep_alive": False, "snapshot_enabled": False}],
                       "sims": [], "checkpoints": [], "stages": []},
    }, token=teacher_token)
    experiment_id = experiment["id"]
    digest = experiment["components"]["envs"][0]["composition_digest"]
    require(digest, "Teacher experiment did not freeze its environment")
    path = f"/api/v1/experiment/experiments/{experiment_id}"
    published = http("POST", path + "/publish", token=teacher_token, timeout=240)
    require(published["status"] == 2, "Real prepared experiment was not published")
    proof = json.loads(sql("SELECT json_build_object('status',p.status,'detail',p.detail,'target_key',encode(p.target_key,'hex'),"
                          "'query_targets',(SELECT json_object_agg(r->>'instance_code',r#>>'{adapter_spec,capability_commands,query,exec_target}') "
                          "FROM jsonb_array_elements(NULLIF(c.snapshot->'runtimes','null'::jsonb)) AS r),"
                          "'desired_nodes',p.desired_nodes,'ready_nodes',p.ready_nodes,'image_closure',c.snapshot->'image_closure') "
                          "FROM sandbox_composition_prepull p JOIN sandbox_composition c USING (composition_digest) "
                          f"WHERE p.composition_digest='{digest}' ORDER BY p.started_at DESC LIMIT 1"))
    expected = {images["tool/workspace"]}
    if linked:
        expected.add(images["tool/gas-profiler"])
        for runtime in declaration["runtimes"]:
            code = runtime["runtime_code"]
            image = images["runtime/" + code]
            expected.add(image)
            require(any(item["category"] == "runtime" and item["code"] == runtime["instance_code"] + "/" + code
                        and item["image_url"] == image and item["version"] == versions[code]
                        for item in proof["image_closure"]), f"Frozen version or image changed for {code}")
    require({item["image_url"] for item in proof["image_closure"]} == expected,
            "Published experiment image closure differs from the admitted images")
    require(proof["status"] == 2 and proof["desired_nodes"] > 0 and proof["ready_nodes"] == proof["desired_nodes"],
            "Publication did not persist real readiness on every target-cluster node")
    print(f"{cfg['DEPLOY_MODE']}: M7 published after real prepull on {proof['ready_nodes']} target nodes", flush=True)
    instance = http("POST", path + "/instances", {}, token=student_token, timeout=240)
    instance_id = instance["instance_id"]
    require(instance["status"] == 2 and len(instance["sandboxes"]) == 1, "M7 did not bind its real M2 sandbox")
    sandbox_id = instance["sandboxes"][0]["sandbox_id"]
    namespace = sql(f"SELECT 'sbx-' || id::text FROM sandbox WHERE tenant_id={tenant} AND id={sandbox_id}")
    require(namespace.startswith("sbx-"), "Business sandbox has no production namespace identity")
    sb_path = f"/api/v1/sandbox/sandboxes/{sandbox_id}"

    def ready():
        state = None
        try:
            state = http("GET", sb_path, token=student_token)
            require(state["status"] not in (4, 5, 6), "Actual sandbox startup failed or was unexpectedly reclaimed")
            return state if state["status"] in (2, 7) and state["phase"] in (2, 4) else None
        except Exception:
            evidence = {"state": state, "namespace": namespace, "sandbox_id": sandbox_id}
            for key, query in {
                "sandbox": f"SELECT row_to_json(s) FROM sandbox s WHERE tenant_id={tenant} AND id={sandbox_id}",
                "activity": "SELECT coalesce(json_agg(json_build_object('pid',pid,'state',state,"
                    "'wait_event_type',wait_event_type,'wait_event',wait_event,'blockers',pg_blocking_pids(pid),"
                    "'query',left(query,600))), '[]') FROM pg_stat_activity WHERE datname=current_database() "
                    "AND backend_type='client backend' AND pid<>pg_backend_pid()",
            }.items():
                try:
                    evidence[key] = json.loads(sql(query))
                except Exception as error:
                    evidence[key] = {"collection_error": str(error)}
            for resource in ("pods", "events"):
                captured = kubectl("get", resource, "-n", namespace, "-o", "json", check=False)
                evidence[resource] = json.loads(captured.stdout) if captured.returncode == 0 else captured.stderr
            (args.evidence_dir / ("kubernetes-failed-" + evidence_key + ".json")).write_text(
                json.dumps(evidence, ensure_ascii=False, indent=2), encoding="utf-8")
            raise

    initial = wait_for("M7 real gVisor sandbox readiness", ready, timeout=180)
    pod = json.loads(kubectl("get", "pod", "workspace", "-n", namespace, "-o", "json").stdout)
    require(pod["spec"]["runtimeClassName"] == "gvisor" and not pod["spec"].get("automountServiceAccountToken", True),
            "Business Pod lost gVisor or token isolation")
    require(len(pod["spec"]["containers"]) == 3 and
            {item["image"] for item in pod["spec"]["containers"]} == {images["tool/workspace"]},
            "Base workspace did not reuse one admitted image across isolated containers")
    runtime_class = json.loads(kubectl("get", "runtimeclass", "gvisor", "-o", "json").stdout)
    require(runtime_class["handler"] == "runsc", "Business RuntimeClass does not select the isolated runsc handler")
    kernel = kubectl("exec", "workspace", "-n", namespace, "-c", "student-shell", "--", "cat", "/proc/version").stdout
    material_path = "/public-assets/" + public_material["member"]
    material = kubectl("exec", "workspace", "-n", namespace, "-c", "student-shell", "--", "cat", material_path).stdout
    require(material == public_material["content"],
            "The student sandbox could not read the clean, ClamAV-scanned experiment material")
    runtime_containers = []
    if getattr(args, "kind_cluster", None):
        docker = ["docker", "--host", "npipe:////./pipe/dockerDesktopLinuxEngine" if os.name == "nt" else "unix:///var/run/docker.sock"]
        node = pod["spec"]["nodeName"]
        inspected = subprocess.run([*docker, "inspect", node], capture_output=True, text=True, timeout=15, check=True)
        require(json.loads(inspected.stdout)[0]["Config"]["Labels"].get("io.x-k8s.kind.cluster") == args.kind_cluster,
                "Business node is outside the requested owned Kind cluster")
        for item in pod["status"]["containerStatuses"]:
            container_id = item["containerID"].removeprefix("containerd://")
            inspected = subprocess.run([*docker, "exec", node, "crictl", "--runtime-endpoint",
                "unix:///run/containerd/containerd.sock", "inspect", container_id],
                capture_output=True, text=True, timeout=15, check=True)
            actual_runtime = json.loads(inspected.stdout)
            require(actual_runtime["info"]["runtimeType"] == "io.containerd.runsc.v1" and
                    actual_runtime["status"]["state"] == "CONTAINER_RUNNING" and
                    actual_runtime["status"]["labels"]["io.kubernetes.pod.uid"] == pod["metadata"]["uid"],
                    "Business container is not actually running with its runsc identity")
            runtime_containers.append({"name": item["name"], "container_id": container_id,
                                       "runtime_type": actual_runtime["info"]["runtimeType"]})
    print(f"{cfg['DEPLOY_MODE']}: M7 business Pod is ready with the isolated runsc handler", flush=True)
    http("GET", sb_path + "/files?path=proof.txt", token=peer, expected="22023")
    analysis = {}
    if linked:
        analysis = verify_chain_tools(http, student_token, peer, require, kubectl, namespace, sb_path,
                                      initial, declaration, proof)
        initial = http("GET", sb_path, token=student_token)
    payload = ("业务工作区原文 " + secrets.token_hex(16) + "\n").encode()
    (args.evidence_dir / ("workspace-ready-" + evidence_key + ".json")).write_text(
        json.dumps({"state": initial, "sandbox": json.loads(sql(
            f"SELECT row_to_json(s) FROM sandbox s WHERE tenant_id={tenant} AND id={sandbox_id}")),
            "runtime_containers": runtime_containers}, ensure_ascii=False, indent=2), encoding="utf-8")
    written = http("PUT", sb_path + "/files", {"relative_path": "proof.txt", "expected_content_sha256": "",
                   "expected_revision": initial["workspace_revision"],
                   "content_base64": base64.b64encode(payload).decode()}, token=student_token)
    actual = http("GET", sb_path + "/files?path=proof.txt", token=student_token)
    require(base64.b64decode(actual["content_base64"]) == payload and
            actual["content_sha256"] == hashlib.sha256(payload).hexdigest(), "Real workspace file changed bytes")
    http("GET", sb_path + "/files?path=" + quote("../judge-private/answer.txt", safe=""),
         token=student_token, expected="22006")
    saved = http("POST", sb_path + "/files/save", {}, token=student_token, timeout=180)
    require(saved["code_hash"] and saved["workspace_revision"] == written["workspace_revision"],
            "File save did not commit its actual workspace revision")
    ref = saved["code_storage_key"]
    require(ref.startswith("s3://" + cfg["OBJECT_STORAGE_BUCKET_CODE"] + "/"),
            "Saved workspace archive is outside its code bucket")
    archive = subprocess.run(["curl", "-qfsS", "--max-time", "15", "--aws-sigv4",
        "aws:amz:" + cfg["OBJECT_STORAGE_REGION"] + ":s3", "--user",
        cfg["OBJECT_STORAGE_ACCESS_KEY"] + ":" + cfg["OBJECT_STORAGE_SECRET_KEY"],
        cfg["OBJECT_STORAGE_ENDPOINT"] + "/" + quote(ref.removeprefix("s3://"), safe="/")],
        capture_output=True, timeout=20)
    require(archive.returncode == 0, "Saved workspace object could not be retrieved")
    require(hashlib.sha256(archive.stdout).hexdigest() == saved["code_hash"], "Stored workspace hash differs from M2")
    with tarfile.open(fileobj=io.BytesIO(archive.stdout), mode="r:*") as tar:
        files = [member for member in tar.getmembers() if member.isfile() and member.name.removeprefix("./") == "proof.txt"]
        require(len(files) == 1 and tar.extractfile(files[0]).read() == payload, "Stored archive lost the real student file")
    print(f"{cfg['DEPLOY_MODE']}: workspace API bytes and persisted S3 archive match", flush=True)
    instance_path = f"/api/v1/experiment/instances/{instance_id}"
    require(http("POST", instance_path + "/pause", token=student_token, timeout=240)["status"] == 3,
            "M7 did not pause its actual sandbox")
    require(http("POST", instance_path + "/resume", token=student_token, timeout=240)["status"] == 2,
            "M7 did not resume its actual sandbox")
    resumed = wait_for("resumed M7 sandbox", ready, timeout=180)
    resumed_analysis = {}
    if linked:
        resumed_analysis = verify_chain_tools(http, student_token, peer, require, kubectl, namespace, sb_path,
                                              resumed, declaration, proof, previous=analysis)
    restored = http("GET", sb_path + "/files?path=proof.txt", token=student_token)
    require(base64.b64decode(restored["content_base64"]) == payload, "Pause/resume lost saved workspace content")
    finished = http("POST", instance_path + "/finish", token=student_token, timeout=240)
    require(finished["status"] == 5, "M7 finish did not settle its resource lifecycle")
    wait_for("M7 Kubernetes namespace cleanup", lambda: not kubectl("get", "namespace", namespace,
             "--ignore-not-found", "-o", "name").stdout.strip(), timeout=60)
    require(sql(f"SELECT status FROM sandbox WHERE tenant_id={tenant} AND id={sandbox_id}") == "5",
            "M2 terminal state did not follow actual cleanup")
    evidence = {"status": "PASS", "mode": cfg["DEPLOY_MODE"], "tenant_id": tenant, "course_id": course_id, "experiment_id": experiment_id,
        "instance_id": instance_id, "sandbox_id": sandbox_id, "composition_digest": digest, "prepull": proof, "scenario": scenario, "analysis": analysis,
        "resumed_analysis": resumed_analysis,
        "public_material": {"path": material_path, "expected_sha256": public_material["asset"]["expected_sha256"],
                            "student_read_matches_upload": True},
        "pod_uid": pod["metadata"]["uid"], "node": pod["spec"]["nodeName"],
        "kernel_version": kernel, "runtime_containers": runtime_containers,
        "images": [{"name": item["name"], "imageID": item["imageID"]} for item in pod["status"]["containerStatuses"]],
        "file_sha256": hashlib.sha256(payload).hexdigest(), "saved": saved, "namespace_removed": True,
        "not_verified": ["browser", "signature admission", "fully cold image pull", "arm64"]}
    (args.evidence_dir / ("kubernetes-business-" + evidence_key + ".json")).write_text(
        json.dumps(evidence, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"{cfg['DEPLOY_MODE']}: M7 {scenario} author/publish, real prepull, gVisor workspace, API files/save, pause/resume and recycle passed", flush=True)
