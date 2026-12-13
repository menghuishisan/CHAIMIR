"""Run first-use M7/M8 business acceptance with fresh storage and production Kubernetes identities."""

import argparse
import base64
import hashlib
import io
import json
import os
import re
import runpy
import secrets
import socket
import struct
import subprocess
import tarfile
import tempfile
import time
import shutil
from contextlib import ExitStack
from http.cookies import SimpleCookie
from http.client import HTTPException
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import ProxyHandler, Request, build_opener


ROOT = Path(__file__).resolve().parents[2]
RUNTIME_CODES = (
    "bitcoin", "cosmos", "edu-chain", "evm-besu", "evm-foundry", "evm-geth", "evm-hardhat", "evm-history",
    "fabric", "fisco-bcos", "move-aptos", "move-sui", "near", "op-geth", "solana", "substrate",
)
INFRA = runpy.run_path(str(Path(__file__).with_name("database-bootstrap.py")))
run, require, unused_port = (INFRA[name] for name in ("run", "require", "unused_port"))


def parse_clamav_address(value):
    parsed = urlsplit("//" + value)
    try:
        port = parsed.port
    except ValueError as error:
        raise argparse.ArgumentTypeError("ClamAV 地址必须是 host:port") from error
    if not parsed.hostname or port is None or parsed.username or parsed.password or parsed.path or parsed.query or parsed.fragment:
        raise argparse.ArgumentTypeError("ClamAV 地址必须是 host:port")
    host = f"[{parsed.hostname}]" if ":" in parsed.hostname else parsed.hostname
    return f"{host}:{port}"


def verify_clamav_endpoint(address):
    parsed = urlsplit("//" + address)
    target = (parsed.hostname, parsed.port)

    def exchange(command, content=None):
        with socket.create_connection(target, timeout=15) as connection:
            connection.settimeout(120)
            connection.sendall(command)
            if content is not None:
                connection.sendall(struct.pack("!I", len(content)))
                connection.sendall(content)
                connection.sendall(b"\0\0\0\0")
            response = bytearray()
            while b"\0" not in response:
                chunk = connection.recv(4096)
                if not chunk:
                    raise RuntimeError(f"ClamAV closed the connection before replying to {address}")
                response.extend(chunk)
                if len(response) > 4096:
                    raise RuntimeError("ClamAV response exceeded 4096 bytes")
            return bytes(response).split(b"\0", 1)[0]

    require(exchange(b"zPING\0") == b"PONG", "Real ClamAV endpoint did not answer native PING")
    eicar = b"X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*"
    clean = exchange(b"zINSTREAM\0", b"experiment-contest-clean-probe\n")
    infected = exchange(b"zINSTREAM\0", eicar)
    require(clean == b"stream: OK", "Real ClamAV endpoint rejected the clean INSTREAM sample")
    require(infected == b"stream: Eicar-Test-Signature FOUND", "Real ClamAV endpoint failed to detect EICAR")
    clean_archive = exchange(b"zINSTREAM\0", material_archive("clean.txt", b"clean archive probe"))
    infected_archive = exchange(b"zINSTREAM\0", material_archive("eicar.txt", eicar))
    require(clean_archive == b"stream: OK", "Real ClamAV endpoint rejected the clean TAR archive")
    require(infected_archive == b"stream: Eicar-Test-Signature FOUND", "Real ClamAV endpoint failed to detect EICAR inside TAR")
    return address


def material_archive(member_name, content):
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode="w") as archive:
        member = tarfile.TarInfo(member_name)
        member.size = len(content)
        member.mode = 0o644
        archive.addfile(member, io.BytesIO(content))
    return output.getvalue()


def wait_for(label, check, timeout=30):
    deadline = time.monotonic() + timeout
    interval = 0.25
    while time.monotonic() < deadline:
        value = check()
        if value:
            return value
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            break
        time.sleep(min(interval, remaining))
        interval = min(interval * 2, 2.0)
    raise RuntimeError("Business acceptance timed out: " + label)


