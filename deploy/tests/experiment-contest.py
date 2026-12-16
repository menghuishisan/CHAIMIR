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
RUNTIME_CODES = tuple(sorted(p.parent.name for p in (ROOT / "images/runtime").glob("*/manifest.yaml")))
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


def admitted_images(cfg, candidates=None):
    registry = cfg["IMAGE_REGISTRY"].rstrip("/") + "/"
    images = {}
    if candidates is None:
        candidates = json.loads(cfg["PLATFORM_IMAGE_ATTESTATIONS_JSON"])
    for proof in candidates:
        if not isinstance(proof, dict):
            raise ValueError("Invalid platform image proof")
        url = proof.get("image_url")
        repository, _, digest = url.partition("@") if isinstance(url, str) else ("", "", "")
        if (repository.startswith(registry) and repository != registry and re.fullmatch(r"sha256:[0-9a-f]{64}", digest)
                and digest == proof.get("digest") and proof.get("cosign_verified") is True
                and str(proof.get("trivy_status")).lower() == "passed"):
            images.setdefault(repository.removeprefix(registry), url)
    return images


def add_candidate_image_attestations(cfg, attestations_path, evidence_dir):
    candidates = json.loads(attestations_path.read_text(encoding="utf-8-sig"))
    if not isinstance(candidates, list) or not candidates:
        raise ValueError("Candidate image attestation file must contain a non-empty JSON array")
    images = admitted_images(cfg, candidates)
    if len(images) != len(candidates):
        raise ValueError("Candidate proofs must pass admission and identify distinct repositories")
    replaced = {url.partition("@")[0] for url in images.values()}
    current = [proof for proof in json.loads(cfg["PLATFORM_IMAGE_ATTESTATIONS_JSON"])
               if proof["image_url"].partition("@")[0] not in replaced]
    cfg["PLATFORM_IMAGE_ATTESTATIONS_JSON"] = json.dumps(current + candidates, separators=(",", ":"))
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