def verify_local_runtime_attestation(cfg, proof_path, cosign_image, evidence_dir):
    proof_path = proof_path.resolve(strict=True)
    proof = json.loads(proof_path.read_text(encoding="utf-8-sig"))

    def evidence_file(name):
        require(isinstance(name, str) and Path(name).name == name,
                "Local runtime proof must reference files in its evidence directory")
        return (proof_path.parent / name).resolve(strict=True)

    payload_path = evidence_file(proof["payload"])
    signature_path = evidence_file(proof["signature"])
    public_key_path = evidence_file(proof["public_key"])
    report_path = evidence_file(proof["trivy_report"])
    payload = json.loads(payload_path.read_text(encoding="utf-8-sig"))
    report_bytes = report_path.read_bytes()
    report = json.loads(report_bytes.decode("utf-8-sig"))
    image_url = proof["image_url"]
    digest = proof["digest"]
    expected_prefix = cfg["IMAGE_REGISTRY"].rstrip("/") + "/runtime/evm-foundry@"
    require(image_url == expected_prefix + digest and re.fullmatch(r"sha256:[0-9a-f]{64}", digest),
            "Local runtime proof does not identify the exact configured evm-foundry image")
    require(payload.get("image_url") == image_url and payload.get("digest") == digest and
            payload.get("trivy_report_sha256") == "sha256:" + hashlib.sha256(report_bytes).hexdigest(),
            "Signed local runtime statement does not bind the image and current Trivy report")
    require(report.get("ArtifactName") == proof.get("build_tag") and
            (report.get("Metadata") or {}).get("ImageID") == digest,
            "Trivy report does not identify the exact locally built runtime digest")
    results = report.get("Results") or []
    high_critical = sum(1 for result in results for item in result.get("Vulnerabilities") or []
                        if str(item.get("Severity", "")).upper() in ("HIGH", "CRITICAL"))
    secrets_found = sum(len(result.get("Secrets") or []) for result in results)
    misconfigurations = sum(len(result.get("Misconfigurations") or []) for result in results)
    require(results and high_critical == 0 and secrets_found == 0 and misconfigurations == 0,
            "Local runtime Trivy evidence does not pass the required vulnerability, secret and configuration gates")

    docker = ("docker", "--host", "npipe:////./pipe/dockerDesktopLinuxEngine" if os.name == "nt"
              else "unix:///var/run/docker.sock")
    mount = "type=bind,source=" + proof_path.parent.resolve().as_posix() + ",target=/proof,readonly"
    verified = subprocess.run([
        *docker, "run", "--rm", "--network", "none", "--read-only", "--cap-drop=ALL",
        "--security-opt=no-new-privileges", "--tmpfs", "/tmp:rw,noexec,nosuid,size=16m",
        "--mount", mount, "--env", "HOME=/tmp", "--entrypoint", "cosign", cosign_image,
        "verify-blob", "--insecure-ignore-tlog", "--key", "/proof/" + public_key_path.name,
        "--signature", "/proof/" + signature_path.name, "/proof/" + payload_path.name,
    ], capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=120)
    require(verified.returncode == 0,
            "Local evm-foundry candidate signature verification failed: " + verified.stderr[-800:])

    attestations = json.loads(cfg["PLATFORM_IMAGE_ATTESTATIONS_JSON"])
    require(isinstance(attestations, list), "Platform image attestations must be a JSON array")
    repository = cfg["IMAGE_REGISTRY"].rstrip("/") + "/runtime/evm-foundry@"
    attestations = [item for item in attestations
                    if not str(item.get("image_url", "")).startswith(repository)]
    attestations.append({"image_url": image_url, "digest": digest,
                         "cosign_verified": True, "trivy_status": "passed"})
    cfg["PLATFORM_IMAGE_ATTESTATIONS_JSON"] = json.dumps(attestations, separators=(",", ":"))
    proof["verification"] = {"cosign": "passed", "transparency_log": "not_used_for_ephemeral_local_key",
                             "trivy": "passed",
                             "high_critical": high_critical, "secrets": secrets_found,
                             "misconfigurations": misconfigurations,
                             "trivy_version": (report.get("Trivy") or {}).get("Version")}
    (evidence_dir / "local-runtime-attestation-verification.json").write_text(
        json.dumps({key: proof[key] for key in ("image_url", "digest", "build_tag", "verification")},
                   ensure_ascii=False, indent=2), encoding="utf-8")
    return proof["build_tag"]


def add_candidate_image_attestations(cfg, attestations_path, evidence_dir):
    candidates = json.loads(attestations_path.read_text(encoding="utf-8-sig"))
    if not isinstance(candidates, list) or not candidates:
        raise ValueError("Candidate image attestation file must contain a non-empty JSON array")

    registry = cfg["IMAGE_REGISTRY"].rstrip("/")
    repositories = set()
    for proof in candidates:
        image_url = proof.get("image_url", "") if isinstance(proof, dict) else ""
        digest = proof.get("digest", "") if isinstance(proof, dict) else ""
        repository, separator, image_digest = image_url.partition("@")
        if (not separator or not repository.startswith(registry + "/") or
                not re.fullmatch(r"sha256:[0-9a-f]{64}", digest) or image_digest != digest or
                proof.get("cosign_verified") is not True or
                str(proof.get("trivy_status", "")).lower() != "passed"):
            raise ValueError("Candidate image attestation is incomplete or does not pass the image gate")
        repositories.add(repository + "@")
    if len(repositories) != len(candidates):
        raise ValueError("Candidate image attestations contain duplicate repositories")

    current = json.loads(cfg["PLATFORM_IMAGE_ATTESTATIONS_JSON"])
    current = [proof for proof in current
               if not any(str(proof.get("image_url", "")).startswith(prefix) for prefix in repositories)]
    cfg["PLATFORM_IMAGE_ATTESTATIONS_JSON"] = json.dumps(
        current + candidates, separators=(",", ":"))
    (evidence_dir / "candidate-platform-image-attestations.json").write_text(
        json.dumps(candidates, ensure_ascii=False, indent=2), encoding="utf-8")


def disposable_runtime_mnemonic(docker, image):
    generated = subprocess.run([
        *docker, "run", "--rm", "--network", "none", "--read-only", "--cap-drop=ALL",
        "--security-opt=no-new-privileges", "--tmpfs", "/tmp:rw,noexec,nosuid,size=16m",
        "--entrypoint", "cast", image, "wallet", "new-mnemonic", "--words", "12", "--accounts", "0",
    ], capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=60)
    require(generated.returncode == 0, "Could not generate a disposable local runtime test credential")
    lines = generated.stdout.splitlines()
    phrase_line = next((index for index, line in enumerate(lines) if line.strip().lower().startswith("phrase:")), None)
    require(phrase_line is not None, "Local runtime test credential generator returned no mnemonic")
    phrase = lines[phrase_line].split(":", 1)[1].strip()
    if not phrase and phrase_line + 1 < len(lines):
        phrase = lines[phrase_line + 1].strip()
    words = phrase.split()
    require(len(words) == 12 and all(re.fullmatch(r"[a-z]+", word) for word in words),
            "Local runtime test credential generator returned an invalid mnemonic")
    return " ".join(words)


def ensure_runtime_selftest(cfg, http, sql, require, wait_for, platform_token, args, runtime_code=None):
    runtime_code = runtime_code or args.runtime_selftest_code
    request_timeout = int(cfg["HTTP_WRITE_TIMEOUT_SECONDS"])
    digest = cfg["LOCAL_EVM_DIGEST"] if runtime_code == "evm-foundry" else next(
        (line.split()[1] for line in (ROOT / "images/image-digests.lock").read_text(encoding="utf-8").splitlines()
         if line.startswith("runtime/" + runtime_code + " ")), None)
    require(bool(digest), f"No locked digest exists for runtime {runtime_code}")
    pair = sql("SELECT r.id::text || ':' || i.id::text || '|' || i.image_url "
               "FROM runtime r JOIN runtime_image i ON i.runtime_id=r.id "
               f"WHERE r.code='{runtime_code}' AND i.image_url LIKE '%@{digest}' AND i.status=1")
    require(bool(pair and "|" in pair), f"Pinned {runtime_code} image was not seeded into M2 catalog")
    runtime_image, image_url = pair.split("|", 1)
    runtime_id, image_id = runtime_image.split(":", 1)
    endpoint = f"/api/v1/sandbox/runtimes/{runtime_id}/images/{image_id}/selftest"
    current = http("GET", endpoint, token=platform_token)
    if current["selftest_status"] != 2 and current.get("detail", {}).get("result") != "running":
        try:
            current = http("POST", endpoint, token=platform_token, timeout=request_timeout)
        except RuntimeError:
            current = http("GET", endpoint, token=platform_token)
            if current["selftest_status"] != 2 and current.get("detail", {}).get("result") != "running":
                raise
    if current["selftest_status"] != 2:
        current = wait_for("M2 runtime selftest API", lambda: (
            lambda state: state if state["selftest_status"] in (2, 3) else None
        )(http("GET", endpoint, token=platform_token)), timeout=request_timeout)
    require(current["selftest_status"] == 2 and current["runtime_status"] == 1,
            f"M2 API did not admit the pinned {runtime_code} image after its real Kubernetes selftest")
    (args.evidence_dir / (cfg["DEPLOY_MODE"] + "-m2-runtime-selftest-" + runtime_code + ".json")).write_text(
        json.dumps({"status": "PASS", "mode": cfg["DEPLOY_MODE"], "api": endpoint,
                    "runtime_id": runtime_id, "image_id": image_id,
                    "image_url": image_url,
                    "execution_digest": current["execution_digest"],
                    "runtime_status": current["runtime_status"],
                    "selftest_status": current["selftest_status"],
                    "detail": {"result": current.get("detail", {}).get("result"),
                               "stage": current.get("detail", {}).get("stage")}},
                   ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"{cfg['DEPLOY_MODE']}: pinned {runtime_code} image passed the real M2 runtime selftest API", flush=True)


def onboard(cfg, http):
    password = cfg["BOOTSTRAP_ADMIN_PASSWORD"]
    if cfg["DEPLOY_MODE"] == "school":
        login = http("POST", "/api/v1/auth/login/phone", {
            "phone": cfg["BOOTSTRAP_ADMIN_PHONE"], "password": password, "tenant_id": cfg["SCHOOL_TENANT_ID"],
        })
        platform_admin = None
    else:
        login = http("POST", "/api/v1/auth/login/platform", {
            "username": cfg["BOOTSTRAP_PLATFORM_ADMIN_USERNAME"],
            "password": cfg["BOOTSTRAP_PLATFORM_ADMIN_PASSWORD"],
        })
        platform_admin = login["access_token"]
    admin = login["access_token"]
    if login.get("must_change_pwd"):
        changed_password = "Rotated!7" + secrets.token_hex(16)
        http("POST", "/api/v1/me/password", {
            "old_password": password if cfg["DEPLOY_MODE"] == "school" else cfg["BOOTSTRAP_PLATFORM_ADMIN_PASSWORD"],
            "new_password": changed_password,
        }, token=admin)
        if cfg["DEPLOY_MODE"] == "saas":
            cfg["BOOTSTRAP_PLATFORM_ADMIN_PASSWORD"] = changed_password
            platform_admin = http("POST", "/api/v1/auth/login/platform", {
                "username": cfg["BOOTSTRAP_PLATFORM_ADMIN_USERNAME"],
                "password": changed_password,
            })["access_token"]
    if cfg["DEPLOY_MODE"] == "saas":
        application = http("POST", "/api/v1/platform/applications", {
            "school_name": "真实业务验收学校", "school_type": 1, "contact_name": "验收负责人",
            "contact_phone": "13800000001", "contact_email": "business@example.invalid",
        })
        approved = http("POST", f"/api/v1/platform/applications/{application['application_id']}/approve", {
            "tenant_code": cfg["BOOTSTRAP_SCHOOL_TENANT_CODE"], "admin_name": "学校管理员", "admin_phone": "13800000001",
        }, token=admin)
        http("POST", "/api/v1/auth/activate", {
            "activation_code": approved["activation_code"], "password": password,
        })
        admin = http("POST", "/api/v1/auth/login/phone", {
            "phone": "13800000001", "password": password, "tenant_id": approved["tenant"]["id"],
        })["access_token"]
    settings = http("GET", "/api/v1/tenant/config", token=admin)
    http("PATCH", "/api/v1/tenant/config", {
        "display_name": settings.get("display_name", ""), "enabled_modules": settings["enabled_modules"],
        "auth_mode": settings["auth_mode"], "enable_activation_code": True,
    }, token=admin)
    department = http("POST", "/api/v1/org/departments", {"name": "实验教学系", "code": "REAL-LAB"}, token=admin)["id"]
    major = http("POST", "/api/v1/org/majors", {"department_id": department, "name": "区块链工程"}, token=admin)["id"]
    classroom = http("POST", "/api/v1/org/classes", {
        "major_id": major, "name": "真实业务班", "enrollment_year": 2026, "status": 1,
    }, token=admin)["id"]
    tokens = []
    for number, phone, name, identity, org in (
        ("T20260002", "13800000002", "实验竞赛教师", 2, department),
        ("S20260001", "13800000003", "实验竞赛学生", 1, classroom),
        ("S20260002", "13800000004", "其他学生", 1, classroom),
    ):
        account = http("POST", "/api/v1/accounts", {
            "phone": phone, "name": name, "no": number, "base_identity": identity, "org_id": org,
            "use_activation": True,
        }, token=admin)
        http("POST", "/api/v1/auth/activate", {
            "activation_code": account["activation_code"], "password": password,
        })
        tokens.append(http("POST", "/api/v1/auth/login/no", {
            "tenant_code": cfg["BOOTSTRAP_SCHOOL_TENANT_CODE"], "no": number, "password": password,
        })["access_token"])
    print(f"{cfg['DEPLOY_MODE']}: first-use organization, teacher and students created and activated through real APIs", flush=True)
    return tokens[0], tokens[1], tokens[2], platform_admin, admin


def verify_mode(args, host_env, base_cfg, psql, mode, tmp):
    cfg = {**base_cfg, "DEPLOY_MODE": mode, "PG_DATABASE": "business_" + mode + "_" + secrets.token_hex(5),
           "SCHOOL_TENANT_ID": "910000000000000001" if mode == "school" else "",
           "REDIS_HOST": "127.0.0.1", "REDIS_PASSWORD": secrets.token_hex(24), "NATS_TOKEN": secrets.token_hex(24),
           "HTTP_ADDR": "127.0.0.1", "HTTP_PORT": str(unused_port()), "LOG_FORMAT": "json", "GIN_MODE": "release",
           "JWT_SIGNING_KEY": secrets.token_hex(32), "GRADE_TRANSCRIPT_SIGNING_KEY": secrets.token_hex(32),
           "SMS_HTTP_ENDPOINT": "https://sms.example.invalid/send", "SMS_HTTP_TOKEN": secrets.token_hex(24),
           "SMS_TEMPLATE_LOGIN": "fixture-login", "SMS_TEMPLATE_RESET": "fixture-reset", "SMS_TEMPLATE_CHANGE_PHONE": "fixture-phone",
           "SANDBOX_NODE_SELECTOR": "chaimir.io/runtime-gvisor=true", "SANDBOX_READY_TIMEOUT_SECONDS": "300",
           "SANDBOX_PREPULL_TIMEOUT_SECONDS": "900", "SANDBOX_RECYCLE_POLL_INTERVAL_SECONDS": "2"}
    for key in ("CODE", "ATTACHMENT", "REPORT", "BACKUP"):
        cfg[f"OBJECT_STORAGE_BUCKET_{key}"] += "-" + mode + "-" + secrets.token_hex(4)
    docker = ("docker", "--host", "npipe:////./pipe/dockerDesktopLinuxEngine" if os.name == "nt"
              else "unix:///var/run/docker.sock")
    require(args.local_runtime_build_tag is not None,
            "M2/M3/M8 acceptance requires the verified local evm-foundry image")
    cfg["LOCAL_EVM_IMAGE_URL"] = base_cfg["LOCAL_EVM_IMAGE_URL"]
    cfg["LOCAL_EVM_DIGEST"] = base_cfg["LOCAL_EVM_DIGEST"]
    cfg["CHAIMIR_EVM_DEPLOYER_MNEMONIC"] = disposable_runtime_mnemonic(
        docker, args.local_runtime_build_tag)

    def sql(query, *, database=None):
        return run(*psql, "-XqAtw", "-h", "127.0.0.1", "-p", "5432", "-U", cfg["PG_PRIV_USER"],
                   "-d", database or cfg["PG_DATABASE"], "-v", "ON_ERROR_STOP=1", "-c", query,
                   env={**host_env, "PGPASSWORD": cfg["PG_PRIV_PASSWORD"], "PGSSLMODE": cfg["PG_SSLMODE"], "PGCLIENTENCODING": "UTF8"})

    sql("CREATE DATABASE " + cfg["PG_DATABASE"], database="postgres")
    migration = run(args.migrate, "migrate-and-seed", env={**host_env, **cfg}, timeout=180)
    (args.evidence_dir / (mode + "-initialization.log")).write_text(migration, encoding="utf-8")
    require(sql("SELECT count(*) FROM course") == "0", "Fresh business storage unexpectedly contains courses")

    def kubectl(*command, check=True, data=None, identity=None):
        context = ["--context", args.kube_context] if identity is None else []
        result = subprocess.run(["kubectl", "--kubeconfig", str(identity or args.kubeconfig), *context, *command],
                                input=data, capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=90)
        if check and result.returncode:
            raise RuntimeError(f"Kubernetes acceptance failed: {command[:2]}: {result.stderr[-1200:]}")
        return result

    with ExitStack() as clean:
        business = runpy.run_path(str(Path(__file__).with_name("kubernetes-business.py")))
        backend_identity = business["prepare"](args, clean, tmp, host_env, kubectl, require,
                                                mode, cfg["CHAIMIR_EVM_DEPLOYER_MNEMONIC"])
        cfg["KUBECONFIG_PATH"] = str(backend_identity)

        def dependency(name, image, port, credential):
            binding = unused_port()
            container_name = f"chaimir-{mode}-{name}-{secrets.token_hex(8)}"

            def remove():
                try:
                    result = subprocess.run([*docker, "rm", "--force", "--volumes", container_name],
                                            env=host_env, capture_output=True, text=True, encoding="utf-8",
                                            errors="replace", timeout=300)
                    if result.returncode != 0 and "No such container:" not in result.stdout + result.stderr:
                        raise RuntimeError(result.stderr.strip() or result.stdout.strip())
                except (OSError, subprocess.SubprocessError, RuntimeError) as error:
                    (args.evidence_dir / (mode + "-" + name + "-cleanup.txt")).write_text(
                        f"Docker removal failed for container {container_name}: {error}\n", encoding="utf-8")
                    print(f"{mode}: cleanup pending for {name} container {container_name}: {error}", flush=True)

            clean.callback(remove)
            created = run(*docker, "create", "--pull=never", "--read-only", "--cap-drop=ALL",
                          "--security-opt=no-new-privileges", "--memory=192m", "--cpus=1",
                          "--name", container_name,
                          "--label=chaimir.io/purpose=experiment-contest", "--tmpfs", "/tmp:rw,noexec,nosuid,size=16m",
                          "--volume", "/data", "--env", credential, "-p", f"127.0.0.1:{binding}:{port}", image,
                          env={**host_env, **cfg}, timeout=300)

            def evidence():
                try:
                    result = subprocess.run([*docker, "logs", created], env=host_env, stdout=subprocess.PIPE,
                                            stderr=subprocess.STDOUT, timeout=60)
                    (args.evidence_dir / (mode + "-" + name + ".log")).write_bytes(result.stdout)
                    log_status = f"exit={result.returncode}"
                except (OSError, subprocess.SubprocessError) as error:
                    log_status = f"unavailable: {error}"
                try:
                    state = run(*docker, "inspect", "--format", "{{json .State}}", created, env=host_env, timeout=60)
                except (OSError, subprocess.SubprocessError, RuntimeError) as error:
                    state = json.dumps({"inspect_error": str(error)})
                (args.evidence_dir / (mode + "-" + name + "-state.json")).write_text(
                    json.dumps({"image": image, "container": created, "logs": log_status, "state": state}, indent=2),
                    encoding="utf-8")

            clean.callback(evidence)
            run(*docker, "start", created, env=host_env, timeout=300)
            print(f"{mode}: real {name} dependency {image}, container {created}", flush=True)
            return created, binding

        broker, nats_port = dependency("nats", args.nats_image, 4222, "NATS_TOKEN")
        cache, redis_port = dependency("redis", args.redis_image, 6379, "REDIS_PASSWORD")
        cfg.update(NATS_URL=f"nats://127.0.0.1:{nats_port}", REDIS_PORT=str(redis_port))
        require(run(*docker, "exec", "--env", "REDISCLI_AUTH", cache, "redis-cli", "--raw", "PING",
                    env={**host_env, "REDISCLI_AUTH": cfg["REDIS_PASSWORD"]}) == "PONG", "Real Redis authentication failed")
        log = clean.enter_context((args.evidence_dir / (mode + "-server.log")).open("wb", buffering=0))
        server = subprocess.Popen([args.server], env={**host_env, **cfg}, cwd=tmp, stdout=log, stderr=log)

        def stop():
            if server.poll() is None:
                server.terminate()
            server.wait(timeout=15)

        clean.callback(stop)
        opener = build_opener(ProxyHandler({}))
        base = f"http://127.0.0.1:{cfg['HTTP_PORT']}"
        refresh_sessions = {}

        def listening():
            require(server.poll() is None, "Native backend exited: see " + mode + "-server.log")
            try:
                with opener.open(base + "/-/healthz", timeout=1) as response:
                    return response.status == 200
            except (URLError, TimeoutError, ConnectionError, HTTPException, OSError):
                return False

        wait_for("native backend HTTP readiness", listening, timeout=60)

        def refresh_cookie(response_headers):
            for raw_cookie in response_headers.get_all("Set-Cookie", []):
                parsed = SimpleCookie()
                parsed.load(raw_cookie)
                if "chaimir_refresh" in parsed:
                    return parsed["chaimir_refresh"].value
            return ""

        def send(method, path, data, headers, *, session=None, token=None, timeout=30):
            trace_id = secrets.token_hex(16)
            started = time.monotonic()
            request_headers = {**headers, "X-Trace-Id": trace_id}
            access_token = session["access_token"] if session else token
            if access_token:
                request_headers["Authorization"] = "Bearer " + access_token
            request = Request(base + path, data=data, headers=request_headers, method=method)
            try:
                response = opener.open(request, timeout=timeout)
            except HTTPError as error:
                response = error
            except (HTTPException, OSError) as error:
                backend_exit = server.poll()
                healthz = False
                if backend_exit is None:
                    try:
                        with opener.open(base + "/-/healthz", timeout=1) as health:
                            healthz = health.status == 200
                    except (HTTPException, OSError, URLError, TimeoutError):
                        pass
                with (args.evidence_dir / (mode + "-http.jsonl")).open("a", encoding="utf-8") as trace:
                    trace.write(json.dumps({"method": method, "path": path, "code": "transport-error",
                        "trace_id": trace_id, "seconds": round(time.monotonic() - started, 3),
                        "backend_exit": backend_exit, "healthz": healthz,
                        "error": f"{type(error).__name__}: {error}"}) + "\n")
                raise RuntimeError(
                    f"Business acceptance transport failed {method} {path}; trace={trace_id}; "
                    f"backend_exit={backend_exit}; healthz={healthz}; error={type(error).__name__}: {error}"
                ) from error
            with response:
                return response.read(), response.headers, trace_id

        def write_trace(method, path, code, trace_id, started, refreshed=False):
            with (args.evidence_dir / (mode + "-http.jsonl")).open("a", encoding="utf-8") as trace:
                trace.write(json.dumps({"method": method, "path": path, "code": code, "trace_id": trace_id,
                    "refreshed": refreshed, "seconds": round(time.monotonic() - started, 3)}) + "\n")

        def refresh(session):
            started = time.monotonic()
            path = "/api/v1/auth/refresh"
            headers = {"Content-Type": "application/json", "X-Chaimir-Refresh": "1",
                       "Cookie": "chaimir_refresh=" + session["refresh_cookie"]}
            content, response_headers, _ = send("POST", path, b"{}", headers)
            envelope = json.loads(content)
            cookie = refresh_cookie(response_headers)
            access_token = (envelope.get("data") or {}).get("access_token")
            write_trace("POST", path, envelope.get("code"), envelope.get("trace_id"), started)
            require(envelope.get("code") == "0" and access_token and cookie and cookie != session["refresh_cookie"],
                    "Business acceptance session refresh failed; trace=" + str(envelope.get("trace_id")))
            session.update(access_token=access_token, refresh_cookie=cookie)
            refresh_sessions[access_token] = session

        def exchange(method, path, data, headers, *, token=None, timeout=30, attachment=False):
            started = time.monotonic()
            session = refresh_sessions.get(token)
            trace_path = path.split("?", 1)[0] if attachment else path
            for attempt in range(2):
                content, response_headers, trace_id = send(
                    method, path, data, headers, session=session, token=token, timeout=timeout)
                if attachment and response_headers.get("Content-Disposition", "").startswith("attachment;"):
                    write_trace(method, trace_path, "downloaded", trace_id, started, bool(attempt))
                    return content
                envelope = json.loads(content)
                if attempt == 0 and envelope.get("code") == "11001" and session:
                    refresh(session)
                    continue
                write_trace(method, trace_path, envelope.get("code"), envelope.get("trace_id"), started, bool(attempt))
                require(not attachment, f"Business acceptance file download failed: code={envelope.get('code')}; "
                                        f"trace={envelope.get('trace_id')}")
                data_obj = envelope.get("data")
                cookie = refresh_cookie(response_headers)
                if cookie and isinstance(data_obj, dict) and data_obj.get("access_token"):
                    access_token = data_obj["access_token"]
                    if session:
                        session.update(access_token=access_token, refresh_cookie=cookie)
                        login_session = session
                    else:
                        login_session = {"access_token": access_token, "refresh_cookie": cookie}
                    refresh_sessions[access_token] = login_session
                return envelope

        def http(method, path, body=None, *, token=None, expected="0", timeout=30):
            headers = {"Content-Type": "application/json"}
            data = None if body is None else json.dumps(body).encode()
            envelope = exchange(method, path, data, headers, token=token, timeout=timeout)
            require(envelope.get("code") == expected,
                    f"Business acceptance {method} {path}: expected {expected}, got {envelope.get('code')}; trace={envelope.get('trace_id')}")
            return envelope.get("data")

        def download(path, token):
            return exchange("GET", path, None, {}, token=token, timeout=60, attachment=True)

        def upload_public_material(filename, data, token):
            boundary = "----ChaimirAcceptance" + secrets.token_hex(16)
            body = (f"--{boundary}\r\nContent-Disposition: form-data; name=\"file\"; filename=\"{filename}\"\r\n"
                    "Content-Type: application/x-tar\r\n\r\n").encode() + data + f"\r\n--{boundary}--\r\n".encode()
            headers = {"Content-Type": "multipart/form-data; boundary=" + boundary}
            return exchange("POST", "/api/v1/sandbox/public-materials", body, headers, token=token, timeout=60)

        teacher, student, opponent, platform_admin, school_admin = onboard(cfg, http)
        failures = []
        battle_session = None
        battle = None
        if not args.only_experiment:
            if platform_admin is not None and not args.only_theory:
                runtime_codes = RUNTIME_CODES if args.runtime_selftest_code == "all" else (args.runtime_selftest_code,)
                for runtime_code in runtime_codes:
                    try:
                        ensure_runtime_selftest(cfg, http, sql, require, wait_for, platform_admin, args, runtime_code)
                    except Exception as error:
                        failures.append(error)
                        print(f"{mode}: M2 {runtime_code} runtime selftest API FAILED: {error}", flush=True)
            else:
                if args.only_theory:
                    require(platform_admin is None, "Focused theory acceptance requires school mode")
                wait_for("native theory judger completed its real platform selftest", lambda: sql(
                    "SELECT status=1 AND selftest_status=2 FROM judger WHERE code='theory-question'") == "t", timeout=60)
                item = http("POST", "/api/v1/content/items", {
                    "code": "quiz-bft-safety-liveness", "version": "1.0.0", "type": 3, "title": "BFT 安全性",
                    "difficulty": 1, "visibility": 1, "tags": [], "knowledge_points": [], "sensitive_fields": ["answer", "explanation"],
                    "body": {"statement": "部分节点作恶时，共识需要保证哪项性质？", "q_type": "single_choice", "max_score": 100,
                             "options": ["只提高速度", "诚实节点保持一致", "取消签名", "跳过传播"], "answer": "诚实节点保持一致",
                             "explanation": "安全性要求诚实节点对同一高度保持一致状态。"},
                }, token=teacher)
                http("POST", f"/api/v1/content/items/{item['id']}/publish", token=teacher)
                contest = runpy.run_path(str(Path(__file__).with_name("contest-theory.py")))
                try:
                    result = contest["verify"](cfg, http, sql, require, wait_for, teacher, student)
                    (args.evidence_dir / ("contest-theory-" + mode + ".json")).write_text(
                        json.dumps(result, ensure_ascii=False, indent=2), encoding="utf-8")
                except Exception as error:
                    failures.append(error)
                    print(f"{mode}: M8 theory FAILED: {error}", flush=True)
            if not (args.only_theory or args.only_runtime_selftest):
                battle = runpy.run_path(str(Path(__file__).with_name("contest-battle.py")))
                try:
                    battle_session = battle["start"](cfg, http, download, sql, require, wait_for,
                                                       teacher, student, opponent, kubectl, args)
                except Exception as error:
                    failures.append(error)
                    print(f"{mode}: M8 battle FAILED: {error}", flush=True)
        if not (args.only_battle or args.only_theory or args.only_runtime_selftest):
            public_material = None
            try:
                eicar = b"X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*"
                rejected = upload_public_material("experiment-contest-eicar.tar",
                                                  material_archive("eicar.txt", eicar), teacher)
                require(rejected.get("code") == "22038",
                        f"Experiment material upload did not reject EICAR with 22038: {rejected.get('code')}")
                material_content = ("M7 public material " + secrets.token_hex(16)).encode()
                accepted = upload_public_material("experiment-contest-clean.tar",
                                                  material_archive("clamav-proof.txt", material_content), teacher)
                require(accepted.get("code") == "0" and isinstance(accepted.get("data"), dict),
                        f"Experiment material upload rejected its clean TAR: {accepted.get('code')}")
                asset = accepted["data"]
                require(asset.get("target_domain") == "public-assets" and asset.get("expected_sha256"),
                        "Clean experiment material did not return its verified public-assets contract")
                public_material = {"asset": asset, "member": "clamav-proof.txt", "content": material_content.decode()}
                (args.evidence_dir / ("clamav-material-" + mode + ".json")).write_text(json.dumps({
                    "eicar_archive_code": rejected["code"], "clean_archive_code": accepted["code"],
                    "asset_name": asset.get("name"), "target_domain": asset.get("target_domain"),
                    "expected_sha256": asset.get("expected_sha256"),
                }, ensure_ascii=False, indent=2), encoding="utf-8")
                print(f"{mode}: real M7 upload rejected EICAR archive and accepted clean initialization material", flush=True)
            except Exception as error:
                failures.append(error)
                print(f"{mode}: M7 ClamAV material acceptance FAILED: {error}", flush=True)
            try:
                if public_material is None:
                    raise RuntimeError("M7 runtime material verification requires successful ClamAV archive scans")
                business["verify"](args, cfg, http, sql, require, wait_for, teacher, student,
                                    school_admin, kubectl, clean, backend_identity, public_material)
            except Exception as error:
                failures.append(error)
                print(f"{mode}: M7 FAILED: {error}", flush=True)
        if battle_session is not None and battle is not None:
            try:
                battle["finish"](battle_session, http, sql, require, wait_for, kubectl, args)
            except Exception as error:
                failures.append(error)
                print(f"{mode}: M8 battle archive/recycle FAILED: {error}", flush=True)
        if failures:
            raise ExceptionGroup(mode + " business acceptance failed", failures)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("migrate", type=lambda p: Path(p).resolve(strict=True))
    for name in ("server", "provisioner", "kubeconfig"):
        parser.add_argument("--" + name, required=True, type=lambda p: Path(p).resolve(strict=True))
    parser.add_argument("--kube-context", required=True)
    parser.add_argument("--kind-cluster", required=True,
                        help="Require the selected Kubernetes context to match this local Kind cluster")
    parser.add_argument("--evidence-dir", required=True, type=lambda p: Path(p).resolve())
    for name in ("nats-image", "redis-image"):
        parser.add_argument("--" + name, required=True)
    clamav = parser.add_mutually_exclusive_group(required=False)
    clamav.add_argument("--clamav-image", help="local ClamAV image; starts a new scanner through Docker")
    clamav.add_argument("--clamav-address", type=parse_clamav_address,
                        help="real clamd TCP endpoint; verifies PING and clean/EICAR raw and TAR INSTREAM")
    parser.add_argument("--deploy-mode", choices=("school", "saas"), action="append")
    parser.add_argument("--only-battle", action="store_true",
                        help="run the focused real M2 selftest and M8 battle flow")
    parser.add_argument("--only-theory", action="store_true",
                        help="run the focused school-mode M8 theory contest flow")
    parser.add_argument("--only-experiment", action="store_true",
                        help="run the focused real M7 experiment flow")
    parser.add_argument("--only-runtime-selftest", action="store_true",
                        help="run one pinned M2 runtime selftest through the platform API")
    parser.add_argument("--runtime-selftest-code", choices=(*RUNTIME_CODES, "all"), default="evm-foundry",
                        help="runtime tested by --only-runtime-selftest, or all locked runtime images")
    parser.add_argument("--local-runtime-proof", type=lambda p: Path(p).resolve(strict=True),
                        help="test-only signed proof for the locally built evm-foundry candidate")
    parser.add_argument("--candidate-image-attestations", type=lambda p: Path(p).resolve(strict=True),
                        help="successful image-attestations-generate JSON for temporary candidate catalog seeding")
    parser.add_argument("--local-runtime-cosign-image",
                        default="sha256:c77247c92f4dfea851c70555738226498393e34e2f9ca83cb959e51c230e4ad7",
                        help="local cosign image used only to verify the supplied proof")
    parser.add_argument("--openssl", default=None,
                        help="OpenSSL executable used for the disposable PostgreSQL TLS certificate")
    args = parser.parse_args()
    selected_modes = sum((args.only_battle, args.only_theory, args.only_experiment, args.only_runtime_selftest))
    if selected_modes > 1:
        parser.error("--only-battle, --only-theory, --only-experiment and --only-runtime-selftest are mutually exclusive")
    if not (args.only_battle or args.only_theory or args.only_runtime_selftest) and not (args.clamav_image or args.clamav_address):
        parser.error("full experiment and contest acceptance requires --clamav-image or --clamav-address")
    if args.openssl is None:
        args.openssl = shutil.which("openssl")
    if not args.openssl or not Path(args.openssl).is_file():
        raise SystemExit("找不到 OpenSSL；请通过 --openssl 指定本机可执行文件路径")
    args.openssl = str(Path(args.openssl).resolve())
    args.rustfs_bin = None
    args.evidence_dir.mkdir(parents=True, exist_ok=True)
    (args.evidence_dir / "binaries.json").write_text(json.dumps({
        name: {"path": str(getattr(args, name)), "sha256": hashlib.sha256(getattr(args, name).read_bytes()).hexdigest()}
        for name in ("migrate", "server", "provisioner")}, indent=2), encoding="utf-8")
    cfg = dict(line.split("=", 1) for line in (ROOT / "deploy/config/chaimir.env").read_text(encoding="utf-8-sig").splitlines()
               if line.strip() and not line.startswith("#"))
    if args.candidate_image_attestations:
        add_candidate_image_attestations(cfg, args.candidate_image_attestations, args.evidence_dir)
    for key in ("OBJECT_STORAGE_ACCESS_KEY", "OBJECT_STORAGE_SECRET_KEY", "APP_HMAC_KEY"):
        cfg[key] = secrets.token_hex(16)
    for key in ("PG_PRIV_PASSWORD", "PG_PASSWORD"):
        cfg[key] = "Fixture!7" + secrets.token_hex(16)
    cfg.update(PG_HOST="127.0.0.1", PG_PRIV_USER="fixture", APP_ENV="test", BOOTSTRAP_SCHOOL_TENANT_CODE="acceptance-chainlab",
               BOOTSTRAP_ADMIN_NAME="bootstrap", BOOTSTRAP_ADMIN_PHONE="13800000001",
               BOOTSTRAP_ADMIN_PASSWORD="Sq!7" + secrets.token_hex(16), BOOTSTRAP_PLATFORM_ADMIN_USERNAME="bootstrap",
               BOOTSTRAP_PLATFORM_ADMIN_PASSWORD="Sq!7" + secrets.token_hex(16),
               APP_ENCRYPTION_KEY=base64.b64encode(secrets.token_bytes(32)).decode())
    if args.local_runtime_proof is None:
        parser.error("M2/M3/M8 acceptance requires --local-runtime-proof")
    if args.only_battle:
        if args.deploy_mode not in (None, ["saas"]):
            raise SystemExit("--only-battle uses SaaS mode because runtime selftest is a platform-admin API")
    if args.only_runtime_selftest and args.deploy_mode not in (None, ["saas"]):
        raise SystemExit("--only-runtime-selftest uses SaaS mode because runtime selftest is a platform-admin API")
    if args.runtime_selftest_code == "all" and not args.only_runtime_selftest:
        parser.error("--runtime-selftest-code all requires --only-runtime-selftest")
    if args.only_theory and args.deploy_mode not in (None, ["school"]):
        raise SystemExit("--only-theory uses school mode because its native theory selftest is school-owned")
    if args.local_runtime_proof is not None:
        local_proof = json.loads(args.local_runtime_proof.read_text(encoding="utf-8-sig"))
        cfg["LOCAL_EVM_IMAGE_URL"] = local_proof["image_url"]
        cfg["LOCAL_EVM_DIGEST"] = local_proof["digest"]
        args.local_runtime_build_tag = verify_local_runtime_attestation(
            cfg, args.local_runtime_proof, args.local_runtime_cosign_image, args.evidence_dir)
    with tempfile.TemporaryDirectory(prefix="working-", dir=args.evidence_dir) as temporary, ExitStack() as clean:
        tmp = Path(temporary)
        host_env = {key: value for key, value in os.environ.items() if key.upper() in
                    {"PATH", "PATHEXT", "SYSTEMROOT", "WINDIR", "SYSTEMDRIVE", "TEMP", "TMP"}}
        host_env.update(HOME=temporary, USERPROFILE=temporary)
        if args.only_battle or args.only_theory or args.only_runtime_selftest:
            cfg.update(UPLOAD_VIRUS_SCAN_REQUIRED="false", UPLOAD_VIRUS_SCAN_NETWORK="",
                       UPLOAD_VIRUS_SCAN_ADDRESS="")
        else:
            clamav_address = (verify_clamav_endpoint(args.clamav_address) if args.clamav_address else
                              INFRA["start_clamav"](args, clean, host_env))
            clamav_status = f"{clamav_address}: PING=PONG, clean=OK, EICAR=FOUND, clean-TAR=OK, EICAR-TAR=FOUND"
            cfg.update(UPLOAD_VIRUS_SCAN_REQUIRED="true", UPLOAD_VIRUS_SCAN_NETWORK="tcp",
                       UPLOAD_VIRUS_SCAN_ADDRESS=clamav_address)
            (args.evidence_dir / "clamav-endpoint.txt").write_text(
                f"address={clamav_address}\n{clamav_status}\n", encoding="utf-8")
            print(f"ClamAV business endpoint verified: {clamav_status}", flush=True)
        psql, cfg["PG_PORT"], _ = INFRA["start_postgres"](args, clean, tmp, host_env, cfg["PG_PRIV_PASSWORD"])
        cfg["OBJECT_STORAGE_ENDPOINT"] = INFRA["start_rustfs"](args, clean, tmp, host_env, cfg)
        failures = []
        modes = args.deploy_mode or (("school",) if args.only_theory else ("school", "saas"))
        for mode in modes:
            directory = tmp / mode
            directory.mkdir()
            try:
                verify_mode(args, host_env, cfg, psql, mode, directory)
            except Exception as error:
                failures.append(error)
        if failures:
            raise ExceptionGroup("Business acceptance failed", failures)


if __name__ == "__main__":
    main()