def ensure_runtime_selftest(cfg, http, sql, platform_token, args, runtime_code, image_url):
    request_timeout = int(cfg["HTTP_WRITE_TIMEOUT_SECONDS"])
    rows = sql("SELECT json_build_array(r.id::text,i.id::text,i.image_url,i.version,encode(r.execution_digest,'hex')) "
               "FROM runtime r JOIN runtime_image i ON i.runtime_id=r.id "
               f"WHERE r.code='{runtime_code}' AND i.status=1")
    selected = [row for row in map(json.loads, rows.splitlines()) if row[2] == image_url]
    require(len(selected) == 1, f"Expected one active {runtime_code} image matching the admitted digest")
    runtime_id, image_id, _, version, execution_digest = selected[0]
    endpoint = f"/api/v1/sandbox/runtimes/{runtime_id}/images/{image_id}/selftest"
    def completed(state):
        if not state:
            return None
        require(state["execution_digest"] == execution_digest, "M2 selftest execution contract changed")
        if platform_token is not None:
            require((state["runtime_id"], state["image_id"]) == (runtime_id, image_id),
                    "M2 selftest returned another runtime or image")
        # A retest retains the previous conclusion while the new attempt is running.
        result = state["detail"].get("result")
        return state if (state["selftest_status"], result) in ((2, "passed"), (3, "failed")) else None

    if platform_token is None:
        # School installations have no platform login. Only the background reconciler can run the check.
        def school_result():
            state = sql("SELECT json_build_object('selftest_status',v.selftest_status,'runtime_status',r.status,"
                        "'execution_digest',encode(v.execution_digest,'hex'),'detail',v.selftest_detail) "
                        "FROM runtime_verification v JOIN runtime_readiness r ON r.id=v.runtime_id "
                        f"AND r.execution_digest=encode(v.execution_digest,'hex') WHERE r.id={runtime_id} AND v.image_id={image_id}")
            return completed(json.loads(state)) if state else None
        current = wait_for(f"school catalog selftest for {runtime_code}", school_result, timeout=900)
        endpoint = None
    else:
        def read():
            return http("GET", endpoint, token=platform_token)

        current = read()
        final = completed(current)
        if current["detail"].get("result") != "running" and (not final or final["selftest_status"] != 2):
            try:
                current = http("POST", endpoint, token=platform_token, timeout=request_timeout)
            except RuntimeError:
                current = read()
                if current["detail"].get("result") not in ("running", "passed"):
                    raise
            final = completed(current)
        current = final or wait_for("M2 runtime selftest API", lambda: completed(read()), timeout=request_timeout)
    require(current["selftest_status"] == 2 and current["runtime_status"] == 1,
            f"M2 did not admit the pinned {runtime_code} image after its real Kubernetes selftest")
    (args.evidence_dir / (cfg["DEPLOY_MODE"] + "-m2-runtime-selftest-" + runtime_code + ".json")).write_text(
        json.dumps({"status": "PASS", "mode": cfg["DEPLOY_MODE"], "api": endpoint,
                    "runtime_id": runtime_id, "image_id": image_id,
                    "image_url": image_url, "image_version": version,
                    "execution_digest": current["execution_digest"],
                    "runtime_status": current["runtime_status"],
                    "selftest_status": current["selftest_status"],
                    "detail": {"result": current.get("detail", {}).get("result"),
                               "stage": current.get("detail", {}).get("stage")}},
                   ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"{cfg['DEPLOY_MODE']}: pinned {runtime_code} image passed the real M2 runtime selftest", flush=True)
    return version


def bootstrap_admin(cfg, http):
    school = cfg["DEPLOY_MODE"] == "school"
    password_key = "BOOTSTRAP_ADMIN_PASSWORD" if school else "BOOTSTRAP_PLATFORM_ADMIN_PASSWORD"
    path = "/api/v1/auth/login/phone" if school else "/api/v1/auth/login/platform"
    identity = ({"phone": cfg["BOOTSTRAP_ADMIN_PHONE"], "tenant_id": cfg["SCHOOL_TENANT_ID"]} if school
                else {"username": cfg["BOOTSTRAP_PLATFORM_ADMIN_USERNAME"]})
    login = http("POST", path, {**identity, "password": cfg[password_key]})
    if login.get("must_change_pwd"):
        changed_password = "Rotated!7" + secrets.token_hex(16)
        http("POST", "/api/v1/me/password", {
            "old_password": cfg[password_key], "new_password": changed_password,
        }, token=login["access_token"])
        login = http("POST", path, {**identity, "password": changed_password})
    return login["access_token"]


def onboard(cfg, http, platform_admin):
    password = cfg["BOOTSTRAP_ADMIN_PASSWORD"]
    admin = platform_admin or bootstrap_admin(cfg, http)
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
    return tokens[0], tokens[1], tokens[2], admin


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
    cfg["CONTEST_AUTO_ARCHIVE_POLL_INTERVAL_SECONDS"] = "2"
    if args.only_theory:
        cfg.update(CONTEST_SUBMIT_RATE_LIMIT_SECONDS="2", CONTEST_FAILED_COOLDOWN_SECONDS="5")
    else:
        images = admitted_images(cfg)
        cfg["CHAIMIR_EVM_DEPLOYER_MNEMONIC"] = disposable_runtime_mnemonic(docker, images["runtime/evm-foundry"])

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
        if args.only_theory:
            isolated = runpy.run_path(str(Path(__file__).with_name("notification-delivery.py")))
            backend_identity = isolated["isolated_kubeconfig"](tmp)
        else:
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

        platform_admin = bootstrap_admin(cfg, http) if mode == "saas" else None
        failures = []
        battle_session = None
        battle = None
        versions = {}
        if not args.only_theory:
            if args.only_runtime_selftest:
                codes = ([code for code in RUNTIME_CODES if "runtime/" + code in images]
                         if args.runtime_selftest_code == "all" else [args.runtime_selftest_code])
            else:
                codes = ["evm-foundry"] if args.only_battle else list(business["EXPERIMENT_RUNTIMES"].values())
            require(codes, "No admitted runtime found for selftest")
            for code in codes:
                try:
                    versions[code] = ensure_runtime_selftest(cfg, http, sql, platform_admin, args, code, images["runtime/" + code])
                except Exception as error:
                    failures.append(error)
                    print(f"{mode}: M2 {code} runtime selftest FAILED: {error}", flush=True)
        if args.only_runtime_selftest:
            if failures:
                raise ExceptionGroup(mode + " runtime selftest failed", failures)
            return
        teacher, student, opponent, school_admin = onboard(cfg, http, platform_admin)
        if not args.only_experiment:
            if args.only_theory or platform_admin is None:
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
                    play = rpc = None
                    if args.browser:
                        command, browser_env = isolated["browser_runner"](
                            args, clean, tmp, cfg, host_env, run, require, unused_port, wait_for, docker)

                        def play(contest_id, seq):
                            subprocess.run([*command, "theory", str(contest_id), str(seq)], env={
                                **browser_env, "THEORY_RETRY_SECONDS": cfg["JUDGE_SUBMIT_RATE_LIMIT_SECONDS"],
                            }, check=True, timeout=75)

                    elif args.only_theory:
                        def rpc(subject, payload):
                            return isolated["nats_request"](nats_port, cfg["NATS_TOKEN"], subject, payload)

                    result = contest["verify"](cfg, http, sql, require, wait_for, teacher, student, play, rpc, opponent if args.only_theory else None)
                    (args.evidence_dir / ("contest-theory-" + mode + ".json")).write_text(
                        json.dumps(result, ensure_ascii=False, indent=2), encoding="utf-8")
                except Exception as error:
                    failures.append(error)
                    print(f"{mode}: M8 theory FAILED: {error}", flush=True)
            if not args.only_theory:
                battle = runpy.run_path(str(Path(__file__).with_name("contest-battle.py")))
                try:
                    battle_session = battle["start"](cfg, http, download, sql, require, wait_for,
                                                       teacher, student, opponent, kubectl, args)
                except Exception as error:
                    failures.append(error)
                    print(f"{mode}: M8 battle FAILED: {error}", flush=True)
        if not (args.only_battle or args.only_theory):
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
                                    school_admin, opponent, kubectl, public_material, images, versions)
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
        parser.add_argument("--" + name, required=name == "server", type=lambda p: Path(p).resolve(strict=True))
    parser.add_argument("--browser", type=lambda p: Path(p).resolve(strict=True), help="Chrome executable for the theory contest")
    parser.add_argument("--frontend-image", help="local web image for the theory contest")
    parser.add_argument("--kube-context")
    parser.add_argument("--kind-cluster",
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
                        help="run native M8 theory contests without a Kubernetes cluster or runtime image")
    parser.add_argument("--only-experiment", action="store_true",
                        help="run the focused real M7 experiment flow")
    parser.add_argument("--only-runtime-selftest", action="store_true",
                        help="verify the pinned M2 runtime through the school reconciler or SaaS platform API")
    parser.add_argument("--runtime-selftest-code", choices=(*RUNTIME_CODES, "all"), default=None,
                        help="runtime tested by --only-runtime-selftest, or all admitted runtime images")
    parser.add_argument("--candidate-image-attestations", type=lambda p: Path(p).resolve(strict=True),
                        help="successful image-attestations-generate JSON for temporary candidate catalog seeding")
    parser.add_argument("--openssl", default=None,
                        help="OpenSSL executable used for the disposable PostgreSQL TLS certificate")
    args = parser.parse_args()
    if bool(args.browser) != bool(args.frontend_image) or (args.browser and not args.only_theory):
        parser.error("browser acceptance requires --only-theory, --browser and --frontend-image together")
    selected_modes = sum((args.only_battle, args.only_theory, args.only_experiment, args.only_runtime_selftest))
    if selected_modes > 1:
        parser.error("--only-battle, --only-theory, --only-experiment and --only-runtime-selftest are mutually exclusive")
    if not (args.only_battle or args.only_theory or args.only_runtime_selftest) and not (args.clamav_image or args.clamav_address):
        parser.error("full experiment and contest acceptance requires --clamav-image or --clamav-address")
    cluster_args = ("provisioner", "kubeconfig", "kube_context", "kind_cluster")
    if args.only_theory:
        if any(getattr(args, name) for name in cluster_args) or args.candidate_image_attestations:
            parser.error("--only-theory does not use cluster or image proof inputs")
    else:
        missing = ["--" + name.replace("_", "-") for name in cluster_args if not getattr(args, name)]
        if missing:
            parser.error("cluster acceptance requires " + ", ".join(missing))
    if args.only_battle:
        if args.deploy_mode not in (None, ["saas"]):
            parser.error("focused battle acceptance requires SaaS platform administration")
        args.deploy_mode = ["saas"]
    if args.runtime_selftest_code and not args.only_runtime_selftest:
        parser.error("--runtime-selftest-code requires --only-runtime-selftest")
    args.runtime_selftest_code = args.runtime_selftest_code or "evm-foundry"
    if args.openssl is None:
        args.openssl = shutil.which("openssl")
    if not args.openssl or not Path(args.openssl).is_file():
        raise SystemExit("找不到 OpenSSL；请通过 --openssl 指定本机可执行文件路径")
    args.openssl = str(Path(args.openssl).resolve())
    args.rustfs_bin = None
    args.evidence_dir.mkdir(parents=True, exist_ok=True)
    (args.evidence_dir / "binaries.json").write_text(json.dumps({
        name: {"path": str(getattr(args, name)), "sha256": hashlib.sha256(getattr(args, name).read_bytes()).hexdigest()}
        for name in ("migrate", "server", "provisioner") if getattr(args, name)}, indent=2), encoding="utf-8")
    cfg = dict(line.split("=", 1) for line in (ROOT / "deploy/config/chaimir.env").read_text(encoding="utf-8-sig").splitlines()
               if line.strip() and not line.startswith("#"))
    if args.candidate_image_attestations:
        add_candidate_image_attestations(cfg, args.candidate_image_attestations, args.evidence_dir)
    for key in ("OBJECT_STORAGE_ACCESS_KEY", "OBJECT_STORAGE_SECRET_KEY", "APP_HMAC_KEY"):
        cfg[key] = secrets.token_hex(16)
    for key in ("PG_PRIV_PASSWORD", "PG_PASSWORD"):
        cfg[key] = "Fixture!7" + secrets.token_hex(16)
    cfg.update(PG_HOST="127.0.0.1", PG_PRIV_USER="fixture", APP_ENV="test", SNOWFLAKE_NODE_ID="0", BOOTSTRAP_SCHOOL_TENANT_CODE="acceptance-chainlab",
               BOOTSTRAP_ADMIN_NAME="bootstrap", BOOTSTRAP_ADMIN_PHONE="13800000001",
               BOOTSTRAP_ADMIN_PASSWORD="Sq!7" + secrets.token_hex(16), BOOTSTRAP_PLATFORM_ADMIN_USERNAME="bootstrap",
               BOOTSTRAP_PLATFORM_ADMIN_PASSWORD="Sq!7" + secrets.token_hex(16),
               APP_ENCRYPTION_KEY=base64.b64encode(secrets.token_bytes(32)).decode())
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
        modes = args.deploy_mode or ("school", "saas")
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
