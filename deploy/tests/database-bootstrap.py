"""Exercise the real migrate command against disposable PostgreSQL and S3."""

import argparse
import base64
import json
import os
import re
import runpy
import secrets
import select
import shutil
import socket
import ssl
import struct
import subprocess
import tempfile
import time
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from pathlib import Path
from urllib.parse import quote, urlsplit


ROOT = Path(__file__).resolve().parents[2]
SCHOOL_ID = "910000000000000001"  # The school deployment must target the acceptance tenant.
SCHOOL_CODE = "acceptance-chainlab"
ISOLATION_CODE = "acceptance-isolation"


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def verify_maintenance_rights(sql, role, mode, module, tables):
    for table, operations in tables:
        rights = sql(role + f"SELECT has_any_column_privilege('{table}', 'SELECT'), "
                     f"has_any_column_privilege('{table}', 'INSERT'), "
                     f"has_any_column_privilege('{table}', 'UPDATE'), "
                     f"has_table_privilege('{table}', 'DELETE'), "
                     f"has_table_privilege('{table}', 'TRUNCATE,TRIGGER')")
        require(rights.splitlines()[-1] == operations + "|f",
                f"{mode}: unexpected {module} maintenance access to {table}")


def run(*command, env, error=None, timeout=90, input_text=None):
    result = subprocess.run(command, env=env, capture_output=True, timeout=timeout, input=input_text,
                            encoding="utf-8", errors="replace")
    output = result.stdout.strip()
    if error is None and result.returncode == 0:
        return output
    if error is not None and result.returncode != 0 and error in output + result.stderr:
        return output
    expected = "expected success" if error is None else f"expected failure containing {error!r}"
    raise RuntimeError(f"{command[0]}: {expected}, got exit {result.returncode}\n{output}\n{result.stderr}")


def listen():
    listener = socket.socket()
    listener.bind(("127.0.0.1", 0))
    listener.listen()
    return listener


def unused_port():
    with listen() as listener:
        return listener.getsockname()[1]


def stalled_migration_lock(postgres, tls):
    """Serve readiness and metadata only; the version-table lock never completes."""
    def packet(kind, data=b""):
        return kind + struct.pack("!I", len(data) + 4) + data

    ready = packet(b"Z", b"I")
    row = packet(b"T", b"\0\1value\0" + struct.pack("!IhIhih", 0, 0, 25, -1, -1, 0))
    postgres.settimeout(5)
    for readiness in (True, False):
        with ExitStack() as stack:
            peer = stack.enter_context(postgres.accept()[0])
            peer.settimeout(5)
            with peer.makefile("rb") as startup:
                require(startup.read(8) == struct.pack("!II", 8, 80877103), "expected PG SSLRequest")
            peer.sendall(b"S")
            conn = stack.enter_context(tls.wrap_socket(peer, server_side=True))
            wire = stack.enter_context(conn.makefile("rb"))
            wire.read(struct.unpack("!I", wire.read(4))[0] - 4)
            conn.sendall(packet(b"R", b"\0" * 4) + packet(b"K", struct.pack("!II", 123, 456)) + ready)
            lock_budget = None
            sql = b""
            while kind := wire.read(1):
                body = wire.read(struct.unpack("!I", wire.read(4))[0] - 4)
                if kind == b"Q":
                    sql = body.rstrip(b"\0")
                    if sql == b"-- ping":
                        conn.sendall(packet(b"I") + ready)
                    elif sql.startswith(b"SET lock_timeout = "):
                        lock_budget = sql
                        conn.sendall(packet(b"C", b"SET\0") + ready)
                    else:
                        raise RuntimeError(f"unexpected simple query: {sql!r}")
                elif kind == b"P":
                    sql = body.split(b"\0", 2)[1]
                    conn.sendall(packet(b"1"))
                elif kind == b"D":
                    parameters = b"\0\1" + struct.pack("!I", 25) if b"pg_advisory_lock" in sql else b"\0\0"
                    conn.sendall(packet(b"t", parameters) + row)
                elif kind == b"B":
                    conn.sendall(packet(b"2"))
                elif kind == b"E":
                    if b"pg_advisory_lock" in sql:
                        # Drain Sync and wait for the peer to disconnect without a response.
                        try:
                            wire.read()
                        except ConnectionResetError:
                            pass
                        return lock_budget
                    values = {b"SELECT CURRENT_DATABASE()": b"fixture", b"SELECT CURRENT_SCHEMA()": b"public"}
                    value = values[sql]
                    conn.sendall(packet(b"D", b"\0\1" + struct.pack("!I", len(value)) + value)
                                 + packet(b"C", b"SELECT 1\0"))
                elif kind == b"S":
                    conn.sendall(ready)
                elif kind == b"X":
                    break
                else:
                    raise RuntimeError(f"unexpected PostgreSQL frame: {kind!r}")
            require(readiness, "migration disconnected before attempting the version-table lock")
    raise RuntimeError("migration did not attempt the version-table lock")


def verify_migration_deadline(migrate, env, tls):
    def observe_cancellation(postgres):
        budget = stalled_migration_lock(postgres, tls)
        with postgres.accept()[0] as peer:
            peer.settimeout(5)
            with peer.makefile("rb") as startup:
                require(startup.read(8) == struct.pack("!II", 8, 80877103),
                        "cancellation must negotiate TLS just like the migration session")
            peer.sendall(b"S")
            with tls.wrap_socket(peer, server_side=True) as secured, secured.makefile("rb") as cancel:
                require(cancel.read(16) == struct.pack("!IIII", 16, 80877102, 123, 456),
                        "expected encrypted PostgreSQL CancelRequest, not a new session")
        return budget

    with listen() as postgres, listen() as objects, ThreadPoolExecutor(max_workers=1) as executor:
        result = executor.submit(observe_cancellation, postgres)
        try:
            run(migrate, "migrate-and-seed",
                env={**env, "PG_HOST": "127.0.0.1", "PG_PORT": str(postgres.getsockname()[1]),
                     "PG_SSLMODE": "require", "PG_MIGRATION_TIMEOUT_SECONDS": "1",
                     "OBJECT_STORAGE_ENDPOINT": f"http://127.0.0.1:{objects.getsockname()[1]}"},
                error="数据库迁移已取消: context deadline exceeded", timeout=4)
        finally:
            budget = result.result()
        require(budget and not select.select([postgres, objects], [], [], 0)[0],
                "migration must configure a lock budget and must not proceed to authorization or seeds")


def fixture_tls(openssl, directory, host_env):
    key, cert = directory / "server.key", directory / "server.crt"
    run(openssl, "req", "-x509", "-nodes", "-newkey", "rsa:2048", "-days", "1",
        "-subj", "/CN=localhost", "-keyout", key, "-out", cert, env=host_env)
    key.chmod(0o600)
    return cert, key


def bash_path(bash, path, env):
    if os.name != "nt":
        return Path(path).as_posix()
    bash_dir = Path(bash).resolve().parent
    candidates = (bash_dir / "cygpath.exe", bash_dir.parent / "usr" / "bin" / "cygpath.exe")
    cygpath = next((candidate for candidate in candidates if candidate.is_file()), None)
    require(cygpath is not None, "Windows Bash path conversion requires cygpath.exe")
    return subprocess.check_output([str(cygpath), "-u", str(path)], env=env, encoding="utf-8").strip()


def verify_job_config(migrate, host_env, tls):
    import yaml

    expected_secret_keys = {
        "PG_PASSWORD", "PG_PRIV_USER", "PG_PRIV_PASSWORD", "OBJECT_STORAGE_ACCESS_KEY", "OBJECT_STORAGE_SECRET_KEY",
        "APP_ENCRYPTION_KEY", "APP_HMAC_KEY", "BOOTSTRAP_ADMIN_PHONE", "BOOTSTRAP_ADMIN_NAME",
        "BOOTSTRAP_ADMIN_PASSWORD", "BOOTSTRAP_PLATFORM_ADMIN_USERNAME", "BOOTSTRAP_PLATFORM_ADMIN_PASSWORD",
    }
    for overlay in ("acceptance", "staging", "prod-saas", "prod-school"):
        with tempfile.TemporaryDirectory() as directory:
            command = ["kubectl", "kustomize", ROOT / "deploy/overlays" / overlay]
            if overlay == "prod-school":
                profile = Path(directory) / "school.json"
                profile.write_text(json.dumps({"tenantId": int(SCHOOL_ID), "appHost": "learn.school.example",
                                               "toolHost": "tools.school.example"}), encoding="utf-8")
                bash = shutil.which("bash", path=host_env["PATH"])
                if os.name == "nt":
                    git = shutil.which("git", path=host_env["PATH"])
                    if git:
                        git_root = Path(git).resolve().parent.parent
                        git_bash = git_root / "bin" / "bash.exe"
                        if git_bash.is_file() and (git_root / "usr" / "bin" / "cygpath.exe").is_file():
                            bash = str(git_bash)
                require(bash, "school overlay rendering requires Bash on PATH")
                command = [bash, bash_path(bash, ROOT / "deploy/scripts/render-school.sh", host_env),
                           bash_path(bash, profile, host_env)]
            render = subprocess.check_output(command, env=host_env, encoding="utf-8", errors="replace")
        objects = [doc for doc in yaml.safe_load_all(render) if doc]
        job, = (doc for doc in objects if doc["kind"] == "Job" and doc["metadata"]["name"] == "chaimir-migrate")
        namespace = job["metadata"]["namespace"]
        pod = job["spec"]["template"]["spec"]
        container, = pod["containers"]
        require(pod["automountServiceAccountToken"] is False and not container.get("envFrom"),
                f"{overlay}: initialization Job must not receive a token or bulk environment")
        config_maps = {doc["metadata"]["name"]: doc["data"] for doc in objects
                       if doc["kind"] == "ConfigMap" and doc["metadata"].get("namespace") == namespace}
        secret_keys = {doc["spec"]["target"]["name"]: {mapping["secretKey"] for mapping in doc["spec"]["data"]}
                       for doc in objects if doc["kind"] == "ExternalSecret" and doc["metadata"].get("namespace") == namespace}
        env, projected_secrets = {}, set()
        for item in container["env"]:
            name = item["name"]
            require(name not in env and set(item) == {"name", "valueFrom"}, f"{overlay}: invalid Job env {name}")
            (source, ref), = item["valueFrom"].items()
            require(ref["key"] == name and not ref.get("optional"), f"{overlay}: mismatched Job env {name}")
            if source == "configMapKeyRef":
                env[name] = config_maps[ref["name"]][name]
            else:
                require(source == "secretKeyRef" and name in secret_keys[ref["name"]],
                        f"{overlay}: unresolved Job secret key {name}")
                projected_secrets.add(name)
                env[name] = "Offline!7" + secrets.token_hex(16)
        require(projected_secrets == expected_secret_keys, f"{overlay}: initialization Job secret scope changed")
        require(not any(name.startswith(("HTTP_", "REDIS_", "NATS_", "JWT_", "SMS_")) for name in env),
                f"{overlay}: server-only configuration in initialization Job")

        def probe(command, expected, *, postgres_behavior=None, **overrides):
            with listen() as postgres, listen() as objects:
                probe_env = {**host_env, **env, "PG_HOST": "127.0.0.1", "PG_PORT": str(postgres.getsockname()[1]),
                             "PG_STARTUP_TIMEOUT_SECONDS": "1", "PG_STARTUP_RETRY_INTERVAL_MILLISECONDS": "100",
                             "OBJECT_STORAGE_ENDPOINT": f"http://127.0.0.1:{objects.getsockname()[1]}", **overrides}
                attempted = False
                if postgres_behavior:
                    # Neither behavior serves PostgreSQL; a held connection stalls the handshake.
                    with ExitStack() as dials, ThreadPoolExecutor(max_workers=1) as executor:
                        result = executor.submit(run, migrate, command, env=probe_env, error=expected, timeout=4)
                        while not result.done():
                            if select.select([postgres], [], [], 0.1)[0]:
                                conn, _ = postgres.accept()
                                if postgres_behavior == "stall":
                                    dials.enter_context(conn)
                                else:
                                    conn.close()
                                attempted = True
                        result.result()
                else:
                    run(migrate, command, env=probe_env, error=expected)
                    attempted = bool(select.select([postgres], [], [], 0)[0])
                require(attempted == bool(postgres_behavior) and not select.select([objects], [], [], 0)[0],
                        f"{overlay}: unexpected dependency access for {command}: {expected}")

        probe("migrate-and-seed", "等待迁移数据库就绪失败", postgres_behavior="disconnect", APP_ENV="")
        adapters = json.loads(env["SIM_BACKEND_STDIO_ADAPTERS_JSON"])
        adapters[0]["image"] = adapters[0]["image"].split("@", 1)[0] + "@sha256:abc"
        probe("migrate-and-seed", "SIM_BACKEND_STDIO_ADAPTERS_JSON 第 0 项 image",
              SIM_BACKEND_STDIO_ADAPTERS_JSON=json.dumps(adapters))
        probe("migrate-and-seed", "PG_GRANT_TIMEOUT_SECONDS", PG_GRANT_TIMEOUT_SECONDS="0")
        probe("migrate-and-seed", "PG_MIGRATION_TIMEOUT_SECONDS", PG_MIGRATION_TIMEOUT_SECONDS="0")
        probe("seed-acceptance", "seed-acceptance 仅允许 APP_ENV=test", APP_ENV="prod")
        if overlay == "acceptance":
            verify_migration_deadline(migrate, {**host_env, **env}, tls)
            probe("seed-acceptance", "BOOTSTRAP_ADMIN_PASSWORD 必须配置为符合验收账号密码强度",
                  BOOTSTRAP_ADMIN_PASSWORD="weak")
            probe("seed-acceptance", "SCHOOL_TENANT_ID 必须为验收夹具租户", DEPLOY_MODE="school", SCHOOL_TENANT_ID="7")
            probe("seed-acceptance", "等待 PostgreSQL 就绪失败", postgres_behavior="disconnect",
                  SIM_BACKEND_STDIO_ADAPTERS_JSON="", PG_GRANT_TIMEOUT_SECONDS="",
                  PG_MIGRATION_TIMEOUT_SECONDS="", SNOWFLAKE_NODE_ID="")
            probe("seed-acceptance", "等待 PostgreSQL 就绪失败", postgres_behavior="stall",
                  PG_SSLMODE="require", PG_APP_MIN_CONNS="1", PG_APP_MAX_CONNS="1")
        print(f"PASS {overlay} initialization Job projection and command guards")


def start_postgres(args, clean, tmp, host_env, password):
    docker_host = "npipe:////./pipe/dockerDesktopLinuxEngine" if os.name == "nt" else "unix:///var/run/docker.sock"
    docker = ("docker", "--host", docker_host)
    dockerfile = ROOT / "images/infra/postgres/Dockerfile"
    image, = [line.split()[1] for line in dockerfile.read_text().splitlines() if line.startswith("FROM ")]
    require("@sha256:" in image, "PostgreSQL upstream image is not pinned by digest")
    tls = tmp / "postgres-tls"
    tls.mkdir()
    cert, key = fixture_tls(args.openssl, tls, host_env)
    env = {**host_env, "POSTGRES_PASSWORD": password, "FIXTURE_POSTGRES_CERT": cert.read_text(),
           "FIXTURE_POSTGRES_KEY": key.read_text()}
    created = run(*docker, "create", "--pull=never", "--user=postgres", "--read-only", "--cap-drop=ALL",
                  "--security-opt=no-new-privileges", "--memory=256m", "--cpus=1",
                  "--label=chaimir.io/purpose=database-bootstrap",
                  "--tmpfs", "/tmp:rw,noexec,nosuid,size=16m",
                  "--tmpfs", "/var/run/postgresql:rw,noexec,nosuid,size=4m,mode=1777",
                  "--volume", "/var/lib/postgresql",
                  "--env", "POSTGRES_PASSWORD", "--env=POSTGRES_USER=fixture",
                  "--env", "FIXTURE_POSTGRES_CERT", "--env", "FIXTURE_POSTGRES_KEY",
                  "--env=POSTGRES_DB=postgres", "--env=POSTGRES_INITDB_ARGS=--auth=scram-sha-256 --locale=C -E UTF8",
                  "-p", "127.0.0.1::5432", "--entrypoint=sh", image, "-ec",
                  "umask 077; printf '%s' \"$FIXTURE_POSTGRES_CERT\" > /tmp/server.crt; "
                  "printf '%s' \"$FIXTURE_POSTGRES_KEY\" > /tmp/server.key; "
                  "unset FIXTURE_POSTGRES_CERT FIXTURE_POSTGRES_KEY; exec docker-entrypoint.sh postgres -c ssl=on "
                  "-c ssl_cert_file=/tmp/server.crt -c ssl_key_file=/tmp/server.key", env=env, timeout=300)
    clean.callback(run, *docker, "rm", "--force", "--volumes", created, env=host_env, timeout=300)

    def logs():
        evidence = args.evidence_dir / "notification-postgres.log"
        try:
            result = subprocess.run([*docker, "logs", created], env=host_env, stdout=subprocess.PIPE,
                                    stderr=subprocess.STDOUT, timeout=60)
        except (OSError, subprocess.SubprocessError) as error:
            evidence.write_text(f"Docker logs unavailable during cleanup: {error}\n", encoding="utf-8")
            return
        evidence.write_bytes(result.stdout if result.returncode == 0 else
                             result.stdout + f"\nDocker logs exited {result.returncode}\n".encode())

    clean.callback(logs)
    run(*docker, "start", created, env=host_env, timeout=300)
    deadline = time.monotonic() + 120
    while True:
        remaining = deadline - time.monotonic()
        require(remaining > 0, "isolated PostgreSQL did not become ready; see notification-postgres.log")
        try:
            ready = subprocess.run([*docker, "exec", created, "pg_isready", "-h", "127.0.0.1",
                                    "-U", "fixture", "-d", "postgres"],
                                   env=host_env, capture_output=True, timeout=min(5, remaining))
            if ready.returncode == 0:
                break
        except subprocess.TimeoutExpired:
            pass
        time.sleep(0.25)
    version = run(*docker, "exec", created, "postgres", "--version", env=host_env)
    print(f"PostgreSQL dependency {image}; {version}", flush=True)
    port = run(*docker, "port", created, "5432/tcp", env=host_env).removeprefix("127.0.0.1:")
    return (*docker, "exec", "-i", "--env", "PGPASSWORD", "--env", "PGSSLMODE",
            "--env", "PGCLIENTENCODING", created, "psql"), port, image


def start_rustfs(args, clean, tmp, host_env, cfg):
    env = {**host_env, "RUSTFS_ACCESS_KEY": cfg["OBJECT_STORAGE_ACCESS_KEY"],
           "RUSTFS_SECRET_KEY": cfg["OBJECT_STORAGE_SECRET_KEY"],
           "RUSTFS_REGION": cfg["OBJECT_STORAGE_REGION"], "RUSTFS_CONSOLE_ENABLE": "false"}
    if args.rustfs_bin:
        port = str(unused_port())
        data = tmp / "s3"
        data.mkdir()
        log = clean.enter_context((tmp / "rustfs.log").open("wb"))
        # Isolate the native binary's working files and bind only to loopback.
        process = subprocess.Popen([args.rustfs_bin, "server", "--address", f"127.0.0.1:{port}", data],
                                   env=env, cwd=tmp, stdout=log, stderr=log)

        def stop():
            process.terminate()
            process.wait(timeout=15)

        clean.callback(stop)
    else:
        docker_host = "npipe:////./pipe/dockerDesktopLinuxEngine" if os.name == "nt" else "unix:///var/run/docker.sock"
        docker = ("docker", "--host", docker_host)
        dockerfile = ROOT / "images/infra/rustfs/Dockerfile"
        image, = [line.split()[1] for line in dockerfile.read_text().splitlines() if line.startswith("FROM ")]
        require("@sha256:" in image, "RustFS upstream image is not pinned by digest")
        flags = [arg for key in env if key.startswith("RUSTFS_") for arg in ("--env", key)]
        container = run(*docker, "create", "-p", "127.0.0.1::9000", "--env", "RUSTFS_VOLUMES=/data",
                        "--env", "RUSTFS_ADDRESS=:9000", *flags, image, env=env, timeout=300)
        clean.callback(run, *docker, "rm", "--force", "--volumes", container, env=env, timeout=300)

        def capture_failure_logs(exc_type, exc, traceback):
            if exc_type is not None:
                log_path = args.evidence_dir / "rustfs-failure.log"
                try:
                    logs = subprocess.run([*docker, "logs", "--tail", "100", container], env=env,
                                          timeout=10, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                          encoding="utf-8", errors="replace")
                    output = logs.stdout
                except (OSError, subprocess.SubprocessError) as error:
                    output = f"Docker logs unavailable during failure cleanup: {error}\n"
                log_path.write_text(output, encoding="utf-8")
                print(f"RustFS failure logs saved to {log_path}\n{output[-5000:]}", flush=True)
            return False

        clean.push(capture_failure_logs)
        run(*docker, "start", container, env=env, timeout=300)
        port = run(*docker, "port", container, "9000/tcp", env=env).removeprefix("127.0.0.1:")
        require(port.isdecimal(), "RustFS did not bind to a loopback port")
    endpoint = f"http://127.0.0.1:{port}"
    for _ in range(100):
        if args.rustfs_bin and process.poll() is not None:
            break
        health = subprocess.run(["curl", "-qfsS", "--max-time", "1", endpoint + "/health/ready"],
                                env=host_env, capture_output=True, timeout=3)
        if health.returncode == 0:
            return endpoint
        time.sleep(0.2)
    if args.rustfs_bin:
        details = (tmp / "rustfs.log").read_text(encoding="utf-8", errors="replace")
    else:
        logs = subprocess.run([*docker, "logs", "--tail", "25", container], env=env, timeout=5,
                              stdout=subprocess.PIPE, stderr=subprocess.STDOUT, encoding="utf-8", errors="replace")
        details = logs.stdout
    raise RuntimeError(f"RustFS did not become ready\n{details[-3000:]}")


def verify_session_schema(sql):
    sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
DO $$
DECLARE seeded auth_session%ROWTYPE;
BEGIN
    SELECT * INTO STRICT seeded FROM auth_session WHERE device_info = 'acceptance-seed-revoked';
    IF seeded.status <> 2 OR seeded.login_id IS DISTINCT FROM seeded.id THEN
        RAISE EXCEPTION 'acceptance seed must retain the revoked credential and its login';
    END IF;

    INSERT INTO auth_session (id, tenant_id, account_id, login_id, refresh_token_hash, status, expire_at)
    VALUES (1, seeded.tenant_id, seeded.account_id, 1, decode(repeat('01', 32), 'hex'), 1, now() + interval '1 hour');
    BEGIN
        INSERT INTO auth_session (id, tenant_id, account_id, login_id, refresh_token_hash, status, expire_at)
        VALUES (2, seeded.tenant_id, seeded.account_id, 2, decode(repeat('02', 32), 'hex'), 1, now() + interval '1 hour');
        RAISE EXCEPTION 'a second active credential should fail';
    EXCEPTION WHEN unique_violation THEN NULL;
    END;
END $$;
SAVEPOINT rotation;
UPDATE auth_session SET status = 2 WHERE id = 1;
INSERT INTO auth_session (id, tenant_id, account_id, login_id, refresh_token_hash, status, expire_at)
SELECT 2, tenant_id, account_id, login_id, decode(repeat('03', 32), 'hex'), 1, expire_at FROM auth_session WHERE id = 1;
DO $$ BEGIN
    IF (SELECT id FROM auth_session WHERE login_id = 1 AND status = 1) IS DISTINCT FROM 2::bigint THEN
        RAISE EXCEPTION 'rotation must preserve the logical login with a new credential';
    END IF;
END $$;
ROLLBACK TO SAVEPOINT rotation;
DO $$ BEGIN
    IF (SELECT id FROM auth_session WHERE login_id = 1 AND status = 1) IS DISTINCT FROM 1::bigint THEN
        RAISE EXCEPTION 'failed rotation must retain the original active credential';
    END IF;
END $$;
SET LOCAL app.tenant_id = '1';
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM auth_session WHERE login_id = 1) THEN
        RAISE EXCEPTION 'credential must not be readable from another tenant';
    END IF;
END $$;
ROLLBACK;
""", application=True)


def verify_ip_storage(sql):
    ip_columns = sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                     "AND udt_name='inet' AND (table_name,column_name) IN "
                     "(('auth_session','ip'),('platform_auth_session','ip'),('audit_log','ip'))")
    host_constraints = sql("SELECT count(*) FROM pg_constraint WHERE contype='c' "
                           "AND conrelid IN ('auth_session'::regclass,'platform_auth_session'::regclass,'audit_log'::regclass) "
                           "AND pg_get_constraintdef(oid) LIKE '%masklen(ip)%' "
                           "AND pg_get_constraintdef(oid) LIKE '%family(ip)%'")
    require(ip_columns == "3" and host_constraints == "3",
            f"session and audit IPs must be nullable native INET host addresses: columns={ip_columns}, checks={host_constraints}")
    sql(f"""
BEGIN;
UPDATE auth_session SET ip='127.0.0.1'::inet WHERE device_info='acceptance-seed-revoked';
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM auth_session WHERE device_info='acceptance-seed-revoked' AND ip='127.0.0.1'::inet) THEN
        RAISE EXCEPTION 'IPv4 session address did not round trip';
    END IF;
END $$;
UPDATE auth_session SET ip='2001:db8::1'::inet WHERE device_info='acceptance-seed-revoked';
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM auth_session WHERE device_info='acceptance-seed-revoked' AND ip='2001:db8::1'::inet) THEN
        RAISE EXCEPTION 'IPv6 session address did not round trip';
    END IF;
END $$;
UPDATE auth_session SET ip=NULL WHERE device_info='acceptance-seed-revoked';
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM auth_session WHERE device_info='acceptance-seed-revoked' AND ip IS NULL) THEN
        RAISE EXCEPTION 'missing client address must remain SQL NULL';
    END IF;
    BEGIN
        UPDATE auth_session SET ip='192.0.2.0/24'::inet WHERE device_info='acceptance-seed-revoked';
        RAISE EXCEPTION 'network prefixes must be rejected for a client host address';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
END $$;
ROLLBACK;
""")


def verify_sandbox_creation_identity(sql):
    sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
DO $$
DECLARE
    seeded sandbox%ROWTYPE;
    profile text;
    access_code smallint;
    fixture_key text;
    frozen_digest text;
    next_id bigint := 1;
BEGIN
    SELECT * INTO STRICT seeded FROM sandbox WHERE id = 910000000000001021;
    FOREACH profile IN ARRAY ARRAY['contest-battle', 'experiment', 'contest-solve',
                                   'vulnerability-prevalidate', 'judge-private'] LOOP
        access_code := CASE profile WHEN 'experiment' THEN 1 WHEN 'contest-solve' THEN 2
                         WHEN 'contest-battle' THEN 3 WHEN 'vulnerability-prevalidate' THEN 4
                         WHEN 'judge-private' THEN 5 END;
        fixture_key := CASE WHEN profile = 'contest-battle' THEN 'contest:2026:battle:17'
                            ELSE 'ci-create-' || profile END;
        frozen_digest := 'sha256:' || encode(sha256(convert_to(fixture_key, 'UTF8')), 'hex');
        INSERT INTO sandbox_composition (composition_digest, snapshot)
        SELECT frozen_digest, jsonb_set(jsonb_set(snapshot, '{{spec,access_profile}}', to_jsonb(profile)),
                                       '{{composition_digest}}', to_jsonb(frozen_digest))
        FROM sandbox_composition WHERE composition_digest = seeded.composition_digest;
        INSERT INTO sandbox (id, tenant_id, source_ref, scope_ref, composition_digest,
                             access_profile, owner_account_id, phase, status,
                             code_storage_key, expire_at)
        VALUES (next_id, seeded.tenant_id, fixture_key, fixture_key,
                frozen_digest, access_code,
                seeded.owner_account_id, 1, 1, '', now() + interval '1 hour');
        BEGIN
            INSERT INTO sandbox (id, tenant_id, source_ref, scope_ref, composition_digest,
                                 access_profile, owner_account_id, phase, status,
                                 code_storage_key, expire_at)
            SELECT next_id + 1, tenant_id, source_ref, scope_ref,
                   composition_digest, access_profile, owner_account_id,
                   phase, status, code_storage_key, expire_at FROM sandbox WHERE id = next_id;
            IF profile <> 'contest-battle' THEN
                RAISE EXCEPTION 'active singleton duplicated for %', profile;
            END IF;
        EXCEPTION WHEN unique_violation THEN
            IF profile = 'contest-battle' THEN
                RAISE EXCEPTION 'battle startup attempts must have independent sandboxes';
            END IF;
        END;
        IF profile = 'contest-battle' AND
           (SELECT count(*) FROM sandbox WHERE scope_ref = fixture_key AND status <> 5) <> 2 THEN
            RAISE EXCEPTION 'scope cleanup must discover both battle startup attempts';
        END IF;
        IF profile <> 'contest-battle' THEN
            UPDATE sandbox SET status = 5 WHERE id = next_id;
            INSERT INTO sandbox (id, tenant_id, source_ref, scope_ref, composition_digest,
                                 access_profile, owner_account_id, phase, status,
                                 code_storage_key, expire_at)
            SELECT next_id + 1, tenant_id, source_ref, scope_ref,
                   composition_digest, access_profile, owner_account_id,
                   1, 1, code_storage_key, expire_at FROM sandbox WHERE id = next_id;
        END IF;
        INSERT INTO sandbox (id, tenant_id, source_ref, scope_ref, composition_digest,
                             access_profile, owner_account_id, phase, status,
                             code_storage_key, expire_at)
        SELECT next_id + attempt, tenant_id, source_ref,
               scope_ref || ':component', composition_digest, access_profile,
               owner_account_id, 1, 1, code_storage_key, expire_at
        FROM sandbox CROSS JOIN generate_series(2, 3) AS attempt WHERE id = next_id;
        next_id := next_id + 4;
    END LOOP;
END $$;
ROLLBACK;
""", application=True)


def sqlc_query(module, name):
    source = (ROOT / f"backend/db/queries/{module}.sql").read_text(encoding="utf-8")
    _, marker, remainder = source.partition(f"-- name: {name} :")
    require(marker, f"missing {module} sqlc query {name}")
    _, _, remainder = remainder.partition("\n")
    query, _, _ = remainder.partition("\n-- name:")
    return query.strip()


def verify_sqlc_queries(connection):
    command, env = connection
    statements = ["BEGIN;"]
    total = 0
    for path in sorted((ROOT / "backend/internal").glob("**/internal/sqlcgen/*.sql.go")):
        queries = re.findall(r"(?m)^const \w+ = \x60(-- name: [^\n]+\n.*?)\x60", path.read_text(encoding="utf-8"), re.DOTALL)
        require(queries, f"generated SQLC file has no queries: {path.relative_to(ROOT)}")
        for query in queries:
            statements.extend((f"PREPARE chaimir_query AS {query.rstrip().removesuffix(';')};", "DEALLOCATE chaimir_query;"))
            total += 1
    require(total > 0, "SQLC query validation found no generated queries")
    statements.append("ROLLBACK;")
    run(*command, "-q", env=env, input_text="\n".join(statements), timeout=120)
    print(f"PostgreSQL parsed and type-checked {total} generated SQLC queries without executing them", flush=True)
    run(*command, "-q", env=env,
        input_text="PREPARE retired_progress_key AS SELECT p.id FROM lesson_progress p;",
        error="column p.id does not exist")
    print("PostgreSQL rejected a query using the retired lesson progress key", flush=True)


def verify_content_version_storage(sql):
    create = (sqlc_query("content", "CreateContentItem")
              .replace("sqlc.arg(version_hash)::text", "$15::text")
              .replace("sqlc.arg(body)", "$16")
              .replace("sqlc.arg(sensitive_fields)", "$17"))
    update = (sqlc_query("content", "UpdateDraftContentItem")
              .replace("sqlc.arg(version_hash)::text", "$9::text")
              .replace("sqlc.arg(body)", "$10")
              .replace("sqlc.arg(sensitive_fields)", "$11"))
    visible = sqlc_query("content", "GetVisibleContentItemWithBodyByID")
    listing = sqlc_query("content", "ListContentItems")
    sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
PREPARE create_content AS {create}
PREPARE update_content AS {update}
PREPARE visible_content AS {visible}
PREPARE listed_content AS {listing}
CREATE TEMP TABLE content_version_owner AS
SELECT author_id FROM content_item WHERE code = 'quiz-bft-safety-liveness' AND tenant_id = {SCHOOL_ID};
DO $$
DECLARE
    owner_id bigint := (SELECT author_id FROM content_version_owner);
    item_row record;
BEGIN
    IF owner_id IS NULL THEN RAISE EXCEPTION 'acceptance content version was not seeded'; END IF;
    EXECUTE format($q$EXECUTE create_content(1, {SCHOOL_ID}, 'ci-content-version', '1.0.0',
        3, 'Draft', NULL, 2, '{{}}', '{{}}', %s, 1, 2, 1, repeat('11', 32), '{{"answer":1}}', '{{answer}}')$q$,
        owner_id) INTO item_row;
    IF item_row.id IS DISTINCT FROM 1 THEN RAISE EXCEPTION 'content version was not created'; END IF;
    EXECUTE $q$EXECUTE update_content({SCHOOL_ID}, 1, 'Revised', NULL, 2, '{{}}', '{{}}',
        3, repeat('22', 32), '{{"answer":2}}', '{{answer}}')$q$ INTO item_row;
    EXECUTE 'EXECUTE visible_content({SCHOOL_ID}, 1)' INTO item_row;
    IF item_row.title IS DISTINCT FROM 'Revised' OR item_row.version_hash IS DISTINCT FROM repeat('22', 32)
       OR item_row.body IS DISTINCT FROM '{{"answer":2}}'::jsonb
       OR item_row.sensitive_fields IS DISTINCT FROM ARRAY['answer'] THEN
        RAISE EXCEPTION 'content metadata, body and sensitive paths did not change together';
    END IF;
    EXECUTE format($q$EXECUTE listed_content({SCHOOL_ID}, 0, 0, 0, '', '', 'ci-content-version',
        0, 0, 0, false, %s, 5, 0)$q$, owner_id) INTO item_row;
    IF item_row.id IS DISTINCT FROM 1 OR to_jsonb(item_row) ?| ARRAY['body', 'sensitive_fields'] THEN
        RAISE EXCEPTION 'list did not return the content metadata-only projection';
    END IF;
    PERFORM set_config('app.tenant_id', '2', true);
    EXECUTE 'EXECUTE visible_content(2, 1)' INTO item_row;
    IF item_row.id IS NOT NULL OR EXISTS (SELECT FROM content_item WHERE id = 1) THEN
        RAISE EXCEPTION 'another school read the shared draft';
    END IF;
    PERFORM set_config('app.tenant_id', '{SCHOOL_ID}', true);
    UPDATE content_item SET status = 2 WHERE id = 1;
    PERFORM set_config('app.tenant_id', '2', true);
    EXECUTE 'EXECUTE visible_content(2, 1)' INTO item_row;
    IF item_row.id IS DISTINCT FROM 1 THEN RAISE EXCEPTION 'published shared content was hidden'; END IF;
    UPDATE content_item SET body = '{{}}' WHERE id = 1;
    IF FOUND THEN RAISE EXCEPTION 'another school changed shared content'; END IF;
END $$;
ROLLBACK;
""", application=True)


def verify_saved_workspace_history(sql):
    lookup = (sqlc_query("sandbox", "GetSavedWorkspaceKey").removesuffix(";")
              .replace("$1", "lookup_tenant").replace("$2", "lookup_source")
              .replace("@component_id", "lookup_component"))
    first_id = 9223000000000004100
    sql(f"""
BEGIN;
INSERT INTO sandbox_composition (composition_digest, snapshot)
SELECT 'sha256:' || encode(sha256(convert_to('ci-saved-workspace-' || component || access::text, 'UTF8')), 'hex'),
       jsonb_build_object('spec', jsonb_build_object('id', component, 'access_profile',
           CASE access WHEN 1 THEN 'experiment' ELSE 'contest-solve' END))
FROM unnest(ARRAY['entry', 'later', 'recent', 'tied']) component CROSS JOIN generate_series(1,2) access;
INSERT INTO sandbox (id, tenant_id, source_ref, scope_ref, composition_digest,
                     access_profile, owner_account_id, phase, status,
                     code_storage_key, code_hash, init_code_ref, expire_at, created_at)
SELECT {first_id} + fixture.n, seeded.tenant_id,
       fixture.source_ref, fixture.scope_ref,
       'sha256:' || encode(sha256(convert_to('ci-saved-workspace-' || fixture.component_id || fixture.access::text, 'UTF8')), 'hex'),
       fixture.access, seeded.owner_account_id, 1, 5, fixture.archive_key, fixture.archive_hash,
       fixture.init_ref, now() + interval '1 hour', now() + fixture.created_offset * interval '1 second'
FROM sandbox seeded CROSS JOIN (VALUES
    (0, 'ci-exp', 'ci-exp:a', 'entry', 1, 'ci/archive-a', decode(repeat('ab',32),'hex'), NULL, 0),
    (1, 'ci-exp', 'ci-exp:a', 'later', 1, 'ci/archive-later', decode(repeat('ab',32),'hex'), NULL, 1),
    (2, 'ci-exp', 'ci-exp:b', 'entry', 1, '', NULL, 'ci/archive-a', 2),
    (3, 'ci-exp', 'ci-exp:b', 'entry', 1, '', NULL, 'ci/archive-a', 3),
    (4, 'ci-exp', 'ci-exp', 'entry', 2, 'ci/solve-saved', decode(repeat('ab',32),'hex'), NULL, 4),
    (5, 'ci-exp', 'ci-exp', 'entry', 2, '', NULL, 'ci/solve-saved', 5),
    (6, 'ci-other', 'ci-other:a', 'entry', 1, 'ci/other-source', decode(repeat('ab',32),'hex'), NULL, 6),
    (7, 'ci-exp', 'ci-exp:b', 'recent', 1, 'ci/archive-newer', decode(repeat('ab',32),'hex'), NULL, 8),
    (8, 'ci-exp', 'ci-exp:a', 'recent', 1, 'ci/archive-older', decode(repeat('ab',32),'hex'), NULL, 7),
    (9, 'ci-exp', 'ci-exp:a', 'tied', 1, 'ci/archive-lower-id', decode(repeat('ab',32),'hex'), NULL, 9),
    (10, 'ci-exp', 'ci-exp:b', 'tied', 1, 'ci/archive-higher-id', decode(repeat('ab',32),'hex'), NULL, 9)
) AS fixture(n, source_ref, scope_ref, component_id, access, archive_key, archive_hash, init_ref, created_offset)
WHERE seeded.id = 910000000000001021;
SET LOCAL ROLE chaimir_app;
DO $$
DECLARE
    reader_tenant bigint;
    lookup_tenant bigint;
    lookup_source text;
    lookup_component text;
    expected text;
    observed text;
BEGIN
    PERFORM set_config('app.tenant_id', '{SCHOOL_ID}', true);
    SELECT i.tenant_id, i.source_ref, bound.ref->>'component_id', b.code_storage_key
      INTO STRICT lookup_tenant, lookup_source, lookup_component, expected
      FROM (SELECT *, 'experiment:' || extract(year FROM started_at AT TIME ZONE 'UTC')::int || ':instance:' || id AS source_ref, 'experiment:' || extract(year FROM started_at AT TIME ZONE 'UTC')::int || ':instance:' || id || ':scope:' || generation_id AS scope_ref FROM experiment_instance) i
      JOIN experiment e ON (e.tenant_id, e.id) = (i.tenant_id, i.experiment_id)
     CROSS JOIN LATERAL jsonb_array_elements(i.sandbox_refs) bound(ref)
      JOIN sandbox b ON b.tenant_id = i.tenant_id AND b.id::text = bound.ref->>'sandbox_id'
        AND (b.source_ref, b.scope_ref) = (i.source_ref, i.scope_ref)
      JOIN sandbox_composition c ON c.composition_digest = b.composition_digest
     CROSS JOIN LATERAL jsonb_array_elements(e.components->'envs') env(spec)
     WHERE b.id = 910000000000001021
       AND c.snapshot->'spec'->>'id' = bound.ref->>'component_id'
       AND env.spec->>'composition_digest' = c.composition_digest;
    observed := ({lookup});
    IF expected IS NULL OR expected = '' OR observed IS DISTINCT FROM expected THEN
        RAISE EXCEPTION 'seeded experiment archive for tenant %, source %, component %: expected %, got %',
            lookup_tenant, lookup_source, lookup_component, expected, observed;
    END IF;

    FOR reader_tenant, lookup_tenant, lookup_source, lookup_component, expected IN
        SELECT * FROM (VALUES
            ({SCHOOL_ID}, {SCHOOL_ID}, 'ci-exp', 'entry', 'ci/archive-a'),
            ({SCHOOL_ID}, {SCHOOL_ID}, 'ci-exp', 'later', 'ci/archive-later'),
            ({SCHOOL_ID}, {SCHOOL_ID}, 'ci-exp', 'recent', 'ci/archive-newer'),
            ({SCHOOL_ID}, {SCHOOL_ID}, 'ci-exp', 'tied', 'ci/archive-higher-id'),
            ({SCHOOL_ID}, {SCHOOL_ID}, 'ci-exp', 'missing', NULL),
            ({SCHOOL_ID}, {SCHOOL_ID}, 'ci-exp', '', 'ci/solve-saved'),
            ({SCHOOL_ID}, {SCHOOL_ID}, 'ci-other', 'entry', 'ci/other-source'),
            ({SCHOOL_ID}, 1, 'ci-exp', 'entry', NULL),
            (1, {SCHOOL_ID}, 'ci-exp', 'entry', NULL)
        ) AS cases(reader, tenant_id, source_ref, component_id, archive_key)
    LOOP
        PERFORM set_config('app.tenant_id', reader_tenant::text, true);
        observed := ({lookup});
        IF observed IS DISTINCT FROM expected THEN
            RAISE EXCEPTION 'saved archive for tenant %, source %, component %: expected %, got %',
                lookup_tenant, lookup_source, lookup_component, expected, observed;
        END IF;
    END LOOP;
END $$;
ROLLBACK;
""")


def verify_sandbox_idle_lock_skip(sql, connection, maintenance_role):
    command, env = connection
    first_id = 9223000000000004200
    second_id = first_id + 1
    ids = f"{first_id}, {second_id}"
    mark_idle = sqlc_query("sandbox", "MarkIdleSandboxes")
    sql(f"""
INSERT INTO sandbox (id, tenant_id, source_ref, scope_ref, composition_digest,
                     access_profile, owner_account_id, phase, status,
                     code_storage_key, last_active_at, expire_at)
SELECT fixture.id, s.tenant_id, 'ci-idle-lock-' || fixture.id,
       'ci-idle-lock-' || fixture.id, s.composition_digest,
       s.access_profile, s.owner_account_id, 4, 2, '', now() - interval '1 day', now() + interval '1 hour'
FROM sandbox s CROSS JOIN (VALUES ({first_id}), ({second_id})) AS fixture(id)
WHERE s.id = 910000000000001021;
""")

    def scan():
        rows = sql(f"""
BEGIN;
SET LOCAL lock_timeout = '2s';
{maintenance_role}
{mark_idle}
SELECT id, status FROM sandbox WHERE id IN ({ids}) ORDER BY id;
ROLLBACK;
""").splitlines()
        return [row for row in rows if row.startswith((f"{first_id}|", f"{second_id}|"))]

    try:
        with ThreadPoolExecutor(max_workers=1) as executor, subprocess.Popen(
            [*command, "-q"], env=env, text=True, encoding="utf-8", stdin=subprocess.PIPE,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        ) as locker:
            try:
                locker.stdin.write(f"BEGIN; SET LOCAL statement_timeout = '5s'; {maintenance_role}\n"
                                   f"SELECT id FROM sandbox WHERE id = {first_id} FOR UPDATE;\n")
                locker.stdin.flush()
                locked = executor.submit(locker.stdout.readline).result(timeout=10).strip()
                require(locked == str(first_id), f"expected sandbox row lock, got {locked!r}")
                require(scan() == [f"{first_id}|2", f"{second_id}|8"],
                        "idle scan must skip only the locked eligible sandbox")
                locker.stdin.write("ROLLBACK;\n")
                locker.stdin.close()
                require(locker.wait(timeout=5) == 0, "sandbox lock session must exit cleanly")
            finally:
                if locker.poll() is None:
                    locker.kill()
                    locker.wait(timeout=5)
        require(scan() == [f"{first_id}|8", f"{second_id}|8"],
                "next idle scan must process the previously locked sandbox")

        activate = (sqlc_query("sandbox", "MarkSandboxActive")
                    .replace("sqlc.narg(expected_revision)", "$1")
                    .replace("sqlc.arg(tenant_id)", "$2").replace("sqlc.arg(id)", "$3"))
        save = sqlc_query("sandbox", "UpdateSandboxCode")
        setup = f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL statement_timeout = '5s';
PREPARE activate AS {activate}
PREPARE save_code AS {save}
"""
        sql(f"UPDATE sandbox SET status = 8 WHERE id = {first_id}")
        write = f"EXECUTE activate(1, {SCHOOL_ID}, {first_id});"
        sql(f"""{setup}
{write}
EXECUTE save_code({SCHOOL_ID}, {first_id}, 'ci/test.tar', decode(repeat('ab', 32), 'hex'));
ROLLBACK;
""", application=True)
        require(sql(f"SELECT status, workspace_revision, code_storage_key FROM sandbox WHERE id={first_id}") == "8|1|",
                "failed workspace write must roll back activity, revision and archive reference")
        with ThreadPoolExecutor(max_workers=2) as workers:
            writes = [workers.submit(sql, f"{setup}{write} COMMIT;", application=True) for _ in range(2)]
            updated = [line for result in writes for line in result.result().splitlines()
                       if line.startswith(f"ci-idle-lock-{first_id}|")]
        require(len(updated) == 1 and updated[0].endswith("|2"), "only one writer may claim the same revision")
        sql(f"{setup} EXECUTE activate(NULL, {SCHOOL_ID}, {first_id}); COMMIT;", application=True)
        require(sql(f"SELECT status, workspace_revision FROM sandbox WHERE id={first_id}") == "2|2",
                "workspace activity without a write must preserve the revision")
        print("Workspace revision competition, rollback and non-writing activity passed", flush=True)
    finally:
        sql(f"DELETE FROM sandbox WHERE id IN ({ids})")


def verify_sandbox_start_recovery(sql, maintenance_role):
    first_id = 9223000000000004000

    def scan(name):
        return (sqlc_query("sandbox", name).removesuffix(";")
                .replace("sqlc.arg(ready_deadline)::timestamptz", "now() - interval '10 minutes'")
                .replace("sqlc.arg(page_limit)::int", "2147483647")
                .replace("$1", "now() - interval '10 minutes'").replace("$2", "2147483647"))

    def mutation(name, **arguments):
        query = sqlc_query("sandbox", name).removesuffix(";")
        for parameter, expression in {"tenant_id": str(SCHOOL_ID), "id": "candidate", **arguments}.items():
            query = query.replace(f"sqlc.arg({parameter})", expression)
        return query

    claim = mutation("ClaimSandboxResources", lease_token="'ci-start-recovery'",
                     lease_seconds="30", expected_status="1")
    resume = mutation("StartRetainedSandbox")

    result = sql(f"""
BEGIN;
INSERT INTO sandbox (id, tenant_id, source_ref, scope_ref, composition_digest,
                     access_profile, owner_account_id, phase, status,
                     code_storage_key, last_active_at, updated_at, expire_at, keep_alive_until,
                     snapshot_ref, snapshot_expire_at)
SELECT {first_id} + n, s.tenant_id, 'ci-start-recovery-' || n,
       'ci-start-recovery-' || n, s.composition_digest,
       1, s.owner_account_id, CASE WHEN n = 3 THEN 2 ELSE 1 END,
       CASE WHEN n = 3 THEN 7 WHEN n IN (4, 5, 6, 8) THEN 3 WHEN n IN (9, 10) THEN 5 ELSE 1 END,
       '', now() - interval '15 minutes', now() - interval '15 minutes',
       CASE WHEN n IN (1, 5) THEN now() WHEN n IN (7, 8) THEN now() + interval '100 milliseconds'
            ELSE now() + interval '1 hour' END,
       CASE WHEN n IN (2, 6) THEN now() END,
       CASE WHEN n IN (9, 10) THEN 'ci-retained-snapshot' END,
       CASE WHEN n = 9 THEN now() + interval '1 hour' WHEN n = 10 THEN now() END
FROM sandbox s CROSS JOIN generate_series(0, 10) AS n WHERE s.id = 910000000000001021;
{maintenance_role}
SELECT 'start:' || COALESCE(string_agg(id::text, ',' ORDER BY id), '')
FROM ({scan('ListPendingSandboxStarts')}) AS pending WHERE id BETWEEN {first_id} AND {first_id + 3};
SELECT 'recycle:' || COALESCE(string_agg(id::text, ',' ORDER BY id), '')
FROM ({scan('ListRecycleCandidates')}) AS recyclable WHERE id BETWEEN {first_id} AND {first_id + 3};
RESET ROLE;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
DO $$
DECLARE
    candidate bigint;
    claimed bigint;
    valid_lease boolean;
    expected_status smallint;
    observed_status smallint;
    resumed bigint;
BEGIN
    PERFORM pg_sleep_until(now() + interval '100 milliseconds');
    FOR candidate IN SELECT unnest(ARRAY[{first_id}, {first_id + 1}, {first_id + 2}, {first_id + 7}]) LOOP
        WITH claim AS ({claim})
        SELECT id, resource_lease_until = updated_at + interval '30 seconds' AND updated_at > now()
        INTO claimed, valid_lease FROM claim;
        IF (candidate = {first_id} AND (claimed IS DISTINCT FROM candidate OR valid_lease IS DISTINCT FROM true))
            OR (candidate <> {first_id} AND claimed IS NOT NULL) THEN
            RAISE EXCEPTION 'unexpected startup claim for sandbox %: %', candidate, claimed;
        END IF;
    END LOOP;

    FOR candidate, expected_status IN
        SELECT * FROM (VALUES ({first_id + 4}, 1), ({first_id + 5}, 3), ({first_id + 6}, 3),
                              ({first_id + 8}, 3), ({first_id + 9}, 1), ({first_id + 10}, 5)) AS cases(id, status)
    LOOP
        PERFORM id FROM sandbox WHERE tenant_id = {SCHOOL_ID} AND id = candidate FOR UPDATE;
        {resume};
        GET DIAGNOSTICS resumed = ROW_COUNT;
        SELECT status INTO observed_status FROM sandbox WHERE tenant_id = {SCHOOL_ID} AND id = candidate;
        IF resumed <> (CASE WHEN expected_status = 1 THEN 1 ELSE 0 END)
            OR observed_status IS DISTINCT FROM expected_status THEN
            RAISE EXCEPTION 'unexpected retained resume for sandbox %: % rows, status %', candidate, resumed, observed_status;
        END IF;
    END LOOP;
END $$;
ROLLBACK;
""")
    require(f"start:{first_id}" in result.splitlines(), "startup retry must select only the unexpired creating sandbox")
    require(f"recycle:{first_id + 1},{first_id + 2},{first_id + 3}" in result.splitlines(),
            "recycle must select both hard-expired creating sandboxes and the idle ready sandbox")


def verify_inbox_unread(sql, maintenance_role):
    first_id = 9223000000000001000
    receiver = first_id + 100
    peer_receiver = receiver + 1
    foreign_tenant = first_id + 200
    count_query = sqlc_query("notify", "CountUnreadNotifications").removesuffix(";")
    source_ref = "contest:2026:safety:ci-notification-replay"
    source_receivers = sqlc_query("notify", "ListNotificationReceiversBySource").removesuffix(";")
    for token, value in (("sqlc.arg(receiver_ids)", f"ARRAY[{receiver}]"), ("$2", f"'{source_ref}'"), ("$1", SCHOOL_ID)):
        source_receivers = source_receivers.replace(token, value)
    require("sqlc.arg(" not in source_receivers and "$" not in source_receivers,
            "notification replay probe left unbound production query parameters")

    def count(label, account=receiver):
        query = count_query.replace("$1", str(account))
        return f"SELECT 'inbox:{label}|' || count FROM ({query}) AS unread;"

    output = sql(f"""
BEGIN;
INSERT INTO tenant (id, code, name, type, status, deploy_mode)
SELECT {foreign_tenant}, 'ci-notification-foreign', 'CI foreign inbox', type, status, deploy_mode
FROM tenant WHERE id = {SCHOOL_ID};
INSERT INTO account (id, tenant_id, phone_enc, phone_hash, name, base_identity, status)
VALUES ({receiver}, {SCHOOL_ID}, decode('00', 'hex'), decode(repeat('11', 32), 'hex'), 'CI receiver', 1, 2),
       ({receiver + 1}, {SCHOOL_ID}, decode('00', 'hex'), decode(repeat('12', 32), 'hex'), 'CI peer', 1, 2),
       ({receiver + 2}, {foreign_tenant}, decode('00', 'hex'), decode(repeat('13', 32), 'hex'), 'CI foreign', 1, 2);
INSERT INTO notification (id, tenant_id, receiver_id, type, title, content, source_ref, created_at)
VALUES ({first_id},     {SCHOOL_ID}, {receiver},     'ci', 'read one', 'body', 'notify:2026:fixture:read', now()),
       ({first_id + 1}, {SCHOOL_ID}, {receiver},     'ci', 'delete',   'body', 'notify:2026:fixture:delete', now()),
       ({first_id + 2}, {SCHOOL_ID}, {receiver},     'ci', 'expire',   'body', 'notify:2026:fixture:expire', now() - interval '2 days'),
       ({first_id + 3}, {SCHOOL_ID}, {receiver},     'ci', 'read all', 'body', 'notify:2026:fixture:read_all', now()),
       ({first_id + 4}, {SCHOOL_ID}, {receiver + 1}, 'ci', 'peer',     'body', 'notify:2026:fixture:peer', now()),
       ({first_id + 5}, {foreign_tenant}, {receiver + 2}, 'ci', 'foreign', 'body', 'notify:2026:fixture:foreign', now());
SELECT 'inbox:default-unread|' || count(*) FROM notification WHERE id = {first_id} AND is_read = FALSE;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
DO $$ BEGIN
    BEGIN
        INSERT INTO notification (id, tenant_id, receiver_id, type, title, content)
        VALUES ({first_id + 20}, {SCHOOL_ID}, {receiver}, 'ci', 'missing source', 'body');
        RAISE EXCEPTION 'notification accepted a missing request identity';
    EXCEPTION WHEN not_null_violation THEN NULL;
    END;
    BEGIN
        INSERT INTO notification (id, tenant_id, receiver_id, type, title, content, source_ref)
        VALUES ({first_id + 21}, {SCHOOL_ID}, {receiver}, 'ci', 'empty source', 'body', '');
        RAISE EXCEPTION 'notification accepted an empty request identity';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
END $$;
PREPARE inbox_create_source AS {sqlc_query("notify", "CreateNotification")}
EXECUTE inbox_create_source({first_id + 11}, {SCHOOL_ID}, {receiver}, 'contest.safety_paused', 'paused', 'fixture', '/student/contests/17', '{source_ref}', now());
SELECT 'inbox:source-first|' || count(*) FROM ({source_receivers}) AS persisted;
EXECUTE inbox_create_source({first_id + 12}, {SCHOOL_ID}, {receiver}, 'contest.safety_paused', 'paused', 'fixture', '/student/contests/17', '{source_ref}', now());
SELECT 'inbox:source-replay|' || count(*) FROM ({source_receivers}) AS persisted;
UPDATE notification SET is_read = TRUE WHERE tenant_id = {SCHOOL_ID} AND receiver_id = {receiver} AND source_ref = '{source_ref}';
PREPARE inbox_read_one AS {sqlc_query("notify", "MarkNotificationRead")}
PREPARE inbox_delete AS {sqlc_query("notify", "DeleteNotification")}
PREPARE inbox_read_all AS {sqlc_query("notify", "MarkAllNotificationsRead")}
{count("initial")}
EXECUTE inbox_read_one({first_id + 4}, {receiver});
EXECUTE inbox_delete({first_id + 5}, {receiver});
EXECUTE inbox_read_one({first_id}, {receiver});
SELECT 'inbox:read-row|' || count(*) FROM notification
WHERE id = {first_id} AND is_read AND is_deleted = false;
{count("read-one")}
EXECUTE inbox_delete({first_id + 1}, {receiver});
SELECT 'inbox:deleted-row|' || count(*) FROM notification
WHERE id = {first_id + 1} AND is_deleted = true;
{count("deleted")}
RESET ROLE;
SET LOCAL app.tenant_id = '';
{maintenance_role}
PREPARE inbox_expire AS {sqlc_query("notify", "DeleteExpiredNotifications")}
EXECUTE inbox_expire(now() - interval '1 day');
SELECT 'inbox:expired-row|' || count(*) FROM notification
WHERE id = {first_id + 2} AND is_deleted = true;
SELECT 'inbox:recent-live|' || count(*) FROM notification
WHERE id BETWEEN {first_id} AND {first_id + 5} AND is_deleted = false;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
{count("expired")}
EXECUTE inbox_read_all({receiver});
SELECT 'inbox:read-all-row|' || count(*) FROM notification
WHERE id = {first_id + 3} AND is_read AND is_deleted = false;
{count("read-all")}
{count("peer", peer_receiver)}
SET LOCAL app.tenant_id = '{foreign_tenant}';
{count("foreign", receiver + 2)}
ROLLBACK;
""").splitlines()
    observed = [line for line in output if line.startswith("inbox:")]
    require(observed == [
        "inbox:default-unread|1",
        "inbox:source-first|1", "inbox:source-replay|1",
        "inbox:initial|4", "inbox:read-row|1", "inbox:read-one|3",
        "inbox:deleted-row|1", "inbox:deleted|2", "inbox:expired-row|1",
        "inbox:recent-live|4", "inbox:expired|1",
        "inbox:read-all-row|1", "inbox:read-all|0", "inbox:peer|1", "inbox:foreign|1",
    ], f"M10 unexpected inbox mutations or unread counts: {observed}")


def verify_announcement_visibility(sql):
    first_id = 9223000000000000001
    publisher = 9223000000000000101
    # This verifier runs only in the disposable bootstrap database; rollback
    # restores the acceptance rows after each independent role scenario.
    fixtures = f"""
BEGIN;
DELETE FROM announcement_read;
DELETE FROM system_announcement;
INSERT INTO tenant (id, code, name, type, status, deploy_mode)
SELECT 9223000000000000201, 'ci-announcement-foreign', 'CI foreign announcements', type, status, deploy_mode
FROM tenant WHERE id = {SCHOOL_ID};
INSERT INTO account (id, tenant_id, phone_enc, phone_hash, name, base_identity, status)
VALUES ({publisher}, {SCHOOL_ID}, decode('00', 'hex'), decode(repeat('14', 32), 'hex'), 'CI publisher', 2, 1),
       ({publisher + 1}, {SCHOOL_ID}, decode('01', 'hex'), decode(repeat('15', 32), 'hex'), 'CI target', 2, 1);
INSERT INTO system_announcement (id, tenant_id, title, content, target_roles, publisher_id, expire_at)
VALUES ({first_id}, {SCHOOL_ID}, 'CI targeted', 'body', ARRAY[3]::smallint[], {publisher}, NULL),
       ({first_id + 1}, {SCHOOL_ID}, 'CI expired', 'body', ARRAY[3]::smallint[], {publisher}, now() - interval '1 second'),
       ({first_id + 2}, 9223000000000000201, 'CI foreign', 'body', ARRAY[3]::smallint[], {publisher}, NULL);
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
"""
    cases = (
        ("publisher outside target role", publisher, 2, first_id, True),
        ("target role", publisher + 1, 3, first_id, True),
        ("unrelated account", publisher + 2, 4, first_id, False),
        ("expired publisher", publisher, 2, first_id + 1, False),
        ("foreign publisher", publisher, 3, first_id + 2, False),
    )
    for label, account, role, announcement, visible in cases:
        def query(name):
            source = sqlc_query("notify", name).removesuffix(";")
            replacements = {
                "sqlc.arg(role_numbers)": f"ARRAY[{role}]",
                "sqlc.arg(account_id)": str(account),
                "sqlc.arg(page_limit)": "100", "sqlc.arg(page_offset)": "0",
                "$1": SCHOOL_ID, "$2": str(account), "$3": str(announcement),
            }
            for token, value in replacements.items():
                source = source.replace(token, value)
            return source

        # All four production reads must agree under the real application role.
        checks = []
        for name in ("ListAnnouncements", "GetVisibleAnnouncement"):
            checks.append(f"SELECT '{name}:' || EXISTS(SELECT 1 FROM ({query(name)}) AS visible WHERE id = {announcement});")
        count = query("CountAnnouncements")
        facet = query("CountVisibleAnnouncementFacets")
        checks.append(f"SELECT 'count:' || count FROM ({count}) AS total;")
        checks.append(f"SELECT 'facet:' || COALESCE(sum(count),0) FROM ({facet}) AS facets;")
        if visible:
            mark = (sqlc_query("notify", "MarkAnnouncementRead")
                    .replace("$1", SCHOOL_ID).replace("$2", str(announcement)).replace("$3", str(account)))
            checks.extend((mark, mark,
                           f"SELECT 'read-count:' || count(*) FROM announcement_read WHERE announcement_id={announcement} AND account_id={account};",
                           f"SELECT 'read-state:' || is_read FROM ({query('GetVisibleAnnouncement')}) AS visible;",
                           f"SELECT 'list-read-state:' || is_read FROM ({query('ListAnnouncements')}) AS visible WHERE id={announcement};",
                           f"SELECT 'read-facet:' || COALESCE(sum(count) FILTER (WHERE is_read),0) FROM ({facet}) AS facets;"))
        output = sql(fixtures + "\n".join(checks) + "\nROLLBACK;").splitlines()
        expected = "true" if visible else "false"
        require(f"ListAnnouncements:{expected}" in output and f"GetVisibleAnnouncement:{expected}" in output,
                f"M10 {label}: list and read authorization must agree")
        if visible:
            require("read-count:1" in output and "read-state:true" in output
                    and "list-read-state:true" in output and "read-facet:1" in output,
                    f"M10 {label}: marking twice must persist one read state visible to the same caller")
        # The list as a whole always contains exactly the one live in-scope
        # fixture for publisher/target role, regardless of which ID was probed.
        total = 1 if account == publisher or role == 3 else 0
        require(f"count:{total}" in output and f"facet:{total}" in output,
                f"M10 {label}: total and facets must use the list visibility boundary")
    print("M10 publisher/role/expiry/tenant announcement visibility passed", flush=True)


def verify_submission_read(sql):
    submission_id = int(sql(f"SET app.tenant_id = '{SCHOOL_ID}'; "
                            "SELECT id FROM submission ORDER BY id LIMIT 1", application=True).splitlines()[-1])

    def read_only(name, *, error=None):
        return sql(f"BEGIN READ ONLY; SET LOCAL app.tenant_id = '{SCHOOL_ID}'; "
                   f"PREPARE submission_lookup (bigint, bigint) AS {sqlc_query('teaching', name)} "
                   f"EXECUTE submission_lookup({SCHOOL_ID}, {submission_id}); ROLLBACK;",
                   application=True, error=error)

    rows = read_only("ReadSubmission").splitlines()
    require(any(row.startswith(f"{submission_id}|{SCHOOL_ID}|") for row in rows),
            "submission feedback must return the committed row in a read-only transaction")
    read_only("GetSubmission", error="cannot execute SELECT FOR UPDATE in a read-only transaction")


def verify_contest_submission_reads(sql):
    member_tenant, member, nonmember = 91, 92, 93
    history, contest, problem, team, task = map(int, sql(
        f"SELECT id, contest_id, problem_seq, team_id, judge_task_id FROM solve_submission "
        f"WHERE tenant_id = {SCHOOL_ID}"
    ).split("|"))
    latest, latest_task = history + 1, task + 1
    sql(f"""
BEGIN;
INSERT INTO tenant (id, code, name, type, status, deploy_mode)
SELECT {member_tenant}, 'ci-contest-member', 'CI contest member', type, status, deploy_mode
FROM tenant WHERE id = {SCHOOL_ID};
INSERT INTO account (id, tenant_id, phone_enc, phone_hash, name, base_identity, status)
VALUES ({member}, {member_tenant}, decode('00', 'hex'), decode(repeat('16', 32), 'hex'), 'CI member', 1, 2),
       ({nonmember}, {member_tenant}, decode('00', 'hex'), decode(repeat('17', 32), 'hex'), 'CI nonmember', 1, 2);
INSERT INTO team_member (tenant_id, team_id, account_id, member_tenant_id)
VALUES ({SCHOOL_ID}, {team}, {member}, {member_tenant});
INSERT INTO judge_task (id, tenant_id, judger_id, source_ref, source_owner_id, source_course_id,
                        source_scope, submitter_tenant_id, submitter_id, problem_ref, status)
SELECT {latest_task}, tenant_id, judger_id, ('contest:' || extract(year FROM (SELECT submitted_at FROM solve_submission WHERE id={history}) AT TIME ZONE 'UTC')::int || ':submission:{latest}'), source_owner_id, source_course_id,
       source_scope, {member_tenant}, {member}, problem_ref, 1
FROM judge_task WHERE id = {task};
INSERT INTO solve_submission (id, tenant_id, contest_id, problem_seq, team_id, submitter_tenant_id,
                              submitter_id, judge_task_id, judge_status, submitted_at)
SELECT {latest}, tenant_id, contest_id, problem_seq, team_id, {member_tenant}, {member}, '{latest_task}', 2, submitted_at
FROM solve_submission WHERE id = {history};
COMMIT;
""")

    def lookup(name, tenant, *params, maintenance=False):
        scope = ("SET LOCAL ROLE chaimir_maintenance_contest;" if maintenance
                 else f"SET LOCAL app.tenant_id = '{tenant}';")
        bindings = ", ".join("bigint" for _ in params)
        values = ", ".join(map(str, params))
        query = sqlc_query("contest", name)
        rows = sql(f"BEGIN READ ONLY; {scope} PREPARE contest_lookup ({bindings}) AS {query} "
                   f"EXECUTE contest_lookup({values}); ROLLBACK;", application=not maintenance)
        return [row.split("|")[0] for row in rows.splitlines() if row.split("|")[0].isdigit()]

    try:
        require(lookup("FindSolveSubmissionTenant", None, history, maintenance=True) == [SCHOOL_ID],
                "M8 locator must locate the organizer tenant for the requested attempt")
        require(lookup("GetSolveSubmission", SCHOOL_ID, SCHOOL_ID, history) == [str(history)],
                "M8 history must read the requested attempt, not the newest one")
        require(lookup("GetLatestSolveSubmission", SCHOOL_ID, SCHOOL_ID, contest, problem, team) == [str(latest)],
                "M8 latest must pick the newer ID when submission timestamps tie")
        require(lookup("GetSolveSubmission", member_tenant, SCHOOL_ID, history) == [],
                "member tenant RLS must not expose organizer submissions directly")
        require(lookup("GetTeamForAccount", SCHOOL_ID, SCHOOL_ID, contest, member_tenant, member) == [str(team)]
                and lookup("GetTeamForAccount", SCHOOL_ID, SCHOOL_ID, contest, SCHOOL_ID, member) == [],
                "M8 team lookup must distinguish member tenant from organizer tenant")
        require(lookup("GetTeamForAccount", SCHOOL_ID, SCHOOL_ID, contest, member_tenant, nonmember) == [],
                "another account in the member tenant must not inherit the team")
    finally:
        sql(f"""
DELETE FROM solve_submission WHERE tenant_id = {SCHOOL_ID} AND id = {latest};
DELETE FROM team_member WHERE tenant_id = {SCHOOL_ID} AND team_id = {team} AND member_tenant_id = {member_tenant} AND account_id = {member};
DELETE FROM judge_task WHERE tenant_id = {SCHOOL_ID} AND id = {latest_task};
DELETE FROM account WHERE tenant_id = {member_tenant} AND id IN ({member}, {nonmember});
DELETE FROM tenant WHERE id = {member_tenant} AND code = 'ci-contest-member';
""")


def verify_contest_archive_waits_for_judgement(sql):
    contest, submission, judge_task_id = map(int, sql(
        f"SELECT contest_id, id, judge_task_id FROM solve_submission WHERE tenant_id = {SCHOOL_ID} ORDER BY id LIMIT 1"
    ).splitlines()[-1].split("|"))
    manual = sqlc_query("contest", "ClaimManualArchiveContest").removesuffix(";")
    manual = (manual.replace("sqlc.arg(tenant_id)", str(SCHOOL_ID))
              .replace("sqlc.arg(contest_id)", str(contest))
              .replace("sqlc.arg(stale_before)", "now()")
              .replace("sqlc.arg(lease_until)", "(now() + interval '5 minutes')")
              .replace("sqlc.arg(lease_token)", "'ci-archive-lease'"))
    complete = sqlc_query("contest", "CompleteAutoArchiveContest").removesuffix(";")
    complete = (complete.replace("sqlc.arg(tenant_id)", str(SCHOOL_ID))
                .replace("sqlc.arg(contest_id)", str(contest))
                .replace("sqlc.arg(lease_token)", "'ci-archive-lease'"))
    complete += " RETURNING t.id"
    mark_for_rejudge = sqlc_query("contest", "MarkSolveSubmissionPendingForRejudge").removesuffix(";")
    mark_for_rejudge = (mark_for_rejudge.replace("sqlc.arg(tenant_id)", str(SCHOOL_ID))
                        .replace("sqlc.arg(submission_id)", str(submission))
                        .replace("sqlc.arg(judge_task_id)", str(judge_task_id)))
    rows = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
UPDATE contest SET status = 5, archive_lease_token = '', archive_lease_until = NULL
WHERE tenant_id = {SCHOOL_ID} AND id = {contest};
UPDATE battle_match SET status = CASE WHEN status IN (1,2) THEN 4 ELSE status END, finished_at = COALESCE(finished_at,now()), finalized_at = COALESCE(finalized_at, now()), lease_token = ''
WHERE tenant_id = {SCHOOL_ID} AND contest_id = {contest};
WITH reset AS ({mark_for_rejudge}) SELECT 'rejudge-reset:' || count(*) FROM reset;
SELECT 'rejudge-result:' || passed || ':' || score FROM solve_submission WHERE tenant_id = {SCHOOL_ID} AND id = {submission};
WITH claim AS ({manual}) SELECT 'manual-pending:' || count(*) FROM claim;
UPDATE contest SET archive_lease_token = 'ci-archive-lease', archive_lease_until = now() + interval '5 minutes'
WHERE tenant_id = {SCHOOL_ID} AND id = {contest};
WITH completion AS ({complete}) SELECT 'complete-pending:' || count(*) FROM completion;
UPDATE solve_submission SET judge_status = 2 WHERE tenant_id = {SCHOOL_ID} AND id = {submission};
WITH completion AS ({complete}) SELECT 'complete-settled:' || count(*) FROM completion;
UPDATE contest SET status = 5, archive_lease_token = '', archive_lease_until = NULL
WHERE tenant_id = {SCHOOL_ID} AND id = {contest};
UPDATE solve_submission SET judge_status = 1 WHERE tenant_id = {SCHOOL_ID} AND id = {submission};
WITH claim AS ({manual}) SELECT 'manual-pending-retry:' || count(*) FROM claim;
UPDATE solve_submission SET judge_status = 3 WHERE tenant_id = {SCHOOL_ID} AND id = {submission};
WITH claim AS ({manual}) SELECT 'manual-terminal:' || count(*) FROM claim;
ROLLBACK;
""", application=True).splitlines()
    require("manual-pending:0" in rows and "complete-pending:0" in rows,
            "M8 manual and automatic archive must wait for pending solve judgement")
    require("rejudge-reset:1" in rows and "rejudge-result:false:0" in rows,
            f"M8 bound rejudge must restore pending state and withdraw the prior solve score: {rows!r}")
    require("complete-settled:1" in rows and "manual-terminal:1" in rows,
            "M8 manual and automatic archive must proceed after solve judgement reaches a terminal state")
    print("M8 bound rejudge resets score and pending judgement blocks manual and automatic archive", flush=True)


def verify_contest_safety_notifications(sql, connection):
    contest = sql(f"SELECT id FROM contest WHERE tenant_id = {SCHOOL_ID} ORDER BY id LIMIT 1")
    recipient_tenant = sql(f"SELECT id FROM tenant WHERE id <> {SCHOOL_ID} ORDER BY id LIMIT 1") or SCHOOL_ID
    event_id = "ci-safety-notice"

    def query(name, **arguments):
        source = sqlc_query("contest", name).removesuffix(";")
        values = {"tenant_id": SCHOOL_ID, "contest_id": contest, "event_id": f"'{event_id}'",
                  "max_attempts": "3", "now_at": "clock_timestamp()", **arguments}
        for name, expression in values.items():
            source = source.replace(f"sqlc.arg({name})", str(expression))
        require("sqlc.arg(" not in source, "safety notification probe left unbound parameters")
        return source

    def notice(kind, audience, tenant_id):
        payload = json.dumps({"request_id": f"contest:2026:safety:{event_id}_{kind}_{audience}",
                              "tenant_id": int(tenant_id), "trace_id": "ci-safety",
                              "type": "contest.safety_paused" if kind == 1 else "contest.safety_resumed",
                              "receivers": [7], "params": {"contest": "fixture"}, "link": "/teacher/contests/17"})
        return query("CreateContestSafetyNotification", notice_kind=kind,
                     recipient_tenant_id=tenant_id, audience=audience, payload="'" + payload + "'") + ";"

    incident = query("RecordContestSafetyIncident", sandbox_id="1",
                     source_ref="'contest:2026:problem:17'", scope_ref="'contest:2026:problem:17'", occurred_at="now()")
    pause = query("PauseContestForSandboxSecurityRevoke", paused_at="now()",
                  source_ref="'contest:2026:problem:17'", scope_ref="'contest:2026:problem:17'")
    pending = query("ListPendingContestSafetyNotifications", page_limit="100")
    head = (f"WITH pending AS ({pending}) SELECT 'heads:' || COALESCE("
            "string_agg(n.notice_kind::text || '/' || n.audience, ',' ORDER BY n.audience), '') "
            "FROM pending JOIN contest_safety_notification n USING (id);")
    retry = query("RetryFailedContestSafetyNotifications") + " RETURNING id"
    first = (f"(SELECT id FROM contest_safety_notification WHERE tenant_id = {SCHOOL_ID} "
             f"AND event_id = '{event_id}' AND notice_kind = 1 AND audience = 1)")
    complete = query("CompleteContestSafetyNotificationAttempt", id=first, published="true",
                     last_error="''", next_attempt_at="clock_timestamp()")
    locked = query("LockPendingContestSafetyNotification", id=first)
    insert = "\n".join((notice(1, 1, SCHOOL_ID), notice(2, 1, SCHOOL_ID),
                         notice(1, 2, recipient_tenant), notice(2, 2, recipient_tenant)))
    rows = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
UPDATE contest SET status = 3 WHERE tenant_id = {SCHOOL_ID} AND id = {contest};
SAVEPOINT safety_decision;
{incident};
WITH paused AS ({pause}) SELECT 'paused:' || count(*) FROM paused;
{notice(1, 1, SCHOOL_ID)}
ROLLBACK TO safety_decision;
SELECT 'atomic:' || (safety_pause_started_at IS NULL)::text || ':' || (SELECT count(*) FROM contest_safety_incident) || ':' || (SELECT count(*) FROM contest_safety_notification)
FROM contest WHERE tenant_id = {SCHOOL_ID} AND id = {contest};
{incident};
{insert}
{head}
UPDATE contest_safety_notification SET attempt_count = 3, last_error = 'broker unavailable' WHERE id = {first};
{head}
WITH owned AS ({locked}) SELECT 'exhausted-claim:' || count(*) FROM owned;
WITH changed AS ({retry}) SELECT 'requeued:' || count(*) FROM changed;
SELECT 'stable:' || (payload->>'request_id') || ':' || last_error || ':' || attempt_count FROM contest_safety_notification WHERE id = {first};
{head}
{complete};
{head}
SET LOCAL app.tenant_id = '1';
SELECT 'foreign-read:' || count(*) FROM contest_safety_notification;
WITH changed AS ({retry}) SELECT 'foreign-retry:' || count(*) FROM changed;
DO $probe$ BEGIN
    BEGIN
        {notice(1, 1, SCHOOL_ID)}
        RAISE EXCEPTION 'cross-tenant safety notification insert was allowed';
    EXCEPTION WHEN insufficient_privilege THEN NULL; END;
END $probe$;
ROLLBACK;
""", application=True).splitlines()
    require("paused:1" in rows and "atomic:true:0:0" in rows,
            f"safety rollback must withdraw the pause, incident and request together: {rows!r}")
    heads = [row for row in rows if row.startswith("heads:")]
    require(heads == ["heads:1/1,1/2", "heads:1/2", "heads:1/1,1/2", "heads:2/1,1/2"],
            f"safety notifications must stop at exhaustion and preserve audience order: {heads!r}")
    require("exhausted-claim:0" in rows and "requeued:1" in rows
            and f"stable:contest:2026:safety:{event_id}_1_1:broker unavailable:0" in rows,
            "manual retry must reset only exhausted requests and retain payload and error evidence")
    require("foreign-read:0" in rows and "foreign-retry:0" in rows,
            "safety notification RLS must retain organizer ownership across recipient schools")

    # Committed requests let two actual application connections contend for delivery ownership.
    sql(f"BEGIN; SET LOCAL app.tenant_id = '{SCHOOL_ID}'; {incident}; {insert} COMMIT;", application=True)
    first_id = sql(f"SET app.tenant_id = '{SCHOOL_ID}'; SELECT {first};", application=True).splitlines()[-1]
    locked = query("LockPendingContestSafetyNotification", id=first_id)
    command, env = connection
    try:
        with ThreadPoolExecutor(max_workers=1) as executor, subprocess.Popen(
            [*command, "-q"], env=env, text=True, encoding="utf-8", stdin=subprocess.PIPE,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        ) as locker:
            try:
                locker.stdin.write(f"BEGIN; SET LOCAL app.tenant_id = '{SCHOOL_ID}';\n"
                                   f"SELECT id FROM contest_safety_notification WHERE id = {first_id} FOR UPDATE;\n")
                locker.stdin.flush()
                require(executor.submit(locker.stdout.readline).result(timeout=10).strip() == str(first_id),
                        "safety delivery owner must acquire its row lock")
                competing = sql(f"BEGIN; SET LOCAL app.tenant_id = '{SCHOOL_ID}'; SET LOCAL lock_timeout = '2s'; "
                                f"WITH owned AS ({locked}) SELECT count(*) FROM owned; ROLLBACK;", application=True)
                require(competing.splitlines()[-2] == "0", "another worker must skip the owned request")
                locker.stdin.write("ROLLBACK;\n")
                locker.stdin.close()
                require(locker.wait(timeout=5) == 0, "safety delivery lock session must exit cleanly")
            finally:
                if locker.poll() is None:
                    locker.kill()
                    locker.wait(timeout=5)
        unlocked = sql(f"BEGIN; SET LOCAL app.tenant_id = '{SCHOOL_ID}'; "
                       f"WITH owned AS ({locked}) SELECT count(*) FROM owned; ROLLBACK;", application=True)
        require(unlocked.splitlines()[-2] == "1", "uncommitted delivery must remain available after owner exits")
    finally:
        sql(f"BEGIN; SET LOCAL app.tenant_id = '{SCHOOL_ID}'; "
            f"DELETE FROM contest_safety_notification WHERE event_id = '{event_id}'; "
            f"DELETE FROM contest_safety_incident WHERE event_id = '{event_id}'; COMMIT;", application=True)
    print("M8 safety outbox atomicity, RLS, exhaustion, ordered retry and competing delivery locks passed", flush=True)


def verify_contest_safety_battle_recovery(sql, connection):
    seed, contest, problem, entry_a, entry_b, sandbox_id, judge_task_id = map(int, sql(
        f"SELECT id, contest_id, problem_seq, entry_a_id, entry_b_id, sandbox_id, judge_task_id FROM battle_match "
        f"WHERE tenant_id = {SCHOOL_ID} ORDER BY id LIMIT 1"
    ).split("|"))
    base = 910000000000009500

    def query(name, *positional, **arguments):
        source = sqlc_query("contest", name).removesuffix(";")
        for i, expression in reversed(list(enumerate(positional, 1))):
            source = source.replace(f"${i}", str(expression))
        values = {"tenant_id": SCHOOL_ID, "contest_id": contest, "page_limit": 20,
                  "max_attempts": 3, "stale_before": "clock_timestamp()",
                  "lease_until": "(clock_timestamp() + interval '5 minutes')",
                  "lease_token": "'ci-battle-worker'", **arguments}
        for name, expression in values.items():
            source = source.replace(f"sqlc.arg({name})", str(expression))
        require("sqlc.arg(" not in source and "$" not in source, "unbound battle recovery parameter")
        return source

    def fixture(i, status):
        return f"""INSERT INTO battle_match
(id, tenant_id, contest_id, problem_seq, entry_a_id, entry_b_id,
 status, sandbox_id, judge_task_id, attempt_count, lease_token, lease_until, result, rating_a_before, rating_b_before, rating_delta, k_factor, finished_at)
VALUES ({base+i}, {SCHOOL_ID}, {contest}, {problem}, {entry_a}, {entry_b}, {status},
 {sandbox_id}, NULL, 3, 'ci-start', now() - interval '1 minute', {'1,1200,1200,16,32' if status == 3 else 'NULL,NULL,NULL,NULL,NULL'}, {'now()' if status in (3,4,5) else 'NULL'});"""

    def count(label, statement, predicate="true"):
        return f"WITH changed AS ({statement}) SELECT '{label}:' || count(*) FROM changed WHERE {predicate};"

    unfinished = query("ListUnfinishedBattleMatchesForReplay")
    replacements = []
    for i in range(1, 4):
        supersede = query("SupersedeBattleMatchForReplay", match_id=base+i) + " RETURNING id"
        replacement = query("CreateReplayedBattleMatch", id=base+100+i, problem_seq=problem,
                            entry_a_id=entry_a, entry_b_id=entry_b,
                            matched_at="clock_timestamp()")
        replacements.extend((count("superseded", supersede), count("replacement", replacement)))
    replace = "\n".join(replacements)
    clear = query("ResumeContestAfterSafetyPause", compensated_seconds=0, resumed_at="clock_timestamp()")
    claim = query("ClaimPendingBattleMatchesAcrossTenants")
    exhaust = query("ExhaustUnstartedBattleMatches")
    reconcile = query("ListBattleMatchesToReconcile", after_id=base, matched_before="clock_timestamp()")
    manual = query("ClaimManualArchiveContest")
    automatic = query("ClaimAutoArchiveContestsAcrossTenants")
    complete_archive = query("CompleteAutoArchiveContest") + " RETURNING t.id"
    pause = query("PauseContestForSandboxSecurityRevoke", event_id="'ci-battle-safety'",
                  paused_at="clock_timestamp()",
                  source_ref="'contest:2026:battle:ci-safety-1'", scope_ref="'contest:2026:battle:ci-safety-1'")
    cleanup = []
    for i in range(1, 4):
        acquire = query("ClaimBattleMatchFinalization", SCHOOL_ID, base+i) + " RETURNING id"
        complete = query("CompleteBattleMatchFinalization", SCHOOL_ID, base+i, "'ci-battle-worker'") + " RETURNING t.id"
        cleanup.extend((count("cleanup-claim", acquire), count("cleanup-complete", complete)))
    command, env = connection
    rows = run(*command, env=env, input_text=f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
UPDATE battle_match SET finalized_at = now() WHERE tenant_id = {SCHOOL_ID} AND contest_id = {contest};
UPDATE contest SET status = 3, safety_pause_started_at = now() - interval '1 minute',
 safety_pause_event_id = 'ci-battle-safety'
WHERE tenant_id = {SCHOOL_ID} AND id = {contest};
{''.join(fixture(i, status) for i, status in enumerate((1, 2, 2, 3, 4), 1))}
UPDATE battle_match SET judge_task_id = {judge_task_id} WHERE id = {base+3};
{count('paused-claim', claim, f'contest_id = {contest}')}
{count('paused-exhaust', exhaust, f'contest_id = {contest}')}
{count('unfinished', unfinished)}
SAVEPOINT recovery;
{replace}
ROLLBACK TO recovery;
SELECT 'rollback:' || count(*) || ':' || count(*) FILTER (WHERE status IN (1, 2))
FROM battle_match WHERE id BETWEEN {base+1} AND {base+103};
{replace}
{count('resumed', clear)}
SELECT 'old-evidence:' || count(*) FROM battle_match WHERE id BETWEEN {base+1} AND {base+3}
 AND status = 5 AND lease_token = '' AND lease_until IS NULL AND finalized_at IS NULL
 AND sandbox_id = {sandbox_id} AND attempt_count = 3;
SELECT 'new-budget:' || count(*) FROM battle_match WHERE id BETWEEN {base+101} AND {base+103}
 AND status = 1 AND sandbox_id IS NULL AND judge_task_id IS NULL AND attempt_count = 0;
SELECT 'terminal-results:' || string_agg(status::text, ',' ORDER BY id) FROM battle_match WHERE id IN ({base+4}, {base+5});
{count('replayed-cleanup', reconcile, 'status = 5')}
{count('replacement-claim', claim, f'contest_id = {contest}')}
UPDATE battle_match SET status = CASE WHEN status=3 THEN 3 ELSE 4 END, finished_at=COALESCE(finished_at,clock_timestamp()), finalized_at = clock_timestamp() WHERE id BETWEEN {base+4} AND {base+103};
UPDATE contest SET status = 5, archive_lease_token = '', archive_lease_until = NULL WHERE id = {contest};
{count('manual-before-cleanup', manual)}
{count('auto-before-cleanup', automatic, f'id = {contest}')}
UPDATE contest SET archive_lease_token = 'ci-battle-worker', archive_lease_until = now() + interval '5 minutes' WHERE id = {contest};
{count('complete-before-cleanup', complete_archive)}
{' '.join(cleanup)}
UPDATE contest SET archive_lease_token = '', archive_lease_until = NULL WHERE id = {contest};
{pause};
{count('auto-paused-after-cleanup', automatic, f'id = {contest}')}
{clear};
UPDATE contest SET status = 5 WHERE id = {contest};
SAVEPOINT archive;
{count('manual-after-cleanup', manual)}
ROLLBACK TO archive;
{count('auto-after-cleanup', automatic, f'id = {contest}')}
{count('complete-after-cleanup', complete_archive)}
ROLLBACK;
""").splitlines()
    expected = ["paused-claim:0", "paused-exhaust:0", "unfinished:3", "rollback:5:3",
                "resumed:1", "old-evidence:3", "new-budget:3", "terminal-results:3,4",
                "replayed-cleanup:3", "replacement-claim:3", "manual-before-cleanup:0",
                "auto-before-cleanup:0", "complete-before-cleanup:0",
                "auto-paused-after-cleanup:0", "manual-after-cleanup:1",
                "auto-after-cleanup:1", "complete-after-cleanup:1"]
    require(all(value in rows for value in expected) and rows.count("cleanup-complete:1") == 3,
            f"battle recovery must retain evidence and defer archive until old cleanup: {rows!r}")

    # These workers must see a pause committed while they wait on the contest parent.
    original = sql(f"SELECT row_to_json(c) FROM contest c WHERE id = {contest}").replace("'", "''")
    workers = {
        "claim": claim, "exhaust": exhaust,
        "renew": query("RenewBattleMatchStartLease", SCHOOL_ID, base+1, "'ci-start'") + " RETURNING m.id",
        "bind": query("StartBattleMatch", SCHOOL_ID, base+1, "'910000000000009999'", "'910000000000009998'", "'ci-start'"),
        "fail": query("FailBattleMatchStart", SCHOOL_ID, base+1, "'ci-start'"),
    }
    command, env = connection
    try:
        sql(f"BEGIN; SET LOCAL app.tenant_id = '{SCHOOL_ID}'; {fixture(1, 2)} COMMIT;", application=True)
        for name, worker in workers.items():
            lease = "now() - interval '1 minute'" if name in ("claim", "exhaust") else "now() + interval '5 minutes'"
            sql(f"BEGIN; SET LOCAL app.tenant_id = '{SCHOOL_ID}'; UPDATE contest SET status = 3 WHERE id = {contest}; "
                f"{clear}; UPDATE battle_match SET lease_token = 'ci-start', lease_until = {lease}, "
                f"attempt_count = {3 if name == 'exhaust' else 0} WHERE id = {base+1}; COMMIT;", application=True)
            with ThreadPoolExecutor(max_workers=1) as executor, subprocess.Popen(
                [*command, "-q"], env=env, text=True, encoding="utf-8", stdin=subprocess.PIPE,
                stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
            ) as pauser:
                try:
                    pauser.stdin.write(f"BEGIN; SET LOCAL app.tenant_id = '{SCHOOL_ID}'; SET LOCAL lock_timeout = '5s'; WITH paused AS ({pause}) SELECT id FROM paused;\n")
                    pauser.stdin.flush()
                    require(executor.submit(pauser.stdout.readline).result(timeout=30).strip() == str(contest),
                            "the pauser must own the contest parent row")
                    pending = executor.submit(sql, f"BEGIN; SET LOCAL app.tenant_id = '{SCHOOL_ID}'; "
                                              f"SET LOCAL statement_timeout = '5s'; {count(name, worker)} COMMIT;", application=True)
                    if name in ("claim", "exhaust"):
                        require(f"{name}:0" in pending.result(timeout=3).splitlines(),
                                f"{name} must skip the locked contest")
                    else:
                        try:
                            pending.result(timeout=0.3)
                        except TimeoutError:
                            pass
                        else:
                            raise RuntimeError(f"{name} bypassed the contest parent lock")
                    pauser.stdin.write("COMMIT;\n")
                    pauser.stdin.close()
                    require(pauser.wait(timeout=5) == 0, "safety pause must commit")
                    require(f"{name}:0" in pending.result(timeout=7).splitlines(),
                            f"{name} must reject the newly committed pause")
                finally:
                    if pauser.poll() is None:
                        pauser.kill()
                        pauser.wait(timeout=5)
            require(sql(f"SELECT status, lease_token, judge_task_id IS NULL FROM battle_match WHERE id = {base+1}") == "2|ci-start|t",
                    f"{name} changed paused execution or consumed its lease")
    finally:
        sql(f"BEGIN; SET LOCAL app.tenant_id = '{SCHOOL_ID}'; DELETE FROM battle_match WHERE id = {base+1}; "
            f"UPDATE contest c SET status = old.status, "
            "safety_pause_started_at = old.safety_pause_started_at, safety_pause_event_id = old.safety_pause_event_id, "
            "updated_at = old.updated_at "
            f"FROM json_populate_record(NULL::contest, '{original}'::json) old WHERE c.id = {contest}; COMMIT;", application=True)
    print("M8 battle recovery rollback, fresh attempts, cleanup archive barriers and concurrent pause guards passed", flush=True)


def verify_contest_safety_resolution_time(sql, connection):
    contest = sql(f"SELECT id FROM contest WHERE tenant_id = {SCHOOL_ID} ORDER BY id LIMIT 1")
    resumed_at = "timestamptz '2026-12-07 12:00:00+00'"
    resume = (sqlc_query("contest", "ResumeContestAfterSafetyPause").removesuffix(";")
              .replace("sqlc.arg(tenant_id)", SCHOOL_ID).replace("sqlc.arg(contest_id)", contest)
              .replace("sqlc.arg(resumed_at)", resumed_at))
    cases = (("late-running", 5, 0, -300, 600, 3), ("late-frozen", 5, 10, -300, 600, 4),
             ("freeze-boundary", 3, 10, 0, 600, 4), ("running", 4, 10, 1, 600, 3),
             ("end-boundary", 3, 10, -600, 600, 5), ("still-ended", 5, 10, -900, 600, 5),
             ("archived", 6, 0, -300, 600, None), ("replay-ended", 3, 0, -1, 0, 5),
             ("replay-freeze-boundary", 3, 10, 600, 0, 4), ("replay-running", 4, 10, 601, 0, 3),
             ("replay-archived", 6, 0, 10, 0, None))
    statements = [f"BEGIN; SET LOCAL app.tenant_id = '{SCHOOL_ID}';"]
    for name, old_status, freeze_minutes, remaining, seconds, _ in cases:
        resolution = resume.replace("sqlc.arg(compensated_seconds)", str(seconds))
        statements.append(f"""
UPDATE contest SET status = {old_status}, freeze_minutes = {freeze_minutes},
    signup_start = {resumed_at} - interval '1 day', signup_end = {resumed_at} - interval '2 hours',
    start_at = {resumed_at} - interval '1 hour', end_at = {resumed_at} + {remaining} * interval '1 second',
    safety_pause_started_at = {resumed_at} - interval '10 minutes',
    safety_pause_event_id = 'ci-compensate'
WHERE tenant_id = {SCHOOL_ID} AND id = {contest};
WITH resolved AS ({resolution})
SELECT '{name}:' || status || ':' || extract(epoch FROM end_at - {resumed_at})::int || ':' ||
       (safety_pause_started_at IS NULL AND safety_pause_event_id = '')::text FROM resolved;
WITH repeated AS ({resolution}) SELECT 'repeat:{name}:' || count(*) FROM repeated;
""")
    statements.append("ROLLBACK;")
    command, env = connection
    rows = run(*command, env=env, input_text="\n".join(statements)).splitlines()
    for name, _, _, remaining, seconds, status in cases:
        require(f"repeat:{name}:0" in rows, "safety resolution must not extend twice or resume an archived contest")
        if status is None:
            require(not any(row.startswith(name + ":") for row in rows), "archived contest must reject resolution")
        else:
            require(f"{name}:{status}:{remaining + seconds}:true" in rows,
                    f"resolution must recalculate the full time state for {name}: {rows!r}")
    print("M8 compensation and replay time states, freeze/end boundaries and repeated resolution passed", flush=True)


def verify_checkpoint_binding_order(sql):
    fixture = sql(f"SET app.tenant_id = '{SCHOOL_ID}'; "
                  "SELECT instance_id, quote_literal(checkpoint_id), max(submission_id) OVER (), "
                  "(SELECT min(judge_task_id) FROM checkpoint_result WHERE tenant_id = " + SCHOOL_ID +
                  " AND judge_task_id IS NOT NULL), (SELECT max(judge_task_id) FROM checkpoint_result WHERE tenant_id = " + SCHOOL_ID +
                  " AND judge_task_id IS NOT NULL) "
                  "FROM checkpoint_result ORDER BY submission_id LIMIT 1", application=True)
    instance, checkpoint, highest, old_task, new_task = fixture.splitlines()[-1].split("|")
    require(old_task.isdecimal() and new_task.isdecimal() and old_task != new_task,
            "checkpoint binding race probe requires two persisted judge task identities")
    old, new = int(highest) + 1, int(highest) + 2
    query = sqlc_query("experiment", "UpsertCheckpointResult")
    rows = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
PREPARE bind_checkpoint AS {query}
EXECUTE bind_checkpoint({new}, {SCHOOL_ID}, {instance}, {checkpoint}, {new_task}, false, '0', NULL, '{{"step": 2}}');
EXECUTE bind_checkpoint({old}, {SCHOOL_ID}, {instance}, {checkpoint}, {old_task}, false, '0', NULL, '{{"step": 1}}');
EXECUTE bind_checkpoint({new}, {SCHOOL_ID}, {instance}, {checkpoint}, {new_task}, true, '5', 'result', '{{"step": 2}}');
SELECT submission_id, judge_task_id, passed, score, detail_ref, binding_output->>'step' FROM checkpoint_result
WHERE tenant_id = {SCHOOL_ID} AND instance_id = {instance} AND checkpoint_id = {checkpoint};
ROLLBACK;
""", application=True).splitlines()
    current_prefix = f"{new}|{SCHOOL_ID}|{instance}|"
    stale_prefix = f"{old}|{SCHOOL_ID}|{instance}|"
    require(sum(row.startswith(current_prefix) for row in rows) == 2,
            "checkpoint must accept the newer binding and its result")
    require(not any(row.startswith(stale_prefix) for row in rows),
            "checkpoint must return no binding for the older submission")
    require(f"{new}|{new_task}|t|5|result|2" in rows,
            "current checkpoint must retain the newer task and binding output when its result arrives")


def verify_experiment_raw_score_storage(sql, mode):
    instance = sql(f"SELECT id FROM experiment_instance WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    checkpoint, checkpoint_id = sql(f"SELECT submission_id,checkpoint_id FROM checkpoint_result WHERE tenant_id={SCHOOL_ID} AND instance_id={instance} ORDER BY checkpoint_id LIMIT 1").split("|")
    report_student = sql(f"SELECT student_id FROM experiment_report WHERE tenant_id={SCHOOL_ID} AND instance_id={instance} ORDER BY student_id LIMIT 1")
    require(all(value.isdecimal() for value in (instance, checkpoint, report_student)),
            "score verification needs checkpoint and report facts")
    schema = sql("SELECT table_name, data_type, numeric_precision IS NULL, numeric_scale IS NULL "
                 "FROM information_schema.columns WHERE table_schema='public' "
                 "AND table_name IN ('checkpoint_result','experiment_instance') AND column_name='score' ORDER BY table_name")
    require(schema == "checkpoint_result|numeric|t|t", "only checkpoint facts may persist an unbounded raw score")
    require(sql("SELECT 'security_invoker=true'=ANY(reloptions) FROM pg_class "
                "WHERE oid='experiment_instance_score'::regclass") == "t", "score projection must preserve tenant RLS")
    summed = sqlc_query("experiment", "SumInstanceScores")
    finish = sqlc_query("experiment", "FinishExperimentInstance")
    get = (sqlc_query("experiment", "GetExperimentInstance").removesuffix(";")
           .replace("$1", SCHOOL_ID).replace("$2", instance))
    sum_direct = summed.removesuffix(";").replace("$1", SCHOOL_ID).replace("$2", instance)
    batch = sqlc_query("experiment", "ListInstanceScores").replace("sqlc.arg(instance_ids)", "$2")
    other = 980000000000080000
    result = sql(f"""
BEGIN;
SET LOCAL app.tenant_id='{SCHOOL_ID}';
UPDATE checkpoint_result SET score=0 WHERE tenant_id={SCHOOL_ID} AND instance_id={instance};
UPDATE experiment_report SET manual_score=NULL,comment=NULL WHERE tenant_id={SCHOOL_ID} AND instance_id={instance};
UPDATE checkpoint_result SET score=1234567.89 WHERE tenant_id={SCHOOL_ID} AND instance_id={instance} AND checkpoint_id='{checkpoint_id}';
UPDATE experiment_report SET manual_score=100 WHERE tenant_id={SCHOOL_ID} AND instance_id={instance} AND student_id={report_student};
UPDATE experiment_instance SET finished_at=NULL WHERE id={instance};
INSERT INTO experiment_instance(id,tenant_id,experiment_id,owner_account_id,generation_id,status)
SELECT {other},tenant_id,experiment_id,owner_account_id,{other},2
FROM experiment_instance WHERE id={instance};
INSERT INTO checkpoint_result(submission_id,tenant_id,instance_id,checkpoint_id,score)
SELECT {other}+n,{SCHOOL_ID},{other},'plan-'||n,0.01 FROM generate_series(1,50000) n;
ANALYZE checkpoint_result;
ANALYZE experiment_report;
SET LOCAL ROLE chaimir_app;
PREPARE sum_raw_score AS {summed}
PREPARE finish_raw_score AS {finish}
PREPARE batch_raw_score AS {batch}
SELECT 'unsettled|' || (finished_at IS NULL)::text FROM ({get}) visible;
EXECUTE finish_raw_score({SCHOOL_ID},{instance});
DO $$ BEGIN
    IF (SELECT score FROM experiment_instance_score WHERE tenant_id={SCHOOL_ID} AND instance_id={instance}) IS DISTINCT FROM 1234667.89 THEN
        RAISE EXCEPTION 'custom checkpoint and member report totals were rounded or truncated';
    END IF;
END $$;
SELECT 'large-total|' || score FROM ({sum_direct}) visible;
EXECUTE sum_raw_score({SCHOOL_ID},{instance});
SELECT 'plan-begin';
EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) EXECUTE sum_raw_score({SCHOOL_ID},{instance});
SELECT 'plan-end';
SELECT 'batch-plan-begin';
EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) EXECUTE batch_raw_score({SCHOOL_ID},ARRAY[{instance}]::bigint[]);
SELECT 'batch-plan-end';
UPDATE checkpoint_result SET score=0.10 WHERE tenant_id={SCHOOL_ID} AND instance_id={instance} AND checkpoint_id='{checkpoint_id}';
UPDATE experiment_report SET manual_score=0.20 WHERE tenant_id={SCHOOL_ID} AND instance_id={instance} AND student_id={report_student};
DO $$ DECLARE active_at timestamptz; BEGIN
    SELECT last_active_at INTO active_at FROM experiment_instance WHERE id={instance};
    IF (SELECT score FROM experiment_instance_score WHERE tenant_id={SCHOOL_ID} AND instance_id={instance}) IS DISTINCT FROM 0.30 THEN
        RAISE EXCEPTION 'decimal facts must be summed before conversion';
    END IF;
    UPDATE experiment_report SET manual_score=0,comment='Zero is graded' WHERE tenant_id={SCHOOL_ID} AND instance_id={instance} AND student_id={report_student};
    IF (SELECT score FROM experiment_instance_score WHERE tenant_id={SCHOOL_ID} AND instance_id={instance}) IS DISTINCT FROM 0.10 THEN
        RAISE EXCEPTION 'regrade must be visible without updating the instance';
    END IF;
    UPDATE experiment_report SET manual_score=NULL,comment=NULL WHERE tenant_id={SCHOOL_ID} AND instance_id={instance} AND student_id={report_student};
    IF (SELECT score FROM experiment_instance_score WHERE tenant_id={SCHOOL_ID} AND instance_id={instance}) IS DISTINCT FROM 0.10
       OR (SELECT last_active_at FROM experiment_instance WHERE id={instance}) IS DISTINCT FROM active_at THEN
        RAISE EXCEPTION 'resubmission must not retain the report score or change instance activity';
    END IF;
END $$;
UPDATE experiment_report SET manual_score=0.20 WHERE tenant_id={SCHOOL_ID} AND instance_id={instance} AND student_id={report_student};
SELECT 'exact-decimal|' || score FROM ({sum_direct}) visible;
SELECT 'no-cross-tenant|' || count(*) FROM experiment_instance_score WHERE tenant_id<>{SCHOOL_ID};
SELECT 'score-projection|ok';
ROLLBACK;
""")
    rows = result.splitlines()
    require({"unsettled|true", "large-total|1234667.89", "exact-decimal|0.3", "no-cross-tenant|0", "score-projection|ok"} <= set(rows),
            f"{mode}: exact raw score projection, settlement or tenant isolation failed: {rows}")
    plan = json.loads(chr(10).join(rows[rows.index("plan-begin")+1:rows.index("plan-end")]))[0]
    def nodes(node):
        yield node
        for child in node.get("Plans", []):
            yield from nodes(child)
    batch_plan = json.loads(chr(10).join(rows[rows.index("batch-plan-begin")+1:rows.index("batch-plan-end")]))[0]
    for candidate in (plan, batch_plan):
        checkpoint_scans = [node for node in nodes(candidate["Plan"]) if node.get("Relation Name") == "checkpoint_result"]
        require(checkpoint_scans and all(node["Node Type"] != "Seq Scan" and node.get("Actual Rows", 0) <= 10
                                        and node.get("Rows Removed by Filter", 0) <= 100 for node in checkpoint_scans),
                f"score lookup scanned unrelated instances instead of its tenant/instance index: {checkpoint_scans}")
    for invalid in ("-0.01", "0.001", "'Infinity'::numeric", "'NaN'::numeric"):
        sql(f"BEGIN; SET LOCAL app.tenant_id='{SCHOOL_ID}'; SET LOCAL ROLE chaimir_app; "
            f"UPDATE checkpoint_result SET score={invalid} WHERE tenant_id={SCHOOL_ID} AND instance_id={instance} AND checkpoint_id='{checkpoint_id}'", error="check constraint")
    print(f"{mode}: exact derived instance totals, raw score range, regrade/resubmit, RLS and 50000 unrelated checkpoint plan passed ({plan['Execution Time']}ms)", flush=True)


def verify_experiment_generation_storage(sql):
    first = 980000000000147001
    create = sqlc_query("experiment", "CreateExperimentInstance").replace("sqlc.arg(started_at)", "$7")
    update = sqlc_query("experiment", "UpdateInstanceResources")
    experiment, owner = sql(f"SELECT experiment_id,owner_account_id FROM experiment_instance "
                            f"WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1").split("|")
    rows = sql(f"""
BEGIN;
SET LOCAL ROLE chaimir_app;
SET LOCAL app.tenant_id='{SCHOOL_ID}';
PREPARE generation_create AS {create}
PREPARE generation_update AS {update}
EXECUTE generation_create({first},{SCHOOL_ID},{experiment},{owner},NULL,{first},'2027-01-01 00:30:00+01');
SELECT 'initial|' || generation_id || '|' || extract(year FROM started_at AT TIME ZONE 'UTC')::int
FROM experiment_instance WHERE id={first};
EXECUTE generation_update({SCHOOL_ID},{first},{first+1},'[]','[]',2);
SELECT 'resumed|' || generation_id || '|' || status || '|' || (started_at='2026-12-31 23:30:00+00')::text
FROM experiment_instance WHERE id={first};
DO $$ BEGIN
    BEGIN
        UPDATE experiment_instance SET generation_id=0 WHERE id={first};
        RAISE EXCEPTION 'zero resource generation accepted';
    EXCEPTION WHEN check_violation THEN NULL; END;
    BEGIN
        UPDATE experiment_instance SET generation_id=-1 WHERE id={first};
        RAISE EXCEPTION 'negative resource generation accepted';
    EXCEPTION WHEN check_violation THEN NULL; END;
END $$;
ROLLBACK;
""").splitlines()
    require(f"initial|{first}|2026" in rows and f"resumed|{first+1}|2|true" in rows,
            "instance creation must persist the exact UTC start and resume must atomically replace its positive generation")
    print("M7 numeric resource generations, UTC year boundary, canonical identity and native invalid-generation rejection passed", flush=True)


def verify_experiment_creation_expiry(sql, maintenance_role):
    first_id = 9223000000000003000
    expire = (sqlc_query("experiment", "ExpireUnboundInstanceCreationsAcrossTenants")
              .replace("sqlc.arg(create_timeout_seconds)", "$1").replace("sqlc.arg(batch_limit)", "$2"))
    touch = sqlc_query("experiment", "TouchExperimentInstance")
    entry = sqlc_query("experiment", "GetEntryInstance").replace("sqlc.narg(group_id)", "$4")
    experiment_id, owner_id = map(int, sql(f"""
SELECT experiment_id, owner_account_id FROM experiment_instance
WHERE tenant_id = {SCHOOL_ID} ORDER BY id LIMIT 1;
""").split("|"))
    rows = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
INSERT INTO experiment_instance (id, tenant_id, experiment_id, owner_account_id, generation_id,
                                 status, started_at, last_active_at, sandbox_refs, sim_session_refs)
SELECT {first_id} + n, {SCHOOL_ID}, {experiment_id}, {owner_id},
       {first_id} + n,
       CASE WHEN n = 5 THEN 2 ELSE 1 END,
       now() - CASE n WHEN 2 THEN interval '10 seconds' WHEN 6 THEN interval '4 minutes' ELSE interval '3 minutes' END,
       now() - interval '3 minutes',
       CASE WHEN n = 3 THEN '[{{"sandbox_id":"1"}}]' ELSE '[]' END::jsonb,
       CASE WHEN n = 4 THEN '[{{"session_id":"1"}}]' ELSE '[]' END::jsonb
FROM generate_series(0, 6) n;
PREPARE touch_creation AS {touch}
EXECUTE touch_creation({SCHOOL_ID}, {first_id});
{maintenance_role}
PREPARE expire_creations AS {expire}
SELECT 'expire-1';
EXECUTE expire_creations(120, 1);
SELECT 'expire-2';
EXECUTE expire_creations(120, 1);
SELECT 'expire-3';
EXECUTE expire_creations(120, 1);
SELECT 'expire-4';
EXECUTE expire_creations(120, 1);
SELECT 'expire-end';
RESET ROLE;
SELECT 'state', id - {first_id}, status, generation_id, last_active_at = now() FROM experiment_instance
WHERE id BETWEEN {first_id} AND {first_id + 6} ORDER BY id;
-- Use a newer terminal row and an older active row alongside old errors.
UPDATE experiment_instance SET status = 5
WHERE tenant_id = {SCHOOL_ID} AND experiment_id = {experiment_id} AND owner_account_id = {owner_id}
    AND group_id IS NULL AND id NOT BETWEEN {first_id} AND {first_id + 6};
UPDATE experiment_instance SET status = 5 WHERE id IN ({first_id + 3}, {first_id + 4});
UPDATE experiment_instance SET status = 4, started_at = now() + interval '1 minute'
WHERE id = {first_id + 2};
PREPARE entry_instance AS {entry}
SELECT 'entry-active';
EXECUTE entry_instance({SCHOOL_ID}, {experiment_id}, {owner_id}, NULL);
UPDATE experiment_instance SET status = 5 WHERE id = {first_id + 5};
SELECT 'entry-terminal';
EXECUTE entry_instance({SCHOOL_ID}, {experiment_id}, {owner_id}, NULL);
UPDATE experiment_instance SET status = 6 WHERE id = {first_id + 2};
SELECT 'entry-error';
EXECUTE entry_instance({SCHOOL_ID}, {experiment_id}, {owner_id}, NULL);
ROLLBACK;
""").splitlines()
    markers = [rows.index(f"expire-{i}") for i in [1, 2, 3, 4, "end"]]
    batches = [[row for row in rows[start + 1:end] if not row.startswith("UPDATE ")]
               for start, end in zip(markers, markers[1:])]
    require(batches == [[f"{first_id + n}|{SCHOOL_ID}"] for n in (6, 0, 1)] + [[]],
            "stale creations must expire one per batch in creation-time/ID order, even after a workbench touch")
    states = (6, 6, 1, 1, 1, 2, 6)
    require([row for row in rows if row.startswith("state|")] == [
        f"state|{n}|{status}|{first_id + n}|{'t' if status == 6 else 'f'}" for n, status in enumerate(states)
    ], "expiry must preserve new, bound and running instances and retain the same generation")
    for marker, n in (("entry-active", 5), ("entry-terminal", 2), ("entry-error", 2)):
        require(rows[rows.index(marker) + 1].split("|", 2)[:2] == [str(first_id + n)],
                f"{marker}: student entry must select the active instance or the latest attempt")


def verify_published_experiment_definition(sql):
    fixture = sql(f"""
SET app.tenant_id = '{SCHOOL_ID}';
SELECT i.id, e.id, e.author_id, (SELECT max(id) + 1 FROM experiment)
FROM experiment_instance i JOIN experiment e ON (e.tenant_id, e.id) = (i.tenant_id, i.experiment_id)
WHERE e.status = 2 ORDER BY i.id LIMIT 1;
""", application=True)
    instance, original, author, draft = fixture.splitlines()[-1].split("|")
    create = sqlc_query("experiment", "CreateExperiment")
    update = sqlc_query("experiment", "UpdateExperiment")
    unpublish = sqlc_query("experiment", "UnpublishExperiment")
    publish = (sqlc_query("experiment", "PublishExperimentIfUnchanged")
               .replace("sqlc.arg(tenant_id)", "$1").replace("sqlc.arg(id)", "$2")
               .replace("sqlc.arg(expected_updated_at)", "$3"))
    empty_components = "'{\"envs\":[],\"sims\":[],\"checkpoints\":[],\"stages\":[]}'"
    history = f"""
SELECT jsonb_build_array(i.experiment_id, to_jsonb(e) - 'status' - 'updated_at')
FROM experiment_instance i JOIN experiment e ON (e.tenant_id, e.id) = (i.tenant_id, i.experiment_id)
WHERE i.id = {instance};
"""
    rows = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
PREPARE create_draft AS {create}
PREPARE save_draft AS {update}
PREPARE unpublish_experiment AS {unpublish}
PREPARE publish_experiment AS {publish}
{history}
EXECUTE create_draft({draft}, {SCHOOL_ID}, NULL, {author}, NULL, 'draft', '', {empty_components}, 1, NULL, false, 1);
EXECUTE save_draft({SCHOOL_ID}, {draft}, NULL, NULL, 'ci-saved-draft', '', {empty_components}, 1, NULL, false, 2);
EXECUTE save_draft({SCHOOL_ID}, {original}, NULL, NULL, 'ci-edited-published', '', {empty_components}, 1, NULL, false, 2);
EXECUTE unpublish_experiment({SCHOOL_ID}, {original});
SELECT 'unpublished', status FROM experiment WHERE id = {original};
EXECUTE save_draft({SCHOOL_ID}, {original}, NULL, NULL, 'ci-edited-unpublished', '', {empty_components}, 1, NULL, false, 2);
DO $$
DECLARE revision timestamptz;
BEGIN
    SELECT updated_at INTO STRICT revision FROM experiment WHERE id = {original};
    EXECUTE format('EXECUTE publish_experiment({SCHOOL_ID}, {original}, %L)', revision);
END $$;
SELECT 'republished', status FROM experiment WHERE id = {original};
{history}
ROLLBACK;
""", application=True).splitlines()
    require(any(row.startswith(f"{draft}|{SCHOOL_ID}|") and "|ci-saved-draft|" in row for row in rows),
            "experiment definition must remain editable in draft")
    for status in ("published", "unpublished"):
        require(not any(f"|ci-edited-{status}|" in row for row in rows),
                f"must reject definition edits while {status}")
    require("unpublished|3" in rows and "republished|2" in rows,
            "a published experiment must support unpublishing and republishing")
    snapshots = [row for row in rows if row.startswith("[")]
    require(len(snapshots) == 2 and snapshots[0] == snapshots[1],
            "the historical instance must retain its original experiment and definition")


def verify_runtime_attestation_cycle(sql, migrate, cfg, connection):
    code = "evm-foundry"
    prefix = cfg["IMAGE_REGISTRY"].rstrip("/") + f"/runtime/{code}@sha256:"
    proofs = json.loads(cfg["PLATFORM_IMAGE_ATTESTATIONS_JSON"])
    remaining = [proof for proof in proofs if not proof["image_url"].startswith(prefix)]
    require(len(remaining) < len(proofs), "fixture runtime needs an image attestation")
    query = f"""
SELECT json_build_array(r.id::text, r.status, r.selftest_status, r.adapter_spec, i.id::text, i.image_url)
  FROM runtime_readiness r LEFT JOIN runtime_verification v
    ON v.runtime_id = r.id AND encode(v.execution_digest, 'hex') = r.execution_digest
  LEFT JOIN runtime_image i ON i.runtime_id = r.id AND i.id = v.image_id
 WHERE r.code = '{code}'
"""
    runtime_id, status, selftest, adapter, image_id, url = json.loads(sql(query))
    require((status, selftest) == (2, 1) and image_id and url.startswith(prefix)
            and "image_url" not in adapter["runtime_container"] and any(p["image_url"] == url for p in proofs), "initial runtime must await selftest")
    require(sql(f"SELECT version FROM runtime_image WHERE id = {int(image_id)}") == "sha256-" + url[len(prefix):][:16],
            "the catalog display version must come from the first 16 digits of the locked digest")
    # Model the result of a successful selftest in the disposable database.
    sql(f"UPDATE runtime_verification SET selftest_status = 2, selftest_detail = '{{\"result\":\"passed\"}}' "
        f"WHERE runtime_id = {int(runtime_id)}")
    migrate("migrate-and-seed", PLATFORM_IMAGE_ATTESTATIONS_JSON=json.dumps(remaining, separators=(",", ":")))
    revoked_id, status, selftest, disabled, revoked_image, revoked_url = json.loads(sql(query))
    require(revoked_id == runtime_id and (status, selftest) == (3, 1) and disabled.get("disabled_reason")
            and "runtime_container" not in disabled and revoked_image is None and revoked_url is None,
            "missing attestation must prevent execution of the current catalog declaration")
    require(sql(f"SELECT count(*) FROM runtime_image i JOIN runtime_verification v ON v.image_id = i.id "
                f"WHERE i.id = {int(image_id)} AND v.selftest_status = 2") == "1",
            "catalog synchronization must retain immutable image identity and its historical proof")
    require(sql(f"SELECT execution_digest FROM runtime_readiness WHERE id = {int(runtime_id)}")
            == sql(f"SELECT encode(execution_digest, 'hex') FROM runtime WHERE id = {int(runtime_id)}"),
            "runtime readiness must expose the binary contract digest as the canonical API hex value")
    # A signature and a matching digest field cannot make a truncated digest executable.
    short = {"image_url": prefix + "abc", "digest": "sha256:abc", "cosign_verified": True, "trivy_status": "passed"}
    migrate("migrate-and-seed", PLATFORM_IMAGE_ATTESTATIONS_JSON=json.dumps([*remaining, short]))
    require(json.loads(sql(query)) == [revoked_id, status, selftest, disabled, None, None],
            "a signed short digest must keep the runtime disabled")
    adapters = json.loads(cfg["SIM_BACKEND_STDIO_ADAPTERS_JSON"])
    sim_repo = adapters[0]["image"].split("@", 1)[0]
    short_sim = {**short, "image_url": sim_repo + "@sha256:abc"}
    adapters[0]["image"] = short_sim["image_url"]
    migrate("migrate-and-seed", error="SIM_BACKEND_STDIO_ADAPTERS_JSON 第 0 项 image",
            SIM_BACKEND_STDIO_ADAPTERS_JSON=json.dumps(adapters),
            PLATFORM_IMAGE_ATTESTATIONS_JSON=json.dumps([*proofs, short_sim]))
    migrate("migrate-and-seed")
    require(json.loads(sql(query)) == [runtime_id, 1, 2, adapter, image_id, url],
            "restoring the exact trusted contract must retain its original image proof")
    # Simulate a second version registered before the next catalog synchronization.
    manual_id = 8210000000000000011
    manual_digest = "sha256:" + ("c" if url.endswith("d" * 64) else "d") * 64
    manual_url = prefix.partition("@")[0] + "@" + manual_digest
    proof = {"image_url": manual_url, "digest": manual_digest, "cosign_verified": True, "trivy_status": "passed"}
    selected = json.dumps([proof, *proofs], separators=(",", ":"))
    sql(f"INSERT INTO runtime_image(id,runtime_id,image_url,version) VALUES({manual_id},{runtime_id},'{manual_url}','manual-v2')")
    try:
        migrate("migrate-and-seed", PLATFORM_IMAGE_ATTESTATIONS_JSON=selected)
        require(sql(f"SELECT i.version,v.selftest_status FROM runtime_image i JOIN runtime_verification v ON v.image_id=i.id "
                    f"WHERE i.runtime_id={runtime_id} AND i.id={manual_id}") == "manual-v2|1",
                "sync must queue the actual registered image without inheriting a passing sibling")
        require(sql("SELECT count(*) FROM judger WHERE code IN ('testcase-evm','onchain-assert') AND composition_digest IS NULL "
                    "AND resource_spec #>> '{pending_composition,spec,runtimes,0,image_version}'='manual-v2'") == "2",
                "pending judges must select the registered image version by address")
        sql(f"UPDATE runtime_verification SET selftest_status=2,selftest_detail='{{\"result\":\"passed\"}}' WHERE image_id={manual_id}")
        migrate("migrate-and-seed", PLATFORM_IMAGE_ATTESTATIONS_JSON=selected)
        require(sql("SELECT count(*) FROM judger j JOIN sandbox_composition c USING(composition_digest) "
                    "WHERE j.code IN ('testcase-evm','onchain-assert') AND c.snapshot #>> '{runtimes,0,image_version}'='manual-v2' "
                    f"AND c.snapshot #>> '{{runtimes,0,image_url}}'='{manual_url}'") == "2",
                "compiled judges must bind the selected image and version")
        sql(f"UPDATE runtime_image SET status=2 WHERE id={manual_id}")
        migrate("migrate-and-seed", PLATFORM_IMAGE_ATTESTATIONS_JSON=selected)
        require(sql(f"SELECT status FROM runtime_image WHERE id={manual_id}") == "2" and
                sql("SELECT count(*) FROM judger WHERE code IN ('testcase-evm','onchain-assert') AND composition_digest IS NULL") == "2",
                "sync must respect explicit delisting even when another version passed")
        print("Runtime image manual-v2: actual ID, pending proof, frozen versions and delisting passed", flush=True)
    finally:
        sql(f"DELETE FROM runtime_verification WHERE image_id={manual_id}; DELETE FROM runtime_image WHERE id={manual_id}")
        migrate("migrate-and-seed")
    verify_runtime_verification_scope(sql, runtime_id, image_id, prefix, connection)
    # Leave a pending manual retest for the later acceptance-seed admission check.
    sql(f"UPDATE runtime_verification SET selftest_status = 1, selftest_detail = '{{\"result\":\"queued\"}}' "
        f"WHERE runtime_id = {int(runtime_id)}")


def verify_runtime_verification_scope(sql, runtime_id, image_id, prefix, connection):
    runtime_id, image_id = int(runtime_id), int(image_id)
    digest = sql(f"SELECT encode(execution_digest, 'hex') FROM runtime WHERE id = {runtime_id}")
    other_id = 8210000000000000010
    other_digest = "f" * 64 if digest != "f" * 64 else "e" * 64

    def statement(name, *values):
        query = sqlc_query("sandbox", name).removesuffix(";")
        query = query.replace("sqlc.arg(attempt_id)", "$6")
        return re.sub(r"\$(\d+)", lambda match: values[int(match[1]) - 1], query)

    def literal(value):
        return "'" + str(value).replace("'", "''") + "'"

    sql(f"INSERT INTO runtime_image(id,runtime_id,image_url,version) "
        f"VALUES({other_id},{runtime_id},'{prefix + 'b' * 64}','proof-scope')")
    try:
        sql(statement("EnsureRuntimeVerifications", str(runtime_id), "'{\"result\":\"queued\"}'"))
        require(sql(f"SELECT selftest_status FROM runtime_image_readiness WHERE id = {other_id}") == "1",
                "new immutable image must not inherit another image's passing proof")
        require(sql(f"SELECT status FROM runtime_readiness WHERE id = {runtime_id}") == "1",
                "adding an untested image must not invalidate the previously passed version")
        catalog = sqlc_query("sandbox", "ListCatalogRuntimes").removesuffix(";")
        require(sql(f"SELECT count(*) FROM ({catalog}) q WHERE image_version = 'proof-scope'") == "0",
                "untested image must be excluded from the selectable catalog")
        sql(f"UPDATE runtime SET status=3 WHERE id={runtime_id}")
        require(sql(f"SELECT count(*) FROM ({catalog}) q WHERE runtime_code="
                    f"(SELECT code FROM runtime WHERE id={runtime_id})") == "0",
                "delisted runtime must not be selectable for a new composition")
        sql(f"UPDATE runtime SET status=1 WHERE id={runtime_id}; UPDATE runtime_image SET status=2 WHERE id={image_id}")
        selected = statement("GetRuntimeImageByVersionForShare", str(runtime_id),
                             literal(sql(f"SELECT version FROM runtime_image WHERE id={image_id}")))
        require(sql(f"SELECT count(*) FROM ({selected}) q") == "0",
                "delisted image must not be selectable for a new composition")
        require(sql(f"SELECT selftest_status FROM runtime_verification WHERE image_id={image_id} "
                    f"AND execution_digest=decode('{digest}','hex')") == "2", "delisting must preserve frozen version proof")
        sql(f"UPDATE runtime_image SET status=1 WHERE id={image_id}")
        # These are the production shared-lock queries used inside M7/M8 publication transactions.
        command, env = connection
        tool_id = sql("SELECT id FROM tool ORDER BY id LIMIT 1")
        for table, row_id, query, parameter in (
            ("runtime", runtime_id, "LockCompositionRuntimes", "runtime_ids"),
            ("runtime_image", image_id, "LockCompositionImages", "image_ids"),
            ("tool", tool_id, "LockCompositionTools", "tool_ids"),
        ):
            lock = sqlc_query("sandbox", query).replace(f"sqlc.arg({parameter})", f"ARRAY[{row_id}]::bigint[]")
            for direction in ("publication-first", "delisting-first"):
                writer = f"UPDATE {table} SET status=status WHERE id={row_id}; SELECT id FROM {table} WHERE id={row_id};"
                held, blocked = (lock, writer) if direction == "publication-first" else (writer, lock)
                with ThreadPoolExecutor(max_workers=1) as executor, subprocess.Popen(
                    [*command, "-q"], env=env, text=True, encoding="utf-8", stdin=subprocess.PIPE,
                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                ) as locker:
                    try:
                        locker.stdin.write("BEGIN; SET LOCAL idle_in_transaction_session_timeout='30s'; " + held + "\n")
                        locker.stdin.flush()
                        locked = executor.submit(locker.stdout.readline).result(timeout=30).strip()
                        require(locked == str(row_id), f"{table} {direction}: expected locked row {row_id}, got {locked}")
                        sql("BEGIN; SET LOCAL lock_timeout='300ms'; " + blocked, application=True,
                            error="canceling statement due to lock timeout")
                        locker.stdin.write("ROLLBACK;\n")
                        locker.stdin.close()
                        require(locker.wait(timeout=10) == 0,
                                f"{table} {direction}: lock holder transaction must close cleanly")
                    finally:
                        if locker.poll() is None:
                            locker.kill()
                            locker.wait(timeout=5)
        print("Runtime, image and tool publication/delisting locks passed in both orders", flush=True)
        previous = json.dumps({"result": "running", "attempt_id": "retest", "retry_after_unix": 4102444800})
        sql(statement("StartRuntimeSelftest", str(runtime_id), str(image_id), literal(digest), literal(previous)))
        require(sql(f"SELECT selftest_status FROM runtime_verification WHERE image_id={image_id} "
                    f"AND execution_digest=decode('{digest}','hex')") == "2", "unfinished retest must preserve the completed passing proof")
        sql(statement("FinishRuntimeSelftest", str(runtime_id), str(image_id), literal(digest), "2",
                      "'{\"result\":\"passed\"}'", "'retest'"))
        active = json.dumps({"result": "running", "attempt_id": "scope-a", "retry_after_unix": 4102444800})
        claim = statement("StartRuntimeSelftest", str(runtime_id), str(other_id), literal(digest), literal(active))
        require(sql(f"WITH claimed AS ({claim}) SELECT count(*) FROM claimed") == "1", "first selftest claim")
        require(sql(f"WITH claimed AS ({claim}) SELECT count(*) FROM claimed") == "0", "live attempt cannot be reclaimed")
        finish = lambda attempt, contract: statement("FinishRuntimeSelftest", str(runtime_id), str(other_id),
            literal(contract), "2", "'{\"result\":\"passed\"}'", literal(attempt))
        require(sql(f"WITH finished AS ({finish('wrong-attempt', digest)}) SELECT count(*) FROM finished") == "0",
                "late or unrelated attempt cannot approve an image")
        sql(f"UPDATE runtime SET execution_digest=decode('{other_digest}','hex') WHERE id={runtime_id}")
        sql(statement("EnsureRuntimeVerifications", str(runtime_id), "'{\"result\":\"queued\"}'"))
        require(sql(f"WITH finished AS ({finish('scope-a', digest)}) SELECT count(*) FROM finished") == "1",
                "completion must record only the originally tested immutable contract")
        require(sql(f"SELECT selftest_status FROM runtime_image_readiness WHERE id={image_id}") == "1",
                "changed execution contract requires a separate proof even for the same image")
        require(sql(f"SELECT selftest_status FROM runtime_verification WHERE image_id={image_id} "
                    f"AND execution_digest=decode('{digest}','hex')") == "2", "frozen contract proof must remain available")
        sql(f"UPDATE runtime SET execution_digest=decode('{digest}','hex') WHERE id={runtime_id}")
        require(sql(f"WITH finished AS ({finish('scope-a', digest)}) SELECT count(*) FROM finished") == "0",
                "an already completed attempt must not write a second result")
        require(sql(f"SELECT selftest_status FROM runtime_verification WHERE image_id={image_id} "
                    f"AND execution_digest=decode('{digest}','hex')") == "2", "another image's completion must not alter the original proof")
    finally:
        # Delete only fixture-owned rows with the owner role; production maintenance cannot erase versions.
        sql(f"UPDATE runtime SET execution_digest=decode('{digest}','hex'),status=1 WHERE id={runtime_id}; "
            f"UPDATE runtime_image SET status=1 WHERE id={image_id}; "
            f"DELETE FROM runtime_verification WHERE image_id={other_id} OR "
            f"(runtime_id={runtime_id} AND execution_digest=decode('{other_digest}','hex')); "
            f"DELETE FROM runtime_image WHERE id={other_id}")


def verify_composition_prepull_storage(sql):
    composition_digest = "sha256:" + secrets.token_hex(32)
    target_key = secrets.token_hex(32)
    attempt_id = "ci-prepull-" + secrets.token_hex(12)
    closure = [{"image_url": "registry.example/fixture@sha256:" + "a" * 64}]
    snapshot = json.dumps({"image_closure": closure})

    def literal(value):
        return "'" + value.replace("'", "''") + "'"

    def statement(name, values=(), named=None):
        query = sqlc_query("sandbox", name).removesuffix(";")
        for key, value in (named or {}).items():
            query = query.replace(f"sqlc.arg({key})", value)
        return re.sub(r"\$(\d+)", lambda match: values[int(match[1]) - 1], query)

    digest_sql, target_sql, attempt_sql = map(literal, (composition_digest, target_key, attempt_id))
    sql(statement("RegisterCompositionSnapshot", (digest_sql, literal(snapshot))))
    try:
        sql(statement("RegisterCompositionSnapshot", (digest_sql, "'{}'::jsonb")))
        require(json.loads(sql(statement("GetCompositionSnapshot", (digest_sql,)))) == json.loads(snapshot),
                "registering an existing digest must preserve the original frozen snapshot")
        sql(f"UPDATE sandbox_composition SET snapshot='{{}}'::jsonb WHERE composition_digest={digest_sql}",
            error="frozen sandbox composition is immutable")
        sql(f"UPDATE sandbox_composition SET composition_digest='sha256:{secrets.token_hex(32)}' "
            f"WHERE composition_digest={digest_sql}", error="frozen sandbox composition is immutable")
        start = statement("StartCompositionPrepull", (
            target_sql, digest_sql, attempt_sql, "'{}'::jsonb",
        ), {"stale_before": "(now() - interval '1 minute')"})
        started = json.loads(sql(f"WITH created AS ({start}) SELECT json_build_array(target_key,composition_digest,status,attempt_id,image_closure) FROM created"))
        require(started == [target_key, composition_digest, 4, attempt_id, closure],
                "prepull insert must project the authoritative closure and binary target identity")
        require(sql(f"WITH claimed AS ({start}) SELECT count(*) FROM claimed") == "0",
                "a live prepull execution must retain its lease")
        get = statement("GetCompositionPrepullForUpdate", (target_sql, digest_sql))
        locked = json.loads(sql(f"WITH proof AS ({get}) SELECT json_build_array(target_key,composition_digest,status,attempt_id,image_closure) FROM proof"))
        require(locked == started, "locked proof must return the same immutable closure and target")
        ready = statement("CompositionPrepullReady", (digest_sql, target_sql))
        require(sql(ready) == "f", "an in-progress prepull proof must not report ready")
        update_args = {
            "status": "2", "desired_nodes": "3", "ready_nodes": "3",
            "detail": literal(json.dumps({"result": "ready"})) + "::jsonb", "target_key": target_sql,
            "composition_digest": digest_sql, "attempt_id": attempt_sql,
        }
        late = statement("UpdateCompositionPrepull", named={**update_args, "attempt_id": "'late-attempt'"})
        require(sql(f"WITH finished AS ({late}) SELECT count(*) FROM finished") == "0",
                "a different attempt must not complete a prepull proof")
        update = statement("UpdateCompositionPrepull", named=update_args)
        finished = json.loads(sql(f"WITH proof AS ({update}) SELECT json_build_array(target_key,status,desired_nodes,ready_nodes,attempt_id,image_closure) FROM proof"))
        require(finished == [target_key, 2, 3, 3, attempt_id, closure],
                "prepull completion must retain the exact target, attempt and authoritative closure")
        require(sql(ready) == "t", "completed prepull proof must be visible under its binary target key")
        require(sql(f"WITH finished AS ({update}) SELECT count(*) FROM finished") == "0",
                "a completed prepull attempt must not accept a second terminal write")
        sql(f"INSERT INTO sandbox_composition_prepull (target_key,composition_digest,status,attempt_id) "
            f"VALUES (decode('aa','hex'),{digest_sql},4,'{attempt_id}-bad')", error="violates check constraint")
        sql(f"INSERT INTO sandbox_composition_prepull (target_key,composition_digest,status,attempt_id) "
            f"VALUES (decode('{secrets.token_hex(32)}','hex'),{digest_sql},2,'{attempt_id}-empty')",
            error="violates check constraint")
        print("Immutable composition registry, normalized prepull closure, claim leases and terminal CAS passed", flush=True)
    finally:
        sql(f"DELETE FROM sandbox_composition_prepull WHERE composition_digest={digest_sql}; "
            f"DELETE FROM sandbox_composition WHERE composition_digest={digest_sql}")


def verify_database_backup_restore(cron_binary, postgres_image, cfg, host_env, sql, migrate, mode):
    docker_host = "npipe:////./pipe/dockerDesktopLinuxEngine" if os.name == "nt" else "unix:///var/run/docker.sock"
    docker = ("docker", "--host", docker_host)
    image_id = run(*docker, "image", "inspect", "--format", "{{.Id}}", postgres_image, env=host_env)
    if os.name == "nt":
        pg_host = "host.docker.internal"
        object_endpoint = cfg["OBJECT_STORAGE_ENDPOINT"].replace("127.0.0.1", pg_host)
    else:
        pg_host = "127.0.0.1"
        object_endpoint = cfg["OBJECT_STORAGE_ENDPOINT"]

    backup_keys = (
        "PG_HOST", "PG_PORT", "PG_DATABASE", "PG_SSLMODE", "PG_STARTUP_TIMEOUT_SECONDS",
        "PG_STARTUP_RETRY_INTERVAL_MILLISECONDS", "PG_PRIV_USER", "PG_PRIV_PASSWORD",
        "OBJECT_STORAGE_ENDPOINT", "OBJECT_STORAGE_REGION", "OBJECT_STORAGE_BUCKET_CODE",
        "OBJECT_STORAGE_BUCKET_ATTACHMENT", "OBJECT_STORAGE_BUCKET_REPORT", "OBJECT_STORAGE_BUCKET_BACKUP",
        "OBJECT_STORAGE_PING_TIMEOUT_SECONDS", "OBJECT_STORAGE_ACCESS_KEY", "OBJECT_STORAGE_SECRET_KEY",
        "LOG_LEVEL", "LOG_FORMAT", "ADMIN_BACKUP_COMMAND_OUTPUT_MAX_BYTES",
        "ADMIN_BACKUP_TIMEOUT_SECONDS", "ADMIN_BACKUP_SHUTDOWN_TIMEOUT_SECONDS",
    )
    backup_env = {key: cfg[key] for key in backup_keys}
    backup_env.update(PG_HOST=pg_host, OBJECT_STORAGE_ENDPOINT=object_endpoint)
    network = ["--network=host"]
    env_flags = [flag for key in backup_env for flag in ("--env", key)]

    def database_fingerprint(database):
        tables = sql("SELECT table_name FROM information_schema.tables "
                     "WHERE table_schema='public' AND table_type='BASE TABLE' ORDER BY table_name",
                     database=database).splitlines()
        require(tables, f"{mode}: restored database contains no public tables")
        selects = []
        for table in tables:
            require(re.fullmatch(r"[a-z_][a-z0-9_]*", table) is not None,
                    f"unexpected table name in restore verification: {table!r}")
            identifier = '"' + table.replace('"', '""') + '"'
            selects.append(
                f"SELECT '{table}'::text AS table_name, count(*)::text AS row_count, "
                "md5(COALESCE(string_agg(to_jsonb(source_row)::text, E'\\n' "
                f"ORDER BY to_jsonb(source_row)::text), '')) AS row_digest FROM public.{identifier} AS source_row"
            )
        query = "SELECT string_agg(table_name || ':' || row_count || ':' || row_digest, '|' ORDER BY table_name) FROM (" \
            + " UNION ALL ".join(selects) + ") fingerprints"
        return sql(query, database=database)

    def sequence_fingerprint(database):
        return sql("SELECT COALESCE(string_agg(schemaname || '.' || sequencename || ':' || "
                   "COALESCE(last_value::text, 'NULL'), '|' ORDER BY schemaname, sequencename), '') "
                   "FROM pg_sequences WHERE schemaname='public'", database=database)

    def object_request(bucket, key, *options, error=None):
        target = (cfg["OBJECT_STORAGE_ENDPOINT"].rstrip("/") + "/" + quote(bucket, safe="") + "/" + quote(key, safe="/"))
        return run("curl", "-qfsS", "--max-time", "30", "--aws-sigv4",
                   f"aws:amz:{cfg['OBJECT_STORAGE_REGION']}:s3", "--user",
                   f"{cfg['OBJECT_STORAGE_ACCESS_KEY']}:{cfg['OBJECT_STORAGE_SECRET_KEY']}",
                   *options, target, env=host_env, error=error, timeout=60)

    with tempfile.TemporaryDirectory(prefix="chaimir-db-restore-") as work:
        workdir = Path(work)
        fixture_key = f"acceptance/backup-restore/{secrets.token_hex(8)}.txt"
        fixture_body = f"backup restore fixture {mode} {secrets.token_hex(8)}\n".encode()
        fixture_path = workdir / "object-fixture.txt"
        fixture_path.write_bytes(fixture_body)
        object_request(cfg["OBJECT_STORAGE_BUCKET_CODE"], fixture_key,
                       "--upload-file", str(fixture_path))

        original_fingerprint = database_fingerprint(cfg["PG_DATABASE"])
        original_sequences = sequence_fingerprint(cfg["PG_DATABASE"])
        mounts = f"type=bind,source={cron_binary},target=/app/cron,readonly"
        run(*docker, "run", "--rm", "--pull=never", *network, "--read-only", "--cap-drop=ALL",
            "--security-opt=no-new-privileges", "--user=65532:65532", "--tmpfs",
            "/tmp:rw,noexec,nosuid,size=256m,mode=1777", "--mount", mounts,
            "--entrypoint", "/app/cron", *env_flags, postgres_image, "--task=backup",
            env={**host_env, **backup_env}, timeout=240)

        record_id, storage_ref = sql("SELECT id, storage_ref FROM backup_record WHERE storage_ref LIKE 's3://%' "
                                     "ORDER BY started_at DESC, id DESC LIMIT 1").split("|", 1)
        match = re.fullmatch(r"s3://([^/]+)/(.+)", storage_ref)
        require(match is not None, f"{mode}: successful backup must record a manifest reference: {storage_ref!r}")

        def download(bucket, key, destination):
            object_request(bucket, key, "--output", str(destination))
            return destination.read_bytes()

        manifest_path = workdir / "manifest.json"
        manifest_bytes = download(match.group(1), match.group(2), manifest_path)
        manifest = json.loads(manifest_bytes)
        require(manifest.get("version") == 1 and manifest.get("batch") == "backup-" + record_id,
                f"{mode}: backup manifest version or batch identity is invalid")
        database = manifest.get("database", {})
        database_ref = f"s3://{database.get('bucket', '')}/{database.get('key', '')}"
        require(database.get("key") != match.group(2) and
                database_ref == database.get("object_ref") and database.get("size_bytes", 0) > 0,
                f"{mode}: backup manifest database reference does not match backup_record")
        bucket_summary = next((bucket for bucket in manifest.get("object_buckets", [])
                               if bucket.get("source_bucket") == cfg["OBJECT_STORAGE_BUCKET_CODE"]), None)
        require(bucket_summary is not None and bucket_summary.get("object_count", 0) > 0,
                f"{mode}: manifest omitted the test code object")

        dump_path = workdir / "postgres.dump"
        dump_bytes = download(database["bucket"], database["key"], dump_path)
        require(len(dump_bytes) == database["size_bytes"], f"{mode}: database dump size differs from manifest")
        backup_object_key = bucket_summary["dest_prefix"].rstrip("/") + "/" + fixture_key
        restored_object = workdir / "restored-object.txt"
        require(download(cfg["OBJECT_STORAGE_BUCKET_BACKUP"], backup_object_key, restored_object) == fixture_body,
                f"{mode}: mirrored code object differs from its source")

        restore_database = f"restore_{mode}_{secrets.token_hex(4)}"
        sql(f'CREATE DATABASE "{restore_database}"', database="postgres")
        restore_env = {
            "PGHOST": pg_host,
            "PGPORT": cfg["PG_PORT"],
            "PGUSER": cfg["PG_PRIV_USER"],
            "PGPASSWORD": cfg["PG_PRIV_PASSWORD"],
            "PGSSLMODE": cfg["PG_SSLMODE"],
        }
        restore_flags = [flag for key in restore_env for flag in ("--env", key)]
        run(*docker, "run", "--rm", "--pull=never", *network, "--read-only", "--cap-drop=ALL",
            "--security-opt=no-new-privileges", "--user=65532:65532", "--mount",
            f"type=bind,source={dump_path},target=/restore/postgres.dump,readonly",
            "--tmpfs", "/tmp:rw,noexec,nosuid,size=16m,mode=1777", "--entrypoint", "pg_restore",
            *restore_flags, postgres_image, "--exit-on-error", "--no-owner", "--no-privileges",
            "--no-password", "--host", pg_host, "--port", cfg["PG_PORT"], "--username",
            cfg["PG_PRIV_USER"], "--dbname", restore_database, "/restore/postgres.dump",
            env={**host_env, **restore_env}, timeout=240)

        restored_fingerprint = database_fingerprint(restore_database)
        restored_sequences = sequence_fingerprint(restore_database)
        require(restored_fingerprint == original_fingerprint,
                f"{mode}: pg_restore did not reproduce all public table contents")
        require(restored_sequences == original_sequences,
                f"{mode}: pg_restore did not reproduce public sequence positions")

        migrate("migrate-and-seed", PG_DATABASE=restore_database)
        force_gaps = sql("SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace "
                         "WHERE n.nspname='public' AND c.relkind='r' AND c.relrowsecurity AND NOT c.relforcerowsecurity",
                         database=restore_database)
        require(force_gaps == "0", f"{mode}: restored database lost FORCE ROW LEVEL SECURITY")
        owner_rows = sql(f"BEGIN; SET LOCAL ROLE chaimir_app; SET LOCAL app.tenant_id='{SCHOOL_ID}'; "
                         f"SELECT count(*) FROM account WHERE tenant_id={SCHOOL_ID}; ROLLBACK",
                         database=restore_database).splitlines()
        expected_visible = sql(f"SELECT count(*) FROM account WHERE tenant_id={SCHOOL_ID}", database=restore_database)
        require(expected_visible in owner_rows, f"{mode}: restored application role cannot read its tenant")
        foreign_rows = sql(f"BEGIN; SET LOCAL ROLE chaimir_app; SET LOCAL app.tenant_id='910000000000000099'; "
                           f"SELECT count(*) FROM account WHERE tenant_id={SCHOOL_ID}; ROLLBACK",
                           database=restore_database).splitlines()
        require("0" in foreign_rows, f"{mode}: restored application role crossed tenant RLS")

        object_request(cfg["OBJECT_STORAGE_BUCKET_CODE"], fixture_key, "-X", "DELETE")
        object_request(cfg["OBJECT_STORAGE_BUCKET_CODE"], fixture_key, "-f", error="404")
        object_request(cfg["OBJECT_STORAGE_BUCKET_CODE"], fixture_key, "--upload-file", str(restored_object))
        require(download(cfg["OBJECT_STORAGE_BUCKET_CODE"], fixture_key, workdir / "recovered-object.txt") == fixture_body,
                f"{mode}: restored code object differs from its original bytes")
    print(f"{mode}: current cron pg_dump, RustFS manifest/object recovery, PostgreSQL 19 pg_restore, "
          "all public row fingerprints/sequences, and restored-DB app role/RLS passed", flush=True)


def verify_database(args, host_env, cfg, psql, postgres_image, mode):
    cfg = {**cfg, "PG_DATABASE": f"bootstrap_{mode}", "DEPLOY_MODE": mode,
           "SCHOOL_TENANT_ID": SCHOOL_ID if mode == "school" else ""}
    for key in ("CODE", "ATTACHMENT", "REPORT", "BACKUP"):
        cfg[f"OBJECT_STORAGE_BUCKET_{key}"] += f"-{mode}"

    def sql_connection(*, database=None, application=False):
        username = cfg["PG_USER" if application else "PG_PRIV_USER"]
        password = cfg["PG_PASSWORD" if application else "PG_PRIV_PASSWORD"]
        command = (*psql, "-XAtw", "-h", "127.0.0.1", "-p", "5432", "-U", username,
                   "-d", database or cfg["PG_DATABASE"], "-v", "ON_ERROR_STOP=1")
        env = {**host_env, "PGPASSWORD": password, "PGSSLMODE": cfg["PG_SSLMODE"], "PGCLIENTENCODING": "UTF8"}
        return command, env

    def sql(query, *, database=None, application=False, error=None):
        command, env = sql_connection(database=database, application=application)
        return run(*command, "-c", query, env=env, error=error)

    def migrate(command, error=None, **overrides):
        # The migration binary enforces PG_MIGRATION_TIMEOUT_SECONDS=300. Keep
        # the harness timeout above that budget so a slow isolated PostgreSQL
        # start or lock wait is reported by the binary instead of Python.
        run(args.migrate, command, env={**host_env, **cfg, **overrides}, error=error, timeout=360)

    sql(f"CREATE DATABASE {cfg['PG_DATABASE']}", database="postgres")
    require(sql("SELECT ssl FROM pg_stat_ssl WHERE pid = pg_backend_pid()") == "t", "PostgreSQL must use TLS")
    migrate("migrate-and-seed")
    if args.cron and mode == "school":
        command, env = sql_connection()
        with ThreadPoolExecutor(max_workers=1) as workers, subprocess.Popen(
            [*command, "-q"], env=env, text=True, encoding="utf-8", stdin=subprocess.PIPE,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        ) as holder:
            try:
                holder.stdin.write("SELECT pg_try_advisory_lock(hashtext('chaimir.snowflake.maintenance'), 1022), "
                                   "pg_try_advisory_lock(hashtext('chaimir.snowflake.maintenance'), 1023);\n")
                holder.stdin.flush()
                require(workers.submit(holder.stdout.readline).result(timeout=10).strip() == "t|t",
                        "maintenance test must hold both dedicated node locks")
                migrate("migrate-and-seed", error="运维节点 1022 已有任务运行")
                run(args.cron, "--task=backup", env={**host_env, **cfg}, error="运维节点 1023 已有任务运行")
                require(sql("SELECT count(*) FROM backup_record") == "0", "a rejected backup created a result")
                holder.communicate("\\q\n", timeout=10)
                require(holder.returncode == 0, "maintenance lock holder failed to close")
            finally:
                if holder.poll() is None:
                    holder.kill()
                    holder.wait(timeout=5)
        # The seed has the node lock before it connects to object storage. Keep that
        # request pending while PostgreSQL closes only this fixture's lock session.
        with listen() as objects, subprocess.Popen(
            [args.migrate, "migrate-and-seed"], env={**host_env, **cfg,
                "OBJECT_STORAGE_ENDPOINT": f"http://127.0.0.1:{objects.getsockname()[1]}"},
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, encoding="utf-8",
        ) as seed:
            try:
                objects.settimeout(20)
                with objects.accept()[0]:
                    lock = ("locktype = 'advisory' AND granted AND objsubid = 2 AND objid = 1022 "
                            "AND classid = hashtext('chaimir.snowflake.maintenance')::oid "
                            "AND database = (SELECT oid FROM pg_database WHERE datname = current_database())")
                    require(sql(f"SELECT pg_terminate_backend(pid) FROM pg_locks WHERE {lock}") == "t",
                            "the blocked seed must hold its own PostgreSQL session lock")
                    output, _ = seed.communicate(timeout=8)
                    require(seed.returncode != 0 and "运维节点锁连接中断" in output,
                            "a lost lock must cancel the active seed before the 30-second object storage deadline")
                    require(sql("SELECT pg_try_advisory_lock(hashtext('chaimir.snowflake.maintenance'), 1022)") == "t",
                            "the next seed must be able to acquire the released node")
            finally:
                if seed.poll() is None:
                    seed.kill()
                    seed.wait(timeout=5)
        print("Concurrent seed and backup were rejected before ID allocation; losing the PostgreSQL lock cancelled the active seed and released its node", flush=True)
    verify_sqlc_queries(sql_connection())
    if mode == "school":
        require(sql("SELECT id, code, deploy_mode FROM tenant") == f"{SCHOOL_ID}|{SCHOOL_CODE}|2", "school tenant")
        require(sql("SELECT tenant_id, name, must_change_pwd FROM account") == f"{SCHOOL_ID}|bootstrap|t", "school admin")
        require(sql("SELECT base_identity, is_school_admin FROM account") == "2|t", "school admin authorization")
        require(sql("SELECT tenant_id FROM tenant_provision_outbox") == SCHOOL_ID, "school provisioning event")
        require(sql("SELECT tenant_id, action FROM audit_log") == f"{SCHOOL_ID}|tenant.bootstrap", "school bootstrap audit")
        require(sql("SELECT count(*) FROM platform_admin") == "0", "school mode must not bootstrap a platform admin")
        snapshot = ("SELECT id, password_hash FROM account WHERE name = 'bootstrap'; "
                    "SELECT tenant_id FROM tenant_provision_outbox; SELECT id FROM audit_log WHERE action = 'tenant.bootstrap'")
        before = sql(snapshot)
        migrate("migrate-and-seed", BOOTSTRAP_ADMIN_PASSWORD="New!7" + secrets.token_hex(16))
        migrate("migrate-and-seed", "初始化学校信息", BOOTSTRAP_SCHOOL_TENANT_CODE="conflicting-school")
    else:
        require(sql("SELECT username FROM platform_admin") == "bootstrap", "SaaS platform admin")
        require(sql("SELECT count(*) FROM tenant") == "0", "SaaS must not bootstrap a school tenant")
        snapshot = "SELECT id, password_hash FROM platform_admin"
        before = sql(snapshot)
        migrate("migrate-and-seed", BOOTSTRAP_PLATFORM_ADMIN_PASSWORD="New!7" + secrets.token_hex(16))
    require(sql(snapshot) == before, f"{mode}: rerun/conflict changed existing bootstrap state")

    sql("GRANT SELECT (frozen_ranking), UPDATE (archived_ranking) ON contest TO chaimir_maintenance_contest")
    migrate("migrate-and-seed")

    verify_runtime_attestation_cycle(sql, migrate, cfg, sql_connection(application=True))
    verify_composition_prepull_storage(sql)

    identity_role = "SET LOCAL ROLE chaimir_maintenance_identity; "
    for table in ("account", "activation_code", "audit_log", "auth_session", "organization_unit"):
        expected_insert = "f" if table in ("auth_session", "organization_unit") else "t"
        expected_delete = "t" if table == "activation_code" else "f"
        rights = sql(identity_role + f"SELECT has_table_privilege('{table}', 'SELECT'), "
                     f"has_table_privilege('{table}', 'INSERT'), "
                     f"has_any_column_privilege('{table}', 'UPDATE,REFERENCES'), "
                     f"has_table_privilege('{table}', 'DELETE,TRUNCATE,TRIGGER')")
        require(rights.splitlines()[-1] == f"t|{expected_insert}|f|{expected_delete}",
                f"{mode}: unexpected identity platform access to {table}")
    sql(identity_role + "UPDATE audit_log SET action = 'ci-rewrite' WHERE false",
        error="permission denied for table audit_log")
    sql(identity_role + "UPDATE auth_session SET status = 2 WHERE false",
        error="permission denied for table auth_session")
    sms_cleanup_rights = sql(identity_role + "SELECT has_table_privilege('sms_code', 'SELECT'), "
                              "has_table_privilege('sms_code', 'INSERT'), "
                              "has_table_privilege('sms_code', 'UPDATE'), "
                              "has_table_privilege('sms_code', 'DELETE'), "
                              "has_table_privilege('sms_code', 'TRUNCATE')")
    require(sms_cleanup_rights.splitlines()[-1] == "t|f|f|t|f",
            f"{mode}: identity maintenance may read and batch-delete expired SMS state only")
    activation_cleanup_rights = sql(identity_role + "SELECT has_table_privilege('activation_code', 'SELECT'), "
                                    "has_table_privilege('activation_code', 'INSERT'), "
                                    "has_table_privilege('activation_code', 'UPDATE'), "
                                    "has_table_privilege('activation_code', 'DELETE'), "
                                    "has_table_privilege('activation_code', 'TRUNCATE')")
    require(activation_cleanup_rights.splitlines()[-1] == "t|t|f|t|f",
            f"{mode}: identity maintenance may issue and batch-delete activation codes without update/truncate")
    provision = sql("BEGIN; " + identity_role + """
WITH candidate AS (SELECT tenant_id FROM tenant_provision_outbox WHERE status = 1 LIMIT 1 FOR UPDATE SKIP LOCKED),
claimed AS (UPDATE tenant_provision_outbox o SET status = 2, lease_token = 'ci-provision',
            lease_until = now() + interval '1 minute' FROM candidate c WHERE o.tenant_id = c.tenant_id RETURNING o.tenant_id,
            (SELECT deploy_mode FROM tenant WHERE id = o.tenant_id) AS deploy_mode)
SELECT coalesce(string_agg(tenant_id::text || ':' || deploy_mode::text, ','), '-') FROM claimed;
ROLLBACK;
""")
    require((f"{SCHOOL_ID}:2" if mode == "school" else "-") in provision.splitlines(),
            f"{mode}: identity maintenance must project the authoritative tenant deployment mode from its provisioning outbox")

    sandbox_role = "SET LOCAL ROLE chaimir_maintenance_sandbox; "
    for table, operations in (
        ("runtime", "t|t|t|f"), ("tool", "t|t|t|f"), ("sandbox_composition", "t|t|f|f"),
        ("runtime_image", "t|t|t|f"), ("runtime_verification", "t|t|t|f"),
        ("runtime_readiness", "t|f|f|f"), ("runtime_image_readiness", "t|f|f|f"),
        ("sandbox_composition_prepull", "t|t|t|t"),
        ("sandbox", "t|f|t|f"), ("sandbox_lifecycle_outbox", "t|f|t|f"),
        ("sandbox_access_grant", "t|f|f|f"),
        ("tenant_quota", "t|f|f|f"), ("audit_log", "f|t|f|f"),
    ):
        rights = sql(sandbox_role + f"SELECT has_any_column_privilege('{table}', 'SELECT'), "
                     f"has_any_column_privilege('{table}', 'INSERT'), "
                     f"has_any_column_privilege('{table}', 'UPDATE'), "
                     f"has_table_privilege('{table}', 'DELETE')")
        require(rights.splitlines()[-1] == operations, f"{mode}: unexpected sandbox maintenance access to {table}")
    catalog = sql("BEGIN; " + sandbox_role + """
WITH locked AS (SELECT id FROM runtime ORDER BY id LIMIT 1 FOR UPDATE)
SELECT 'runtime-locked' FROM locked;
INSERT INTO audit_log (id, tenant_id, actor_id, actor_role, action, target_type, detail)
VALUES (1, NULL, 0, 1, 'ci.sandbox.catalog', 'runtime', '{}');
ROLLBACK;
""")
    require({"runtime-locked", "INSERT 0 1"} <= set(catalog.splitlines()),
            f"{mode}: sandbox maintenance must lock the seeded runtime and append platform audit")

    judge_role = "SET LOCAL ROLE chaimir_maintenance_judge; "
    verify_maintenance_rights(sql, judge_role, mode, "judge", (
        ("judger", "t|t|t|f"), ("judge_task", "t|f|t|f"),
        ("judge_event_outbox", "t|t|t|f"), ("audit_log", "f|t|f|f"),
    ))
    sim_role = "SET LOCAL ROLE chaimir_maintenance_sim; "
    for table in ("sim_package", "sim_package_review"):
        sql(sim_role + f"DELETE FROM {table} WHERE false", error=f"permission denied for table {table}")
    require(sql(sim_role + "SELECT has_any_column_privilege('audit_log', 'SELECT,UPDATE,REFERENCES'), "
                "has_table_privilege('audit_log', 'DELETE,TRUNCATE,TRIGGER')").splitlines()[-1] == "f|f",
            f"{mode}: M4 maintenance must not read or modify existing audit records")
    preview = sql("BEGIN; " + sim_role + """
INSERT INTO sim_package (id, code, version, name, category, max_nodes, max_tick, max_events, bundle_key, bundle_hash,
                         entry, backend_adapter, author_type, author_id, status)
VALUES (1, 'teacher_1__ci', '1.0.0', 'CI fixture', 'other', 1, 100, 100, 'fixture', decode(repeat('ab', 32), 'hex'), 'index.js', 'fixture', 2, 1, 2);
INSERT INTO sim_package_review (id, package_id, submitter_id, result) VALUES (1, 1, 1, 1);
WITH candidate AS (
    SELECT r.id FROM sim_package_review r JOIN sim_package p ON p.id = r.package_id
    WHERE r.id = 1 AND r.result = 1 AND p.status = 2 FOR UPDATE OF r SKIP LOCKED
)
UPDATE sim_package_review r SET preview_lease_token = 'ci-preview', preview_lease_until = now() + interval '1 minute', preview_attempt_count = r.preview_attempt_count + 1
FROM candidate c WHERE r.id = c.id RETURNING r.preview_lease_token;
SELECT id FROM sim_package WHERE id = 1 FOR UPDATE;
UPDATE sim_package_review SET result = 2, reviewer_id = 1, reviewed_at = clock_timestamp(), preview_lease_token = '', preview_lease_until = NULL WHERE id = 1 AND result = 1 RETURNING result;
UPDATE sim_package SET status = 3 WHERE id = 1 AND status = 2 RETURNING status;
INSERT INTO audit_log (id, tenant_id, actor_id, actor_role, action, target_type, detail)
VALUES (1, NULL, 1, 1, 'sim.package.approve', 'sim_package', '{}');
ROLLBACK;
""")
    require(preview.splitlines()[-9:] == ["ci-preview", "UPDATE 1", "1", "2", "UPDATE 1", "3", "UPDATE 1",
                                        "INSERT 0 1", "ROLLBACK"],
            f"{mode}: M4 maintenance must retain submission, locked preview and publication with audit access")

    experiment_role = "SET LOCAL ROLE chaimir_maintenance_experiment; "
    verify_maintenance_rights(sql, experiment_role, mode, "experiment", (
        ("experiment_instance", "t|f|t|f"), ("experiment_event_outbox", "t|f|t|f"),
    ))
    require(sql(experiment_role + "SELECT has_any_column_privilege('audit_log', 'INSERT')").splitlines()[-1] == "f",
            f"{mode}: M7 maintenance must not append audit records")
    grade_role = "SET LOCAL ROLE chaimir_maintenance_grade; "
    verify_maintenance_rights(sql, grade_role, mode, "grade", (
        ("grade_lock_outbox", "t|f|t|f"), ("academic_warning", "t|f|t|f"), ("audit_log", "f|f|f|f"),
    ))
    notify_role = "SET LOCAL ROLE chaimir_maintenance_notify; "
    verify_maintenance_rights(sql, notify_role, mode, "notify", (
        ("notification", "t|f|t|f"), ("system_announcement", "t|t|f|f"),
        ("announcement_read", "t|f|f|f"), ("audit_log", "f|t|f|f"),
    ))
    platform_notice = sql("BEGIN; " + notify_role + """
INSERT INTO system_announcement (id, title, content, publisher_id)
VALUES (1, 'CI notice', 'CI content', 1)
RETURNING CASE WHEN tenant_id IS NULL THEN 1 WHEN target_roles IS NULL THEN 2 ELSE 3 END::smallint;
INSERT INTO audit_log (id, tenant_id, actor_id, actor_role, action, target_type, target_id, detail)
VALUES (1, NULL, 1, 1, 'notify.announcement.publish', 'system_announcement', 1, '{}');
SELECT a.title, r.account_id IS NOT NULL
FROM system_announcement a LEFT JOIN announcement_read r
ON r.announcement_id = a.id AND r.tenant_id = 0 AND r.account_id = 1
WHERE a.id = 1 AND a.tenant_id IS NULL;
ROLLBACK;
""")
    require(platform_notice.splitlines()[-5:] == ["1", "INSERT 0 1", "INSERT 0 1", "CI notice|f", "ROLLBACK"],
            f"{mode}: M10 must publish and list a platform announcement and append audit in the same transaction")
    teaching_role = "SET LOCAL ROLE chaimir_maintenance_teaching; "
    verify_maintenance_rights(sql, teaching_role, mode, "teaching", (
        ("course", "t|f|t|f"), ("chapter", "t|f|f|f"), ("lesson", "t|f|t|f"),
        ("assignment", "t|f|f|f"), ("assignment_item", "t|f|f|f"),
        ("submission_judge_outbox", "t|f|t|f"), ("teaching_grade_event_outbox", "t|f|t|f"),
    ))
    allowed = sql(teaching_role + "SELECT current_user, has_table_privilege('audit_log', 'INSERT'); "
                  "SELECT count(*) FROM (SELECT id FROM course WHERE false FOR SHARE) AS locked; "
                  "SELECT count(*) FROM (SELECT id FROM lesson WHERE false FOR UPDATE) AS locked; "
                  "SELECT count(*) FROM course c JOIN chapter ch ON ch.tenant_id = c.tenant_id AND ch.course_id = c.id "
                  "WHERE false; "
                  "SELECT count(*) FROM assignment a JOIN assignment_item i "
                  "ON i.tenant_id = a.tenant_id AND i.assignment_id = a.id WHERE false; "
                  "WITH advanced AS (UPDATE course SET ended_event_pending_at = NULL WHERE false RETURNING id) "
                  "SELECT count(*) FROM advanced; "
                  "WITH claimed AS (UPDATE submission_judge_outbox SET status = 2 WHERE false RETURNING submission_id) "
                  "SELECT count(*) FROM claimed; "
                  "WITH claimed AS (UPDATE teaching_grade_event_outbox SET status = 2 WHERE false RETURNING revision) "
                  "SELECT count(*) FROM claimed")
    require(allowed.splitlines()[-8:] == ["chaimir_maintenance_teaching|f"] + ["0"] * 7,
            f"{mode}: M6 maintenance must retain source locks and queue access, without audit inserts")
    require(sql(teaching_role + "SELECT has_table_privilege('submission','SELECT'), "
                "has_column_privilege('submission','id','SELECT'), "
                "has_column_privilege('submission','student_id','SELECT')").splitlines()[-1] == "f|t|t",
            "M6 dispatch may read submission identity and student through column grants only")
    for column in ("content_ref", "manual_score", "comment"):
        sql(teaching_role + f"SELECT {column} FROM submission WHERE false", error="permission denied for table submission")
    contest_role = "SET LOCAL ROLE chaimir_maintenance_contest; "
    verify_maintenance_rights(sql, contest_role, mode, "contest", (
        ("team", "t|f|f|f"), ("team_member", "t|f|f|f"), ("solve_submission", "t|f|f|f"),
        ("contest_access_grant", "t|f|f|f"), ("battle_rating", "t|f|f|f"), ("contest_ladder", "t|f|f|f"), ("cheat_record", "t|f|f|f"),
        ("contest_safety_notification", "t|f|f|f"),
        ("contest", "t|f|t|f"), ("battle_match", "t|f|t|f"),
        ("vuln_source", "t|t|t|f"), ("audit_log", "f|t|f|f"),
    ))
    for column in ("frozen_ranking", "frozen_at", "archived_ranking", "archived_at"):
        rights = sql(contest_role + f"SELECT has_column_privilege('contest', '{column}', 'SELECT'), "
                     f"has_column_privilege('contest', '{column}', 'UPDATE')")
        require(rights.splitlines()[-1] == "f|f", f"{mode}: maintenance must not access {column}")
        sql(contest_role + f"SELECT {column} FROM contest WHERE false", error="permission denied for table contest")
        sql(contest_role + f"UPDATE contest SET {column} = NULL WHERE false", error="permission denied for table contest")
    sql(contest_role + "UPDATE contest SET name = name WHERE false", error="permission denied for table contest")
    allowed = sql(contest_role + "SELECT current_user, has_table_privilege('audit_log', 'INSERT'); "
                  "SELECT count(*) FROM team_member tm JOIN team t ON t.tenant_id = tm.tenant_id AND t.id = tm.team_id "
                  "JOIN contest c ON c.tenant_id = t.tenant_id AND c.id = t.contest_id "
                  "LEFT JOIN contest_ladder l ON l.tenant_id = t.tenant_id AND l.contest_id = t.contest_id AND l.team_id = t.id "
                  "WHERE NOT EXISTS (SELECT 1 FROM cheat_record cr WHERE cr.tenant_id = t.tenant_id "
                  "AND cr.contest_id = t.contest_id AND cr.team_id = t.id AND cr.action = 3); "
                  "SELECT (SELECT count(*) FROM contest_access_grant), (SELECT count(*) FROM solve_submission); "
                  "WITH candidates AS (SELECT id FROM battle_match WHERE false FOR UPDATE SKIP LOCKED), "
                  "claimed AS (UPDATE battle_match m SET status = 2 FROM candidates x WHERE m.id = x.id RETURNING m.id) "
                  "SELECT count(*) FROM claimed; "
                  "WITH candidates AS (SELECT id FROM contest WHERE false FOR UPDATE SKIP LOCKED), "
                  "claimed AS (UPDATE contest c SET status = 5 FROM candidates x WHERE c.id = x.id RETURNING c.id) "
                  "SELECT count(*) FROM claimed")
    require(allowed.splitlines()[-5:] == ["chaimir_maintenance_contest|t", "0", "0|0", "0", "0"],
            f"{mode}: M8 maintenance must retain contest records and claims")
    shared_source = sql("BEGIN; " + contest_role + """
INSERT INTO vuln_source (id, type, name, default_level) VALUES (1, 1, 'CI source', 1);
SELECT name FROM vuln_source WHERE tenant_id IS NULL AND id = 1 FOR UPDATE;
INSERT INTO vuln_source (id, type, name, default_level) VALUES (1, 1, 'CI updated source', 1)
ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name
WHERE vuln_source.tenant_id IS NOT DISTINCT FROM EXCLUDED.tenant_id RETURNING name;
INSERT INTO audit_log (id, actor_id, actor_role, action, target_type, target_id, detail)
VALUES (1, 1, 1, 'contest.vuln_source.upsert', 'vuln_source', 1, '{}');
ROLLBACK;
""")
    require(shared_source.splitlines()[-6:] == ["INSERT 0 1", "CI source", "CI updated source",
                                               "INSERT 0 1", "INSERT 0 1", "ROLLBACK"],
            f"{mode}: M8 must create and edit the shared catalog and append audit in the same transaction")
    admin_role = "SET LOCAL ROLE chaimir_maintenance_admin; "
    verify_maintenance_rights(sql, admin_role, mode, "admin", (
        ("alert_rule", "t|t|t|f"),
        ("platform_statistics", "t|t|t|f"), ("alert_event", "t|f|t|f"),
        ("backup_record", "t|t|f|f"), ("transfer_task", "t|t|f|f"), ("audit_log", "f|t|f|f"),
    ))
    verify_maintenance_rights(sql, "SET LOCAL ROLE chaimir_maintenance_transfer; ", mode, "transfer", (
        ("transfer_task", "t|f|t|f"),
    ))
    # The authorized input and task are one record; transfer alone owns its state transition.
    platform_admin_id = sql("SELECT id FROM platform_admin ORDER BY id LIMIT 1") or "1"
    require(re.fullmatch(r"[1-9][0-9]{0,18}", platform_admin_id) is not None
            and int(platform_admin_id) <= 9223372036854775807,
            f"{mode}: platform administrator probe id is invalid")
    probe_admin = "" if sql("SELECT count(*) FROM platform_admin") != "0" else (
        f"INSERT INTO platform_admin (id, username, password_hash, name, status) "
        f"VALUES ({platform_admin_id}, '__database_bootstrap_probe__', 'probe', 'Database bootstrap probe', 1);\n")
    allowed = sql(f"""
BEGIN;
{probe_admin}SET LOCAL ROLE chaimir_maintenance_admin;
INSERT INTO transfer_task (id, account_id, subject, status, max_attempts, input)
VALUES (1, {platform_admin_id}, 'admin.audit_export', 1, 2, '{{"Action":"ci.export"}}') RETURNING tenant_id IS NULL;
INSERT INTO audit_log (id, actor_id, actor_role, action, target_type, detail)
VALUES (1, {platform_admin_id}, 1, 'admin.audit.export', 'audit_log', '{{"transfer_task_id":1}}');
SELECT count(*) FROM (SELECT id FROM alert_event WHERE false FOR UPDATE SKIP LOCKED) AS due;
WITH claimed AS (UPDATE alert_event SET notify_lease_token = 1 WHERE false RETURNING id)
SELECT count(*) FROM claimed;
SELECT (SELECT count(*) FROM alert_rule), (SELECT count(*) FROM platform_statistics), (SELECT count(*) FROM backup_record);
SET LOCAL ROLE chaimir_maintenance_transfer;
UPDATE transfer_task SET status = 2, attempt_count = 1, lease_token = 'probe', lease_until = now() + interval '1 minute'
WHERE id = 1 AND tenant_id IS NULL AND status = 1 RETURNING status;
ROLLBACK;
""")
    expected_allowed = (["BEGIN"] + (["INSERT 0 1"] if probe_admin else []) +
                        ["SET", "t", "INSERT 0 1", "INSERT 0 1", "0", "0", "0|0|0",
                         "SET", "2", "UPDATE 1", "ROLLBACK"])
    require(allowed.splitlines() == expected_allowed,
            f"{mode}: platform export creation or transfer state transition lost database privileges")
    admin_writes = sql("BEGIN; " + admin_role + """
INSERT INTO alert_rule (id, tenant_id, name, metric, operator, threshold, duration_seconds, level)
VALUES (1, NULL, 'CI rule', 'transfer.failed_count', 'gt', 0, 0, 1);
UPDATE alert_rule SET revision = revision + 1 WHERE id = 1 RETURNING revision;
INSERT INTO platform_statistics (stat_date, tenant_count, account_count, active_account_count,
    course_count, active_course_count, experiment_count, active_instance_count, contest_count,
    active_contest_count, active_sandbox_count, learning_duration_sec)
VALUES (current_date, 1, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0);
INSERT INTO platform_statistics (stat_date, tenant_count, account_count, active_account_count,
    course_count, active_course_count, experiment_count, active_instance_count, contest_count,
    active_contest_count, active_sandbox_count, learning_duration_sec)
VALUES (current_date, 1, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0)
ON CONFLICT (tenant_id, stat_date) DO UPDATE SET account_count = EXCLUDED.account_count
RETURNING account_count;
INSERT INTO backup_record (id, storage_ref, status, started_at, finished_at)
VALUES (1, '', 2, now(), now()) RETURNING status;
ROLLBACK;
""")
    require(admin_writes.splitlines()[-9:] == ["INSERT 0 1", "2", "UPDATE 1", "INSERT 0 1", "1",
                                                    "INSERT 0 1", "2", "INSERT 0 1", "ROLLBACK"],
            f"{mode}: M9 must retain rule revision, statistics upsert and backup append")
    require(sql("SELECT (SELECT count(*) FROM transfer_task WHERE id = 1), "
                "(SELECT count(*) FROM audit_log WHERE id = 1)") == "0|0",
            f"{mode}: rolling back a platform export must not leave task input or audit rows")
    require(sql("SELECT has_table_privilege('alert_evaluation', 'SELECT'), "
                "has_table_privilege('alert_evaluation', 'INSERT'), "
                "has_table_privilege('alert_evaluation', 'UPDATE')", application=True) == "t|t|t",
            f"{mode}: alert evaluation must remain writable in school RLS transactions")
    for module, tables in (
        ("identity", ("sso_config",
                      "import_batch")),
        ("judge", ("judge_result",)),
        ("sim", ("sim_session", "sim_action_log")),
        ("experiment", ("experiment", "experiment_group", "group_member", "checkpoint_result", "experiment_report")),
        ("grade", ("grade_level_config", "semester", "grade_review", "grade_appeal",
                   "grade_update_cursor", "transcript_record")),
        ("notify", ("notification_preference",)),
        ("teaching", ("transfer_task", "course_member", "submission_draft", "lesson_progress", "discussion_post",
                      "announcement", "course_grade", "course_experiment_source",
                      "course_experiment_score")),
        ("contest", ("contest_problem", "vuln_problem")),
        ("admin", ("alert_evaluation",)),
        ("transfer", ("audit_log",)),
    ):
        role_sql = f"SET LOCAL ROLE chaimir_maintenance_{module}; "
        for table in tables:
            sql(role_sql + f"SELECT 1 FROM {table} LIMIT 1", error=f"permission denied for table {table}")
            rights = sql(role_sql + f"SELECT has_any_column_privilege('{table}', 'SELECT,INSERT,UPDATE,REFERENCES'), "
                         f"has_table_privilege('{table}', 'DELETE,TRUNCATE,TRIGGER')")
            require(rights.splitlines()[-1] == "f|f", f"{mode}: {module} maintenance has privileges on non-maintenance {table}")

    entry_role = "SET LOCAL ROLE chaimir_maintenance_contest; "
    sql(entry_role + "SELECT id,tenant_id,team_id FROM battle_entry LIMIT 1")
    sql(entry_role + "SELECT artifact_ref,artifact_hash FROM battle_entry LIMIT 1",
        error="permission denied for table battle_entry")
    require(sql(entry_role + "SELECT has_table_privilege('battle_entry','SELECT'), "
                "has_column_privilege('battle_entry','team_id','SELECT'), "
                "has_column_privilege('battle_entry','artifact_ref','SELECT')").splitlines()[-1] == "f|t|f",
            f"{mode}: contest maintenance may project entry identity without reading artifacts")

    # A listener can detect even a connect attempt without talking to either real dependency.
    if mode == "school":
        for field, value, error in (
            ("APP_ENV", "prod", "seed-acceptance 仅允许 APP_ENV=test"),
            ("BOOTSTRAP_ADMIN_PASSWORD", "weak", "BOOTSTRAP_ADMIN_PASSWORD 必须配置为符合验收账号密码强度"),
            ("SCHOOL_TENANT_ID", "7", "SCHOOL_TENANT_ID 必须为验收夹具租户"),
        ):
            with listen() as trap:
                port = str(trap.getsockname()[1])
                migrate("seed-acceptance", error, **{field: value}, PG_PORT=port,
                        OBJECT_STORAGE_ENDPOINT=f"http://127.0.0.1:{port}",
                        PG_STARTUP_TIMEOUT_SECONDS="2", OBJECT_STORAGE_PING_TIMEOUT_SECONDS="2")
                require(not select.select([trap], [], [], 0)[0], f"{field}: rejected seed accessed a dependency")

    def verify_seed():
        share_code = "GASMETER26"
        expected = f"{SCHOOL_CODE}|2" if mode == "school" else f"{SCHOOL_CODE}|1\n{ISOLATION_CODE}|1"
        tenant_modes = sql("SELECT code, deploy_mode FROM tenant ORDER BY code")
        require(tenant_modes == expected, f"acceptance tenant modes: expected {expected!r}, got {tenant_modes!r}")
        require(sql(f"SET app.tenant_id = '{SCHOOL_ID}'; SELECT count(*) FROM course", application=True)
                .splitlines()[-1] == "1", "primary tenant course visibility")
        battle_versions = sql(f"""BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
INSERT INTO battle_entry (id, tenant_id, contest_id, problem_seq, team_id, role, artifact_ref, artifact_hash, version_no)
SELECT 910000000000008999, tenant_id, contest_id, problem_seq, team_id, role, artifact_ref, artifact_hash, version_no + 1
FROM battle_entry WHERE id = 910000000000008121;
SELECT string_agg(entry.version_no::text || ':' || (entry.version_no = (
    SELECT max(latest.version_no) FROM battle_entry latest
    WHERE latest.tenant_id = entry.tenant_id AND latest.contest_id = entry.contest_id
      AND latest.problem_seq = entry.problem_seq AND latest.team_id = entry.team_id AND latest.role = entry.role
))::text, ',' ORDER BY entry.version_no)
FROM battle_entry entry
WHERE (entry.tenant_id, entry.contest_id, entry.problem_seq, entry.team_id, entry.role) = (
    SELECT tenant_id, contest_id, problem_seq, team_id, role FROM battle_entry WHERE id = 910000000000008999
);
ROLLBACK;""", application=True)
        require("1:false,2:true" in battle_versions,
                f"battle entry current version must derive from the highest immutable version: {battle_versions!r}")
        require(sql(identity_role + "SELECT s.tenant_id FROM auth_session s JOIN account a "
                    "ON a.id = s.account_id AND a.tenant_id = s.tenant_id "
                    "JOIN tenant t ON t.id = a.tenant_id WHERE s.device_info = 'acceptance-seed-revoked'")
                .splitlines()[-1] == SCHOOL_ID, "identity role must locate the seeded tenant credential")
        frozen = sql(f"""SET app.tenant_id = '{SCHOOL_ID}';
SELECT count(*) FROM (SELECT *, ('contest:' || extract(year FROM submitted_at AT TIME ZONE 'UTC')::int || ':submission:' || id)::text AS source_ref FROM solve_submission) sub
  JOIN contest_problem p ON (p.tenant_id, p.contest_id, p.seq) = (sub.tenant_id, sub.contest_id, sub.problem_seq)
  JOIN sandbox b ON b.tenant_id = sub.tenant_id AND b.id = sub.sandbox_id
  JOIN judge_task t ON t.tenant_id = sub.tenant_id AND t.id = sub.judge_task_id
  JOIN judger j ON j.id = t.judger_id
  JOIN sandbox_composition c ON c.composition_digest=b.composition_digest
  JOIN sandbox_composition jc ON jc.composition_digest=t.composition_digest
 WHERE b.composition_digest = p.composition_digest
   AND p.composition_digest = c.snapshot->>'composition_digest'
   AND t.input_snapshot->>'exec_target' <> ''
   AND t.input_snapshot->>'exec_target' = j.resource_spec->>'exec_target'
   AND jsonb_array_length(jc.snapshot->'private_sidecars') > 0
   AND t.composition_digest = j.composition_digest
   AND NOT (t.input_snapshot ?| ARRAY['composition_snapshot','execution_sidecars','judger_version','code_hash'])
   AND NOT (j.resource_spec ?| ARRAY['composition_snapshot','pending_composition'])
""", application=True)
        require(frozen.splitlines()[-1] == "1", "seeded submission must preserve its problem snapshot and catalog execution target")
        inserted = sql("BEGIN; " + identity_role + f"""
INSERT INTO activation_code (tenant_id, account_id, code_hash, expire_at)
SELECT tenant_id, account_id, decode(repeat('18', 32), 'hex'), now() + interval '1 hour'
FROM auth_session WHERE device_info = 'acceptance-seed-revoked'
RETURNING tenant_id;
INSERT INTO audit_log (id, tenant_id, actor_id, actor_role, action, target_type, detail)
VALUES (1, {SCHOOL_ID}, 0, 1, 'ci.platform.activation', 'account', '{{}}');
SELECT action FROM audit_log WHERE id = 1;
ROLLBACK;
""")
        require(SCHOOL_ID in inserted.splitlines() and "ci.platform.activation" in inserted.splitlines(),
                "identity role must create an activation code and append audit in the platform transaction")
        recycle = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
UPDATE sandbox SET status = 2, last_active_at = now() - interval '1 day'
WHERE id = 910000000000001021 AND tenant_id = {SCHOOL_ID};
INSERT INTO sandbox_lifecycle_outbox (id, tenant_id, sandbox_id, reason, trace_id, event_type, occurred_at)
SELECT 1, tenant_id, id, 'ci', 'ci-sandbox', 2, now()
FROM sandbox WHERE id = 910000000000001021 AND tenant_id = {SCHOOL_ID};
RESET ROLE;
{sandbox_role}
{sqlc_query('sandbox', 'MarkIdleSandboxes')}
SELECT tenant_id, status FROM sandbox
WHERE id = 910000000000001021 AND tenant_id = {SCHOOL_ID};
WITH candidate AS (SELECT id FROM sandbox_lifecycle_outbox WHERE id = 1 AND status = 1 FOR UPDATE SKIP LOCKED)
UPDATE sandbox_lifecycle_outbox o SET status = 2, lease_token = 'ci-sandbox', lease_until = now() + interval '1 minute'
FROM candidate c WHERE o.id = c.id RETURNING o.id, o.status;
UPDATE sandbox_lifecycle_outbox SET status = 3, lease_token = '', lease_until = NULL
WHERE id = 1 AND status = 2 AND lease_token = 'ci-sandbox' AND lease_until > clock_timestamp() RETURNING id, status;
ROLLBACK;
""")
        require({f"{SCHOOL_ID}|8", "1|2", "1|3"} <= set(recycle.splitlines()),
                "sandbox maintenance must read quota, mark an idle sandbox and claim/complete the tenant outbox row")
        judge_expiry = sql("BEGIN; " + judge_role + """
UPDATE judge_task SET status = 2, lease_until = now() - interval '1 minute'
WHERE id = (SELECT min(id) FROM judge_task);
WITH expired AS (
    SELECT id FROM judge_task WHERE status = 2 AND lease_until <= now()
    FOR UPDATE SKIP LOCKED
), failed AS (
    UPDATE judge_task t SET status = 4, lease_token = '', lease_until = NULL
    FROM expired e WHERE t.id = e.id RETURNING t.id, t.tenant_id
)
INSERT INTO judge_event_outbox (id, tenant_id, task_id, subject, payload, status)
SELECT 1, tenant_id, id, 2, '{}', 1 FROM failed RETURNING tenant_id, status;
WITH due AS (SELECT id FROM judge_event_outbox WHERE id = 1 AND status = 1 FOR UPDATE SKIP LOCKED)
UPDATE judge_event_outbox o SET status = 2, lease_token = 'ci-judge', lease_until = now() + interval '1 minute'
FROM due WHERE o.id = due.id RETURNING o.tenant_id, o.status;
UPDATE judge_event_outbox SET status = 3, lease_token = '', lease_until = NULL
WHERE id = 1 AND status = 2 AND lease_token = 'ci-judge' AND lease_until > clock_timestamp()
RETURNING tenant_id, status;
ROLLBACK;
""")
        require({f"{SCHOOL_ID}|1", f"{SCHOOL_ID}|2", f"{SCHOOL_ID}|3"} <= set(judge_expiry.splitlines()),
                "judge maintenance must expire a task, append its event and claim/complete the outbox row")
        experiment_claim = (sqlc_query("experiment", "ClaimRecyclableInstancesAcrossTenants").removesuffix(";")
                            .replace("$1", "3600").replace("$2", "3600").replace("$3", "100"))
        experiment_instance = "(SELECT aggregate_id FROM experiment_event_outbox WHERE payload->>'trace_id' = 'trace-acceptance-experiment-score')"
        experiment_touch = (sqlc_query("experiment", "TouchExperimentInstance").removesuffix(";")
                            .replace("$1", SCHOOL_ID).replace("$2", experiment_instance))
        experiment_dispatch = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
UPDATE experiment_instance SET last_active_at = now() - interval '1 day'
WHERE id = {experiment_instance};
RESET ROLE;
{experiment_role}
WITH claimed AS ({experiment_claim})
SELECT 'claimed:' || status FROM claimed WHERE id = {experiment_instance} AND tenant_id = {SCHOOL_ID};
RESET ROLE;
SET LOCAL ROLE chaimir_app;
UPDATE experiment_instance SET status = 8, last_active_at = now() - interval '1 day'
WHERE id = {experiment_instance};
WITH touched AS ({experiment_touch})
SELECT 'touch:' || (last_active_at = now() - interval '1 day')::text FROM touched;
RESET ROLE;
{experiment_role}
WITH claimed AS ({experiment_claim})
SELECT 'claimed:' || status FROM claimed WHERE id = {experiment_instance} AND tenant_id = {SCHOOL_ID};
WITH due AS (
    SELECT id FROM experiment_event_outbox WHERE payload->>'trace_id' = 'trace-acceptance-experiment-score' AND status = 1
    FOR UPDATE SKIP LOCKED
)
UPDATE experiment_event_outbox o SET status = 2, retry_count = retry_count + 1,
    lease_token = 'ci-experiment', lease_until = now() + interval '1 minute'
FROM due WHERE o.id = due.id RETURNING o.tenant_id, o.status, o.retry_count;
UPDATE experiment_event_outbox SET status = 3, lease_token = '', lease_until = NULL
WHERE payload->>'trace_id' = 'trace-acceptance-experiment-score' AND status = 2 AND lease_token = 'stale-token'
    AND lease_until > clock_timestamp();
UPDATE experiment_event_outbox SET status = 4, last_error = 'ci publication failed', lease_token = '', lease_until = NULL
WHERE payload->>'trace_id' = 'trace-acceptance-experiment-score' AND status = 2 AND lease_token = 'ci-experiment'
    AND lease_until > clock_timestamp() RETURNING tenant_id, status, retry_count;
ROLLBACK;
""")
        experiment_lines = experiment_dispatch.splitlines()
        require({"claimed:4", "touch:true", "claimed:8"} <= set(experiment_lines),
                "experiment maintenance must claim finished and recycling instances; a recycling read must not renew activity")
        require(experiment_lines[-6:] == [f"{SCHOOL_ID}|2|1", "UPDATE 1", "UPDATE 0", f"{SCHOOL_ID}|4|1",
                                          "UPDATE 1", "ROLLBACK"],
                "experiment maintenance must claim the event, reject a stale token and record retryable failure")
        grade_dispatch = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
UPDATE grade_lock_outbox SET status = 1 WHERE reason = 'acceptance_seed';
RESET ROLE;
{grade_role}
WITH due AS (SELECT revision FROM grade_lock_outbox WHERE status = 1 FOR UPDATE SKIP LOCKED)
UPDATE grade_lock_outbox o SET status = 2, retry_count = retry_count + 1,
    lease_token = 'ci-grade-lock', lease_until = now() + interval '1 minute'
FROM due WHERE o.revision = due.revision RETURNING o.tenant_id, o.status, o.retry_count;
UPDATE grade_lock_outbox SET status = 3, lease_token = '', lease_until = NULL
WHERE status = 2 AND lease_token = 'ci-grade-lock' AND lease_until > clock_timestamp()
RETURNING tenant_id, status;
WITH due AS (SELECT tenant_id, student_id, semester_id, type FROM academic_warning WHERE notify_status = 1 FOR UPDATE SKIP LOCKED)
UPDATE academic_warning w SET notify_status = 2, notify_attempts = notify_attempts + 1,
    notify_lease_token = 'ci-grade-warning', notify_lease_until = now() + interval '1 minute'
FROM due WHERE (w.tenant_id, w.student_id, w.semester_id, w.type) = (due.tenant_id, due.student_id, due.semester_id, due.type)
RETURNING w.tenant_id, w.notify_status, w.notify_attempts;
UPDATE academic_warning SET notify_status = 4, notify_lease_token = '', notify_lease_until = NULL,
    notify_next_attempt_at = now() + interval '1 minute', notify_last_error = 'ci delivery failed'
WHERE notify_status = 2 AND notify_lease_token = 'ci-grade-warning' AND notify_lease_until > clock_timestamp()
RETURNING tenant_id, notify_status, notify_next_attempt_at > now();
ROLLBACK;
""")
        require(grade_dispatch.splitlines()[-9:] == [f"{SCHOOL_ID}|2|1", "UPDATE 1", f"{SCHOOL_ID}|3", "UPDATE 1",
                                                     f"{SCHOOL_ID}|2|1", "UPDATE 1", f"{SCHOOL_ID}|4|t",
                                                     "UPDATE 1", "ROLLBACK"],
                "grade maintenance must claim both deliveries, acknowledge the lock and schedule warning retry")
        teaching_locks = sql(teaching_role + f"""
SELECT tenant_id FROM course WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1 FOR SHARE;
SELECT tenant_id FROM lesson WHERE tenant_id={SCHOOL_ID} AND is_deleted = false ORDER BY id LIMIT 1 FOR UPDATE;
""")
        require(teaching_locks.splitlines()[-2:] == [SCHOOL_ID, SCHOOL_ID],
                "teaching maintenance must retain course and lesson locks without export-request privileges")
        if mode == "saas":
            isolation = int(sql(f"SELECT id FROM tenant WHERE code = '{ISOLATION_CODE}'"))
            require(sql(f"SET app.tenant_id = '{isolation}'; SELECT count(*) FROM course; SELECT count(*) FROM account",
                        application=True).splitlines()[-2:] == ["0", "2"], "SaaS isolation tenant RLS")
            application_states = [tuple(map(int, row.split("|"))) for row in sql(
                "SELECT status, coalesce(reviewed_by, 0), coalesce(tenant_id, 0) "
                "FROM tenant_application ORDER BY status").splitlines()]
            require(len(application_states) == 3 and application_states[0] == (1, 0, 0) and
                    application_states[1][0] == 2 and application_states[1][1] > 0 and
                    application_states[1][2] == int(SCHOOL_ID) and application_states[2][0] == 3 and
                    application_states[2][1] > 0 and application_states[2][2] == 0,
                    "SaaS application fixtures must preserve review-state relationships")
            sql("""
INSERT INTO tenant_application (id, school_name, school_type, contact_name, contact_phone_enc,
    contact_phone_hash, contact_email_enc, contact_email_hash, status)
SELECT 910000000000014099, school_name, school_type, contact_name, contact_phone_enc,
    contact_phone_hash, contact_email_enc, contact_email_hash, 2
FROM tenant_application WHERE status = 1 LIMIT 1
""", error="tenant_application_review_state_check")
        else:
            isolation = 1
            require(sql("SELECT count(*) FROM tenant_application") == "0", "school must not seed platform applications")

        require(sql(sim_role + f"SELECT tenant_id, session_id, expire_at > now() FROM sim_share WHERE code = '{share_code}'")
                .splitlines()[-1] == f"{SCHOOL_ID}|910000000000007001|t", "M4 maintenance must resolve the seeded share")
        sql(sim_role + f"UPDATE sim_share SET expire_at = now() WHERE code = '{share_code}'",
            error="permission denied for table sim_share")
        require(sql(sim_role + "SELECT has_any_column_privilege('sim_share', 'INSERT,UPDATE,REFERENCES'), "
                "has_table_privilege('sim_share', 'DELETE,TRUNCATE,TRIGGER')").splitlines()[-1] == "f|f",
                "M4 maintenance must not own share mutations")
        require(sql(f"SET app.tenant_id = '{isolation}'; SELECT count(*) FROM sim_share WHERE code = '{share_code}'",
                    application=True).splitlines()[-1] == "0", "share must not be readable from another tenant")

        row = sql(f"""
SET app.tenant_id = '{SCHOOL_ID}';
SELECT json_build_array(i.id::text, i.source_ref, i.scope_ref, b.id::text, s.id::text,
                        a.seq::text, sh.code, judges.refs, r.content_ref)
  FROM (SELECT *, 'experiment:' || extract(year FROM started_at AT TIME ZONE 'UTC')::int || ':instance:' || id AS source_ref, 'experiment:' || extract(year FROM started_at AT TIME ZONE 'UTC')::int || ':instance:' || id || ':scope:' || generation_id AS scope_ref FROM experiment_instance) i
  JOIN experiment e ON (e.tenant_id, e.id) = (i.tenant_id, i.experiment_id)
 CROSS JOIN LATERAL jsonb_array_elements(i.sandbox_refs) sb(ref)
  JOIN sandbox b ON b.tenant_id = i.tenant_id AND to_jsonb(b.id::text) = sb.ref->'sandbox_id'
    AND (b.owner_account_id, b.source_ref, b.scope_ref) = (i.owner_account_id, i.source_ref, i.scope_ref)
 CROSS JOIN LATERAL jsonb_array_elements(i.sim_session_refs) f(ref)
  JOIN sim_session s ON s.tenant_id = i.tenant_id AND s.id::text = f.ref->>'session_id'
    AND jsonb_typeof(f.ref->'session_id') = 'string' AND s.owner_account_id = i.owner_account_id
    AND (s.source_ref, s.scope_ref) = (i.source_ref, i.scope_ref)
  JOIN sim_package p ON p.id = s.package_id AND p.code = f.ref->>'package_code'
    AND p.version = f.ref->>'version' AND p.author_type = 1
  JOIN sim_action_log a ON (a.tenant_id, a.session_id) = (s.tenant_id, s.id) AND a.event_type = 'advance'
  JOIN sim_share sh ON (sh.tenant_id, sh.session_id) = (s.tenant_id, s.id)
    AND sh.code = '{share_code}' AND sh.expire_at > now()
  JOIN experiment_report r ON (r.tenant_id, r.instance_id) = (i.tenant_id, i.id)
    AND r.student_id = i.owner_account_id
 CROSS JOIN LATERAL (
    SELECT json_agg(json_build_array(c.submission_id::text, t.id::text, t.source_ref, j.version::text, c.detail_ref)
                    ORDER BY c.checkpoint_id) AS refs
      FROM jsonb_array_elements(e.components->'checkpoints') cp(config)
      JOIN checkpoint_result c ON c.tenant_id = i.tenant_id AND c.instance_id = i.id
        AND c.checkpoint_id = cp.config->>'id'
      JOIN judge_task t ON t.tenant_id = c.tenant_id AND t.id = c.judge_task_id
        AND t.source_ref = replace(i.source_ref, ':instance:', ':judge:') || '-' || c.submission_id || '-' || c.checkpoint_id
        AND t.source_scope = 2 AND t.source_owner_id = i.owner_account_id
        AND t.source_course_id = e.course_id AND t.submitter_tenant_id = i.tenant_id
        AND t.problem_ref = (cp.config->>'item_code') || ':' || (cp.config->>'item_version')
        AND t.status = 3 AND c.detail_ref = 'judge:' || extract(year FROM t.created_at)::int || ':result:' || t.id
      JOIN judge_result j ON (j.tenant_id, j.task_id) = (t.tenant_id, t.id) AND j.version = 1
        AND j.passed = c.passed AND j.score = c.score
    HAVING count(*) = 2 AND count(*) = jsonb_array_length(e.components->'checkpoints')
 ) judges
 WHERE i.source_ref ~ ('^experiment:[0-9]{{4}}:instance:' || i.id || '$')
   AND i.scope_ref = i.source_ref || ':scope:' || i.id
""", application=True)
        row = row.removeprefix("SET").strip()
        require(row.startswith("["), "experiment instance, sandbox, simulation, judge/checkpoint and report identities must join")
        *ids, ref = json.loads(row)
        bucket_prefix = f"s3://{cfg['OBJECT_STORAGE_BUCKET_REPORT']}/"
        require(ref.startswith(bucket_prefix), "experiment report bucket reference")
        object_path = quote(ref.removeprefix("s3://"), safe="/")
        body = run("curl", "-qfsS", "--max-time", "10", "--aws-sigv4", f"aws:amz:{cfg['OBJECT_STORAGE_REGION']}:s3",
                   "--user", f"{cfg['OBJECT_STORAGE_ACCESS_KEY']}:{cfg['OBJECT_STORAGE_SECRET_KEY']}",
                   f"{cfg['OBJECT_STORAGE_ENDPOINT']}/{object_path}", env=host_env)
        require("checks-effects-interactions" in body and body.startswith("# "), "report content at stored reference")
        return ids, ref, body

    # This database-only fixture models the platform selftest result for the restored image.
    # The first seed attempt must observe the pending retest, not the earlier passed result.
    migrate("seed-acceptance", error="运行时 evm-foundry 尚未通过平台自检")
    require(sql("UPDATE runtime_verification v SET selftest_status = 2, selftest_detail = '{\"result\":\"passed\"}' "
                "FROM runtime r WHERE r.code = 'evm-foundry' AND v.runtime_id = r.id "
                "AND v.execution_digest = r.execution_digest AND v.selftest_status = 1 RETURNING r.code").splitlines()[0]
            == "evm-foundry", "the restored fixture image must be awaiting its new selftest")
    migrate("migrate-and-seed")
    migrate("seed-acceptance", error="冻结验收判题执行规格 testcase-evm")
    require(sql("SELECT count(*) FROM account WHERE tenant_id = " + SCHOOL_ID + " AND name <> 'bootstrap'") == "0",
            "pending catalog must not create acceptance accounts")
    # Model M3 completion only in this disposable database, after compilation.
    require(sql("UPDATE judger SET status=1, selftest_status=2 WHERE code IN ('testcase-evm','onchain-assert') "
                "AND composition_digest IS NOT NULL").endswith("UPDATE 2"),
            "both judgers must have a compiled execution snapshot")
    sql("UPDATE judger SET name='previous name' WHERE code='onchain-assert'; "
        "UPDATE judger SET timeout_sec=timeout_sec+1 WHERE code='testcase-evm'")
    migrate("migrate-and-seed")
    require(sql("SELECT code, status, selftest_status FROM judger WHERE code IN ('onchain-assert','testcase-evm') "
                "ORDER BY code").splitlines() == ["onchain-assert|1|2", "testcase-evm|2|1"],
            "sync must revoke changed execution identity and preserve cosmetic changes")
    migrate("seed-acceptance", error="冻结验收判题执行规格 testcase-evm")
    sql("UPDATE judger SET status=1, selftest_status=2 WHERE code='testcase-evm'")
    migrate("seed-acceptance")
    verify_session_schema(sql)
    verify_ip_storage(sql)
    verify_sandbox_creation_identity(sql)
    verify_saved_workspace_history(sql)
    verify_sandbox_start_recovery(sql, sandbox_role)
    verify_sandbox_idle_lock_skip(sql, sql_connection(), sandbox_role)
    seeded = verify_seed()
    verify_content_version_storage(sql)
    verify_inbox_unread(sql, notify_role)
    verify_submission_read(sql)
    verify_announcement_visibility(sql)
    verify_contest_submission_reads(sql)
    verify_contest_archive_waits_for_judgement(sql)
    verify_contest_safety_notifications(sql, sql_connection(application=True))
    verify_contest_safety_resolution_time(sql, sql_connection(application=True))
    verify_contest_safety_battle_recovery(sql, sql_connection(application=True))
    verify_checkpoint_binding_order(sql)
    verify_experiment_raw_score_storage(sql, mode)
    verify_experiment_generation_storage(sql)
    verify_experiment_creation_expiry(sql, experiment_role)
    verify_published_experiment_definition(sql)
    verify_database_model(sql, mode)
    verify_teaching_compact_storage(sql, mode, sql_connection(application=True))
    verify_teaching_grade_claims(sql, mode, sql_connection())
    verify_sim_review_lifecycle(sql, mode, sql_connection())
    verify_database_query_plans(sql, mode)
    grades = f"""
SET app.tenant_id = '{SCHOOL_ID}';
SELECT grades_locked, grade_lock_revision FROM course;
SELECT course_id, student_id, auto_total, updated_at FROM course_grade;
SELECT id, grade_weights FROM course;
"""
    before_grades = sql(grades, application=True)
    rows = before_grades.removeprefix("SET").strip().splitlines()
    require(len(rows) == 3 and rows[0].startswith("t|") and int(rows[0].split("|")[1]) > 0
            and "|40.00|" in rows[1] and '"weight": 100' in rows[2],
            "seed must establish the locked course grade and its weight")
    sql(f"SET app.tenant_id = '{SCHOOL_ID}'; UPDATE course_grade SET auto_total = 99",
        application=True, error="course grades are locked")
    migrate("seed-acceptance")
    require(verify_seed() == seeded, f"{mode}: rerun changed acceptance record IDs or report")
    require(sql(grades, application=True) == before_grades, f"{mode}: rerun changed lock revision, grades or weights")
    require(sql(snapshot) == before, f"{mode}: acceptance seed changed bootstrap state")
    print(f"{mode}: empty database, bootstrap rerun, acceptance relationships and report passed", flush=True)
    if args.cron:
        verify_material_gc(args.cron, sql, sql_connection, cfg, host_env)
    if args.server or args.server_image:
        verifier = runpy.run_path(str(ROOT / "deploy/tests/notification-delivery.py"))
        verifier["verify"](args, host_env, cfg, sql, run, require, unused_port, sql_connection(application=True))
    if args.backup_cron:
        verify_database_backup_restore(args.backup_cron, postgres_image, cfg, host_env, sql, migrate, mode)


def verify_import_and_contest_storage(sql, mode):
    operator = sql(f"SELECT id FROM account WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    batch = 9223000000000080001
    create = sqlc_query("identity", "CreateImportPreview")
    complete = sqlc_query("identity", "CompleteImportBatch").removesuffix(";")
    pending = sqlc_query("identity", "CountPendingImportPreviews").removesuffix(";")
    for old, new in (("$1", str(batch)), ("$2", SCHOOL_ID), ("$3", operator),
                     ("$4", "'[{\"line\":2},{\"line\":3,\"error\":\"conflict\"}]'::jsonb")):
        complete = complete.replace(old, new)
    for old, new in (("$1", SCHOOL_ID), ("$2", operator), ("$3", "1")):
        pending = pending.replace(old, new)
    rows = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
PREPARE create_import AS {create}
EXECUTE create_import({batch}, {SCHOOL_ID}, {operator}, 1, 'fixture.csv',
    '[{{"phone":"private","password_hash":"private"}}]', '[{{"line":2}},{{"line":3}}]', now()+interval '1 hour');
SELECT 'import:pending|' || count FROM ({pending}) current;
SAVEPOINT import_attempt;
WITH completed AS ({complete}) SELECT 'import:counts|' || total || '|' || success || '|' || failed FROM completed;
ROLLBACK TO SAVEPOINT import_attempt;
SELECT 'import:rollback|' || (submitted_at IS NULL AND rows IS NOT NULL) FROM import_batch WHERE id={batch};
WITH completed AS ({complete}) SELECT 'import:complete|' || total || '|' || success || '|' || failed FROM completed;
SELECT 'import:cleared|' || (rows IS NULL AND submitted_at IS NOT NULL AND NOT (result::text LIKE '%private%'))
FROM import_batch WHERE id={batch};
WITH repeated AS ({complete}) SELECT 'import:repeated|' || count(*) FROM repeated;
SELECT 'import:pending-after|' || count FROM ({pending}) current;
ROLLBACK;
""").splitlines()
    require({"import:pending|1", "import:counts|2|1|1", "import:rollback|true", "import:complete|2|1|1",
             "import:cleared|true", "import:repeated|0", "import:pending-after|0"} <= set(rows),
            "one import batch must resume, commit once, clear private rows and roll back as one resource")
    contest = sql(f"SELECT id FROM contest WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")

    def snapshot_query(name, status):
        query = sqlc_query("contest", name).removesuffix(";")
        for key, value in (("tenant_id", SCHOOL_ID), ("contest_id", contest), ("snapshot_status", str(status)),
                           ("ranking", "'[{\"team_id\":\"17\",\"score\":90}]'::jsonb")):
            query = query.replace(f"sqlc.arg({key})", value)
        return query

    normal = sqlc_query("contest", "GetContest").removesuffix(";").replace("$1", SCHOOL_ID).replace("$2", contest)
    rows = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
WITH frozen AS ({snapshot_query('UpsertLadderSnapshot', 4)}) SELECT 'snapshot:frozen|' || snapshot_status FROM frozen;
WITH archived AS ({snapshot_query('UpsertLadderSnapshot', 6)}) SELECT 'snapshot:archived|' || snapshot_status FROM archived;
SELECT 'snapshot:read|' || snapshot_status || '|' || jsonb_array_length(ranking)
FROM ({snapshot_query('GetLadderSnapshot', 4)}) current;
SELECT 'snapshot:normal|' || (NOT (to_jsonb(current) ?| ARRAY['frozen_ranking','archived_ranking','frozen_at','archived_at']))
FROM ({normal}) current;
DO $$ BEGIN
    BEGIN
        UPDATE contest SET frozen_ranking='{{}}'::jsonb WHERE id={contest};
        RAISE EXCEPTION 'invalid ranking accepted';
    EXCEPTION WHEN check_violation THEN NULL; END;
    BEGIN
        UPDATE contest SET archived_at=NULL WHERE id={contest};
        RAISE EXCEPTION 'orphan ranking accepted';
    EXCEPTION WHEN check_violation THEN NULL; END;
END $$;
ROLLBACK;
""").splitlines()
    require({"snapshot:frozen|4", "snapshot:archived|6", "snapshot:read|4|1", "snapshot:normal|true"} <= set(rows),
            "contest must own its two snapshots and keep their bodies out of ordinary reads")
    print(f"{mode}: unified import rollback, single commit, private-data clearing and contest snapshot constraints passed", flush=True)


def verify_contest_access_grants(sql, mode):
    require(sql("SELECT udt_name FROM information_schema.columns WHERE table_schema='public' "
                "AND table_name='contest_access_grant' AND column_name='capabilities'") == "_text",
            "contest grant capabilities must use a native string array")
    contest, team, member_tenant, member = sql(
        f"SELECT t.contest_id, t.id, m.member_tenant_id, m.account_id FROM team t "
        f"JOIN team_member m ON m.tenant_id=t.tenant_id AND m.team_id=t.id "
        f"WHERE t.tenant_id={SCHOOL_ID} ORDER BY t.id, m.account_id LIMIT 1").split("|")
    grant = 9223000000000080101
    sandbox = grant + 1
    upsert = sqlc_query("contest", "UpsertContestAccessGrant")
    revoke = sqlc_query("contest", "RevokeContestAccessGrantsForSandbox")

    def issue(capabilities):
        return (f"EXECUTE grant_issue({grant}, {SCHOOL_ID}, {contest}, {team}, {sandbox}, "
                f"{member_tenant}, {member}, {capabilities}, 'ci:contest:grant', '2099-01-01T00:00:00Z');")

    def state(label):
        return (f"SELECT '{label}|' || grant_version || '|' || status || '|' || cardinality(capabilities) "
                f"FROM contest_access_grant WHERE id={grant};")

    rows = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
INSERT INTO sandbox SELECT (jsonb_populate_record(NULL::sandbox,to_jsonb(s) ||
 jsonb_build_object('id',{sandbox},'source_ref','ci:2026:grant:fixture','scope_ref','ci:2026:grant:fixture'))).* FROM sandbox s WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1;
PREPARE grant_issue AS {upsert}
PREPARE grant_revoke AS {revoke}
{issue("ARRAY[]::text[]")}
{state("grant:empty")}
{issue("ARRAY[]::text[]")}
{state("grant:unchanged")}
{issue("ARRAY['terminal']::text[]")}
{state("grant:changed")}
EXECUTE grant_revoke({SCHOOL_ID}, {sandbox});
{state("grant:revoked")}
EXECUTE grant_revoke({SCHOOL_ID}, {sandbox});
{state("grant:revoked-again")}
{issue("ARRAY['terminal']::text[]")}
{state("grant:reissued")}
DO $$ BEGIN
    BEGIN
        UPDATE contest_access_grant SET capabilities=ARRAY['unknown'] WHERE id={grant};
        RAISE EXCEPTION 'unknown grant capability accepted';
    EXCEPTION WHEN check_violation THEN NULL; END;
    BEGIN
        UPDATE contest_access_grant SET capabilities=ARRAY[NULL]::text[] WHERE id={grant};
        RAISE EXCEPTION 'null grant capability accepted';
    EXCEPTION WHEN check_violation THEN NULL; END;
END $$;
ROLLBACK;
""").splitlines()
    require({"grant:empty|1|1|0", "grant:unchanged|1|1|0", "grant:changed|2|1|1",
             "grant:revoked|3|2|1", "grant:revoked-again|3|2|1", "grant:reissued|4|1|1"} <= set(rows),
            f"grant capability changes, idempotent issue/revoke and reissue must preserve version semantics: {rows}")
    require(sql(f"SELECT count(*) FROM contest_access_grant WHERE id={grant}") == "0",
            "grant probe must leave no authorization behind after rollback")
    print(f"{mode}: native grant capabilities, invalid element rejection, idempotent issue/revoke and reissue versions passed", flush=True)


def verify_export_queue(sql, mode):
    first = 9223000000000400000
    subject = "ci.export.queue"
    account_id = sql(f"SELECT id FROM account WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    require(re.fullmatch(r"[1-9][0-9]{0,18}", account_id) is not None,
            f"{mode}: export queue probe requires a school account")
    due = sqlc_query("transfer", "ListDueExportTasks").removesuffix(";")
    due = due.replace("$1", f"'{subject}'").replace("$2", "10")
    plan_output = sql(f"""
BEGIN;
INSERT INTO transfer_task (id,tenant_id,account_id,subject,status,attempt_count,max_attempts,
                           artifact_ref,completed_at,input,created_at,next_attempt_after,lease_token,lease_until)
SELECT {first}+n, {SCHOOL_ID}, {account_id}, '{subject}',
    CASE WHEN n<=20000 THEN 4 WHEN n<=40000 THEN 3 WHEN n<=60000 THEN 2 ELSE 1 END,
    CASE WHEN n<=60000 THEN 1 ELSE 0 END,
    2,
    CASE WHEN n<=20000 THEN 'ci://completed' ELSE '' END,
    CASE WHEN n<=20000 THEN now()-interval '1 day' ELSE NULL END,
    '{{"scope":"immutable"}}', now()-interval '1 day',
    CASE WHEN n>20000 AND n<=40000 THEN now()+interval '1 hour' ELSE NULL END,
    CASE WHEN n>40000 AND n<=60000 THEN 'ci-lease' ELSE '' END,
    CASE WHEN n>40000 AND n<=60000 THEN now()+interval '1 hour' ELSE NULL END
FROM generate_series(1,60010) n;
ANALYZE transfer_task;
SET LOCAL ROLE chaimir_maintenance_transfer;
SELECT 'export:due|' || count(*) || '|' || bool_and(id>{first}+60000) FROM ({due}) current;
EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) {due};
ROLLBACK;
""")
    require("export:due|10|true" in plan_output.splitlines(),
            "export scans must skip terminal, future retry and live-lease tasks")
    decoder = json.JSONDecoder()
    plan = decoder.raw_decode(plan_output[plan_output.index('[\n'):])[0][0]
    require("idx_transfer_task_export_due" in json.dumps(plan), "export scan must use its native due-time index")
    claim = sqlc_query("transfer", "ClaimTransferTask")
    for key, value in (("id", str(first)), ("tenant_id", str(SCHOOL_ID)), ("lease_token", "'ci-lease'"), ("lease_ms", "60000")):
        claim = claim.replace(f"sqlc.arg({key})", value)
    result = sql(f"""
BEGIN;
INSERT INTO transfer_task (id,tenant_id,account_id,subject,status,max_attempts,file_name,input)
VALUES ({first},{SCHOOL_ID},{account_id},'{subject}',1,2,'data.csv','{{"scope":"immutable"}}');
SET LOCAL ROLE chaimir_maintenance_transfer;
{claim.replace('sqlc.arg(subject)', "'ci.other'")}
SELECT 'wrong|' || status || '|' || attempt_count FROM transfer_task WHERE id={first};
{claim.replace('sqlc.arg(subject)', f"'{subject}'")}
SELECT 'right|' || status || '|' || attempt_count FROM transfer_task WHERE id={first};
ROLLBACK;
""")
    require("wrong|1|0" in result.splitlines() and "right|2|1" in result.splitlines(),
            "only a worker for the matching export subject may acquire a lease or spend a retry")
    print(f"{mode}: 60010 export tasks, due index and subject-bound claim, execution={plan['Execution Time']}ms, rows={plan['Plan']['Actual Rows']}", flush=True)


def verify_teaching_compact_storage(sql, mode, connection):
    course, assignment, lesson, student = sql(
        "SELECT c.id,a.id,l.id,m.student_id FROM course c "
        "JOIN assignment a ON a.tenant_id=c.tenant_id AND a.course_id=c.id "
        "JOIN chapter ch ON ch.tenant_id=c.tenant_id AND ch.course_id=c.id "
        "JOIN lesson l ON l.tenant_id=ch.tenant_id AND l.chapter_id=ch.id "
        "JOIN course_member m ON m.tenant_id=c.tenant_id AND m.course_id=c.id "
        f"WHERE c.tenant_id={SCHOOL_ID} ORDER BY m.student_id LIMIT 1").split("|")

    def query(name, *values):
        source = sqlc_query("teaching", name).removesuffix(";")
        for index in reversed(range(len(values))):
            source = source.replace(chr(36) + str(index+1), str(values[index]))
        if name == "ListCourseGradeStudents":
            for parameter, value in zip(("tenant_id", "course_ids", "student_id"), values, strict=True):
                source = source.replace(f"sqlc.arg({parameter})", str(value))
        return source

    graded_course, graded_student = sql(
        f"SELECT course_id,student_id FROM course_grade WHERE tenant_id={SCHOOL_ID} ORDER BY course_id,student_id LIMIT 1").split("|")
    roster_all = query("ListCourseGradeStudents", SCHOOL_ID, f"ARRAY[{graded_course}]::bigint[]", 0)
    roster_one = query("ListCourseGradeStudents", SCHOOL_ID, f"ARRAY[{graded_course}]::bigint[]", graded_student)
    roster = sql(f"""
BEGIN;
SET LOCAL app.tenant_id='{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
SELECT 'all|' || string_agg(student_id::text, ',' ORDER BY student_id) FROM ({roster_all}) candidates;
SELECT 'one|' || string_agg(student_id::text, ',' ORDER BY student_id) FROM ({roster_one}) candidates;
ROLLBACK;
""", application=True)
    require({f"all|{graded_student}", f"one|{graded_student}"} <= set(roster.splitlines()),
            f"{mode}: M6 must expose tenant-scoped grade students from real course grade facts: {roster}")

    valid = json.dumps([{"source_type": 1, "source_ref": assignment, "weight": 100}])
    invalid = [None, {}, [None], [{"source_type": 1, "source_ref": assignment, "weight": 99}],
               [{"source_type": 1, "source_ref": assignment, "weight": 100, "id": "1"}],
               [{"source_type": 1, "source_ref": "9223372036854775808", "weight": 100}],
               [{"source_type": 1, "source_ref": "01", "weight": 100}],
               [{"source_type": "1", "source_ref": assignment, "weight": 100}],
               [{"source_type": 1, "source_ref": assignment, "weight": None}],
               [{"source_type": 1, "source_ref": assignment, "weight": 0}],
               [{"source_type": 1, "source_ref": assignment, "weight": 50},
                {"source_type": 3, "source_ref": assignment, "weight": 50}],
               [{"source_type": 1, "source_ref": assignment, "weight": 50.001},
                {"source_type": 2, "source_ref": assignment, "weight": 49.999}]]
    rejected = []
    for index, value in enumerate(invalid):
        encoded = json.dumps(value).replace("'", "''")
        rejected.append(f"""
DO $$ BEGIN
    BEGIN
        UPDATE course SET grade_weights='{encoded}'::jsonb WHERE id={course};
        RAISE EXCEPTION 'invalid weights accepted: {index}';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
END $$;
""")
    draft = query("UpsertSubmissionDraft", SCHOOL_ID, assignment, student, "'{\"fixture\":true}'::jsonb")
    progress = query("UpsertLessonProgress", SCHOOL_ID, lesson, student, 3, 12, 4)
    review = query("UpsertCourseReview", SCHOOL_ID, course, student, 4, "'compact review'")
    remove = query("DeleteCourseMember", SCHOOL_ID, course, student)
    output = sql(f"""
BEGIN;
SET LOCAL app.tenant_id='{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
DO $$ BEGIN
    BEGIN
        UPDATE assignment SET due_at=due_at+interval '1 second' WHERE tenant_id={SCHOOL_ID} AND id={assignment};
        RAISE EXCEPTION 'published assignment due time changed';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
END $$;
DO $$ BEGIN
    BEGIN
        UPDATE course SET grades_locked=false,grade_weights='[]'::jsonb WHERE id={course};
        RAISE EXCEPTION 'unlock and weight overwrite bypassed protection';
    EXCEPTION WHEN object_not_in_prerequisite_state THEN NULL;
    END;
END $$;
UPDATE course SET grades_locked=false WHERE id={course};
{''.join(rejected)}
UPDATE course SET grade_weights='{valid}'::jsonb WHERE id={course};
UPDATE course SET visibility=2 WHERE id={course};
CREATE TEMP TABLE saved_weight AS SELECT grade_weights FROM course WHERE id={course};
SAVEPOINT weights;
UPDATE course SET grade_weights='[]'::jsonb WHERE id={course};
ROLLBACK TO weights;
SELECT 'weights:rollback|' || (c.grade_weights=w.grade_weights) FROM course c,saved_weight w WHERE c.id={course};
CREATE TEMP TABLE original_duration AS SELECT COALESCE((SELECT duration_sec FROM lesson_progress
    WHERE tenant_id={SCHOOL_ID} AND lesson_id={lesson} AND student_id={student}),0) AS seconds;
{draft}; {draft}; {progress}; {progress};
SELECT 'draft:unique|' || count(*) FROM submission_draft WHERE tenant_id={SCHOOL_ID} AND assignment_id={assignment} AND student_id={student};
SELECT 'progress:unique|' || count(*) || '|' || bool_and(p.duration_sec=d.seconds+8)
FROM lesson_progress p,original_duration d WHERE p.tenant_id={SCHOOL_ID} AND p.lesson_id={lesson} AND p.student_id={student};
UPDATE course_member SET review_rating=NULL,review_comment=NULL,reviewed_at=NULL
WHERE tenant_id={SCHOOL_ID} AND course_id={course} AND student_id={student};
DO $$ BEGIN
    BEGIN
        UPDATE course_member SET review_comment='orphan' WHERE tenant_id={SCHOOL_ID} AND course_id={course} AND student_id={student};
        RAISE EXCEPTION 'orphan review accepted';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
END $$;
{review};
CREATE TEMP TABLE original_review AS SELECT reviewed_at FROM course_member
WHERE tenant_id={SCHOOL_ID} AND course_id={course} AND student_id={student};
{review}; {remove};
SELECT 'review:preserved|' || count(*) || '|' || bool_and(m.reviewed_at=r.reviewed_at)
FROM course_member m,original_review r WHERE m.tenant_id={SCHOOL_ID} AND m.course_id={course} AND m.student_id={student};
SET LOCAL app.tenant_id='910000000000000002';
SELECT 'rls:hidden|' || (SELECT count(*) FROM course_member WHERE course_id={course}) || '|' ||
    (SELECT count(*) FROM course_grade WHERE course_id={course}) || '|' ||
    (SELECT count(*) FROM submission_draft WHERE assignment_id={assignment}) || '|' ||
    (SELECT count(*) FROM lesson_progress WHERE lesson_id={lesson}) || '|' ||
    (SELECT count(grade_weights) FROM course WHERE id={course});
ROLLBACK;
""")
    expected = {"weights:rollback|true", "draft:unique|1", "progress:unique|1|true",
                "review:preserved|1|true", "rls:hidden|0|0|0|0|0"}
    require(expected <= set(output.splitlines()), f"{mode}: compact teaching invariants failed: {output}")
    keys = sql("SELECT c.relname,array_to_string(array_agg(a.attname ORDER BY u.seq),',') "
               "FROM pg_index i JOIN pg_class c ON c.oid=i.indrelid "
               "CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY u(attnum,seq) "
               "JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum=u.attnum "
               "WHERE i.indisprimary AND c.relname IN ('course_member','submission_draft','lesson_progress','course_grade') "
               "GROUP BY c.relname ORDER BY c.relname")
    require(keys.splitlines() == ["course_grade|tenant_id,course_id,student_id", "course_member|tenant_id,course_id,student_id",
                                 "lesson_progress|tenant_id,lesson_id,student_id", "submission_draft|tenant_id,assignment_id,student_id"],
            "teaching relationships must use their actual tenant business keys")
    for name in ("GetCourseByID", "GetCourseForUpdate", "ListTeacherCourses", "ListStudentCourses", "GetCloneableCourseByID"):
        require("grade_weights" not in sqlc_query("teaching", name), "ordinary course reads must exclude weight configuration")
    for name in ("EnrollCourseMembers", "IsCourseMember", "ListCourseMembers"):
        require("review_" not in sqlc_query("teaching", name), "ordinary membership reads must exclude reviews")
    for operation in ("SELECT", "UPDATE"):
        require(sql("SELECT has_column_privilege('chaimir_maintenance_teaching','course','grade_weights',"
                    f"'{operation}')") == "f", "maintenance must not acquire weight privileges after table merge")
    catalog = query("ListSharedCourses").replace("sqlc.arg(exclude_tenant_id)", "1").replace("sqlc.arg(keyword)", "''")
    catalog = catalog.replace("sqlc.arg(page_limit)", "20").replace("sqlc.arg(page_offset)", "0")
    count = query("CountSharedCourses").replace("sqlc.arg(exclude_tenant_id)", "1").replace("sqlc.arg(keyword)", "''")
    directory = sql(f"BEGIN; UPDATE course SET visibility=2 WHERE id={course}; "
                    "SET LOCAL ROLE chaimir_maintenance_teaching; "
                    f"SELECT 'directory:list|' || count(*) FROM ({catalog}) entries WHERE id={course}; "
                    f"SELECT 'directory:count|' || count FROM ({count}) total; ROLLBACK")
    require({"directory:list|1", "directory:count|1"} <= set(directory.splitlines()),
            "tenant-only course RLS must preserve the authorized shared directory projection")
    shared = query("GetCourseStatusForShare", SCHOOL_ID, course)
    status = sql(f"SELECT status FROM course WHERE id={course}")
    writer = f"UPDATE course SET status=status WHERE tenant_id={SCHOOL_ID} AND id={course} RETURNING status"
    transaction = f"BEGIN; SET LOCAL app.tenant_id='{SCHOOL_ID}'; SET LOCAL lock_timeout='300ms'; "
    command, env = connection
    for direction in ("review-first", "transition-first"):
        with ThreadPoolExecutor(max_workers=1) as executor, subprocess.Popen(
            [*command, "-q"], env=env, text=True, encoding="utf-8", stdin=subprocess.PIPE,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        ) as locker:
            try:
                held, blocked = (shared, writer) if direction == "review-first" else (writer, shared)
                locker.stdin.write(transaction + "SET LOCAL idle_in_transaction_session_timeout='10s'; " + held + ";\n")
                locker.stdin.flush()
                require(executor.submit(locker.stdout.readline).result(timeout=10).strip() == status,
                        f"{mode}: {direction} did not hold the course row")
                if direction == "review-first":
                    require(status in sql(transaction + shared + "; ROLLBACK", application=True).splitlines(),
                            "independent student reviews must share the course lock")
                sql(transaction + blocked, application=True, error="canceling statement due to lock timeout")
                locker.stdin.write("ROLLBACK;\n")
                locker.stdin.close()
                require(locker.wait(timeout=5) == 0, "course row-lock session must close cleanly")
            finally:
                if locker.poll() is None:
                    locker.kill()
                    locker.wait(timeout=5)
        require(status in sql(transaction + shared + "; ROLLBACK", application=True).splitlines(),
                "review access must resume after course transition lock release")
    print(f"{mode}: compact M6 keys, weight constraints/lock/rollback, concurrent reviews, transition locks, review retention and RLS passed", flush=True)


def verify_content_reference_and_report_storage(sql, mode):
    paper, item = sql(f"SELECT p.id, i.id FROM paper p JOIN content_item i ON i.tenant_id=p.tenant_id "
                      f"WHERE p.tenant_id={SCHOOL_ID} AND i.status=2 ORDER BY p.id,i.id LIMIT 1").split("|")
    create_item = sqlc_query("content", "CreatePaperItem")
    list_items = sqlc_query("content", "ListPaperItems").removesuffix(";").replace("$1", SCHOOL_ID).replace("$2", paper)
    results = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
PREPARE add_paper_item (bigint,bigint,bigint,int,int) AS {create_item}
EXECUTE add_paper_item({SCHOOL_ID},{paper},{item},10,100);
SELECT 'reference|' || item_id || '|' || score || '|' || seq FROM ({list_items}) linked WHERE seq=100;
DO $$ BEGIN
    BEGIN
        INSERT INTO paper_item (tenant_id,paper_id,item_id,score,seq) VALUES ({SCHOOL_ID},{paper},0,10,101);
        RAISE EXCEPTION 'missing content version accepted';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
END $$;
ROLLBACK;
""").splitlines()
    require(f"reference|{item}|10|100" in results, "paper items must persist and load the exact content version ID")
    instance, student = sql(f"SELECT instance_id,student_id FROM experiment_report "
                            f"WHERE tenant_id={SCHOOL_ID} ORDER BY instance_id,student_id LIMIT 1").split("|")
    upsert = sqlc_query("experiment", "UpsertExperimentReport")
    grade = sqlc_query("experiment", "GradeExperimentReport")
    get = (sqlc_query("experiment", "GetExperimentReportByInstanceStudent").removesuffix(";")
           .replace("$1", SCHOOL_ID).replace("$2", instance).replace("$3", student))
    pending = (sqlc_query("experiment", "HasPendingInstanceReports").removesuffix(";")
               .replace("$1", SCHOOL_ID).replace("$2", instance))
    results = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
PREPARE submit_report (bigint,bigint,bigint,varchar) AS {upsert}
PREPARE grade_report (bigint,bigint,bigint,numeric,text) AS {grade}
EXECUTE submit_report({SCHOOL_ID},{instance},{student},'s3://probe/report');
SELECT 'submitted|' || status || '|' || manual_score FROM ({get}) visible;
SELECT 'pending|' || ({pending});
EXECUTE grade_report({SCHOOL_ID},{instance},{student},0,'Zero is a graded score');
SELECT 'graded-zero|' || status || '|' || manual_score FROM ({get}) visible;
SELECT 'no-pending|' || NOT ({pending});
CREATE TEMP TABLE previous_report_time AS SELECT submitted_at FROM experiment_report WHERE tenant_id={SCHOOL_ID} AND instance_id={instance} AND student_id={student};
EXECUTE submit_report({SCHOOL_ID},{instance},{student},'s3://probe/replacement');
SELECT 'resubmitted|' || CASE WHEN r.manual_score IS NULL THEN '1' ELSE '2' END || '|' || (r.manual_score IS NULL) || '|' || (r.comment IS NULL) || '|' || (r.submitted_at>old.submitted_at)
FROM experiment_report r CROSS JOIN previous_report_time old WHERE r.tenant_id={SCHOOL_ID} AND r.instance_id={instance} AND r.student_id={student};
DO $$ BEGIN
    BEGIN
        UPDATE experiment_report SET comment='ungraded feedback' WHERE tenant_id={SCHOOL_ID} AND instance_id={instance} AND student_id={student};
        RAISE EXCEPTION 'ungraded comment accepted';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
    BEGIN
        UPDATE experiment_report SET manual_score=101 WHERE tenant_id={SCHOOL_ID} AND instance_id={instance} AND student_id={student};
        RAISE EXCEPTION 'invalid report score accepted';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
END $$;
ROLLBACK;
""").splitlines()
    require({"submitted|1|0", "pending|true", "graded-zero|2|0", "no-pending|true",
             "resubmitted|1|true|true|true"} <= set(results),
            f"{mode}: null score must be the sole report grading state, including zero and resubmission: {results}")
    print(f"{mode}: content-ID paper references, dangling-reference rejection and score-derived report grading/resubmission passed", flush=True)


def verify_submission_projection(sql,mode):
    assignment,student,item,score=sql(f"SELECT s.assignment_id,s.student_id,i.seq,i.score FROM submission s JOIN assignment_item i ON i.tenant_id=s.tenant_id AND i.assignment_id=s.assignment_id WHERE s.tenant_id={SCHOOL_ID} ORDER BY s.id,i.seq LIMIT 1").split('|')
    base=980000000000150000
    statements=[f"BEGIN; SET LOCAL app.tenant_id='{SCHOOL_ID}'; SET LOCAL ROLE chaimir_app;",
        f"INSERT INTO assignment(id,tenant_id,course_id,title,due_at,max_attempts,late_policy,late_penalty_kind,late_penalty_value,status) SELECT {base},{SCHOOL_ID},course_id,'projection',timestamptz '2026-01-01T00:00:00Z',4,2,2,12.5,1 FROM assignment WHERE id={assignment};",
        f"INSERT INTO assignment_item(tenant_id,assignment_id,item_id,score,seq) SELECT {SCHOOL_ID},{base},item_id,{score},1 FROM assignment_item WHERE tenant_id={SCHOOL_ID} AND assignment_id={assignment} AND seq={item} LIMIT 1;",
        f"INSERT INTO assignment_item(tenant_id,assignment_id,item_id,score,seq) SELECT {SCHOOL_ID},{base},item_id,10,2 FROM assignment_item WHERE tenant_id={SCHOOL_ID} AND assignment_id={assignment} AND seq={item} LIMIT 1;",
        f"UPDATE assignment SET status=2 WHERE id={base};",
        f"INSERT INTO submission(id,tenant_id,assignment_id,student_id,attempt_no,content_ref,submitted_at) VALUES({base+2},{SCHOOL_ID},{base},{student},1,jsonb_build_object('answers','{{}}'::jsonb),'2026-01-01T00:00:01Z');",
        f"INSERT INTO submission_judge_outbox(tenant_id,submission_id,assignment_item_seq,assignment_id,status) VALUES({SCHOOL_ID},{base+2},1,{base},3);"]
    def snapshot(label):
        return f"SELECT '{label}|' || status || '|' || COALESCE(auto_score::text,'null') || '|' || COALESCE(manual_score::text,'null') || '|' || COALESCE(final_score::text,'null') FROM submission_projection WHERE id={base+2};"
    statements += [snapshot('pending'),f"UPDATE submission_judge_outbox SET score=0,completed_at=clock_timestamp() WHERE submission_id={base+2};",snapshot('zero'),
        f"UPDATE submission SET manual_score=10 WHERE id={base+2};",snapshot('graded'),
        f"UPDATE submission_judge_outbox SET last_error='execution failed',completed_at=clock_timestamp() WHERE submission_id={base+2};",snapshot('failed'),
        f"UPDATE submission_judge_outbox SET score={score},last_error=NULL,completed_at=clock_timestamp() WHERE submission_id={base+2};",snapshot('recovered'),
        f"DO $$$$ BEGIN BEGIN UPDATE submission SET submitted_at=submitted_at+interval '1 second' WHERE id={base+2}; RAISE EXCEPTION 'identity changed'; EXCEPTION WHEN check_violation THEN NULL; END; BEGIN UPDATE assignment SET late_penalty_kind=1,late_penalty_value=1 WHERE id={base}; RAISE EXCEPTION 'published policy changed'; EXCEPTION WHEN check_violation THEN NULL; END; END $$$$;",
        f"DO $$$$ BEGIN BEGIN UPDATE assignment_item SET score=score+1 WHERE tenant_id={SCHOOL_ID} AND assignment_id={base} AND seq=1; RAISE EXCEPTION 'published score changed'; EXCEPTION WHEN check_violation THEN NULL; END; BEGIN DELETE FROM assignment_item WHERE tenant_id={SCHOOL_ID} AND assignment_id={base} AND seq=2; RAISE EXCEPTION 'published item deleted'; EXCEPTION WHEN check_violation THEN NULL; END; BEGIN INSERT INTO assignment_item(tenant_id,assignment_id,item_id,score,seq) SELECT tenant_id,assignment_id,item_id,1,3 FROM assignment_item WHERE tenant_id={SCHOOL_ID} AND assignment_id={base} AND seq=1; RAISE EXCEPTION 'published item inserted'; EXCEPTION WHEN check_violation THEN NULL; END; BEGIN UPDATE assignment SET status=1 WHERE id={base}; RAISE EXCEPTION 'published assignment reverted'; EXCEPTION WHEN check_violation THEN NULL; END; END $$$$;",
        f"UPDATE assignment_item SET score=score WHERE tenant_id={SCHOOL_ID} AND assignment_id={base} AND seq=1;",
        "ROLLBACK;"]
    output=sql('\n'.join(statements).replace('$$$$','$$').replace('\\\"','\"')).splitlines()
    recovered=int((int(score)+10)*0.875)
    require({'pending|1|null|null|null','zero|2|0|null|null','graded|3|0|10|8','failed|1|null|10|null',f'recovered|3|{score}|10|{recovered}'}<=set(output),f"{mode}: submission projections differ: {output}")
    require(sql("SELECT reloptions::text FROM pg_class WHERE oid='submission_projection'::regclass")=="{security_invoker=true}","submission projection must retain caller isolation")
    print(f"{mode}: native pending/zero/manual/late/failed/recovered submission projection and immutable inputs passed",flush=True)


def verify_teaching_dispatch_storage(sql, mode):
    submission, assignment, assignment_item, teacher, course, student, item_id = sql(
        "SELECT s.id,s.assignment_id,ai.seq,c.teacher_id,a.course_id,s.student_id,ai.item_id "
        "FROM submission s JOIN assignment a ON a.tenant_id=s.tenant_id AND a.id=s.assignment_id "
        "JOIN course c ON c.tenant_id=a.tenant_id AND c.id=a.course_id "
        "JOIN assignment_item ai ON ai.tenant_id=a.tenant_id AND ai.assignment_id=a.id "
        f"WHERE s.tenant_id={SCHOOL_ID} ORDER BY s.id,ai.seq LIMIT 1").split("|")

    def query(name, *values, **named):
        statement = sqlc_query("teaching", name).removesuffix(";")
        for index in reversed(range(len(values))):
            statement = statement.replace(chr(36) + str(index + 1), str(values[index]))
        for key, value in named.items():
            statement = statement.replace("@" + key, f"({value})").replace("sqlc.arg("+key+")",str(value))
        return statement

    source = sql(f"SELECT 'teaching:' || extract(year FROM submitted_at AT TIME ZONE 'UTC')::int || ':submission-item:' || id || '-{assignment_item}' FROM submission WHERE id={submission}")
    create = query("CreateJudgeOutbox", SCHOOL_ID, submission, assignment_item, assignment)
    claim = query("ClaimJudgeOutboxAcrossTenants", 1, lease_token="'database-probe-current'",
                  lease_until="now()+interval '1 minute'", stale_before="now()", max_attempts=3)
    identity=dict(tenant_id=SCHOOL_ID,submission_id=submission,assignment_item_seq=assignment_item,source_ref=f"'{source}'")
    retry=query("RetryJudgeOutbox",**identity,last_error="'dispatch probe retry'",lease_token="'database-probe-current'",max_attempts=3)
    complete=query("CompleteJudgeOutbox",**identity,lease_token="'database-probe-current'")
    result=query("MarkJudgeOutboxResult",**identity,score=0,completed_at="'2030-01-01T00:00:00Z'")
    failed=query("MarkJudgeOutboxFailedResult",**identity,last_error="'failed rejudge probe'",completed_at="'2030-01-02T00:00:00Z'")
    rows = sql(f"""
BEGIN;
SET LOCAL app.tenant_id='{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
DELETE FROM submission_judge_outbox WHERE tenant_id={SCHOOL_ID} AND submission_id={submission};
CREATE TEMP TABLE dispatch_created AS {create};
SELECT 'projection|' || source_owner_id || '|' || source_course_id || '|' || student_id || '|' || item_id
FROM dispatch_created;
INSERT INTO assignment(id,tenant_id,course_id,title,due_at,max_attempts,late_policy,status)
SELECT 989000000000006001,tenant_id,course_id,'Unrelated dispatch parent',due_at,1,1,1
FROM assignment WHERE tenant_id={SCHOOL_ID} AND id={assignment};
INSERT INTO assignment_item(tenant_id,assignment_id,item_id,score,seq)
SELECT tenant_id,989000000000006001,item_id,score,seq
FROM assignment_item WHERE tenant_id={SCHOOL_ID} AND assignment_id={assignment} AND seq={assignment_item};
DO $$ BEGIN
    BEGIN
        INSERT INTO submission_judge_outbox(tenant_id,submission_id,assignment_item_seq,assignment_id,status)
        VALUES ({SCHOOL_ID},{submission},2,989000000000006001,1);
        RAISE EXCEPTION 'an unrelated submission entered the assignment queue';
    EXCEPTION WHEN foreign_key_violation THEN NULL; END;
END $$;
UPDATE submission_judge_outbox SET next_attempt_at='2000-01-01' WHERE tenant_id={SCHOOL_ID} AND submission_id={submission} AND assignment_item_seq={assignment_item};
RESET ROLE;
SET LOCAL ROLE chaimir_maintenance_teaching;
CREATE TEMP TABLE dispatch_claimed AS WITH claimed AS ({claim}) SELECT * FROM claimed;
SELECT 'claimed|' || count(*) || '|' || min(source_owner_id) || '|' || min(student_id) || '|' || min(retry_count)
FROM dispatch_claimed WHERE submission_id={submission} AND assignment_item_seq={assignment_item};
RESET ROLE;
SET LOCAL ROLE chaimir_app;
{retry};
SELECT 'retry|' || status || '|' || retry_count || '|' || (lease_until IS NULL) || '|' || (next_attempt_at > clock_timestamp())
FROM submission_judge_outbox WHERE tenant_id={SCHOOL_ID} AND submission_id={submission} AND assignment_item_seq={assignment_item};
RESET ROLE;
SET LOCAL ROLE chaimir_maintenance_teaching;
CREATE TEMP TABLE dispatch_early AS WITH claimed AS ({claim}) SELECT * FROM claimed;
SELECT 'backoff|' || count(*) FROM dispatch_early WHERE submission_id={submission} AND assignment_item_seq={assignment_item};
RESET ROLE;
SET LOCAL ROLE chaimir_app;
UPDATE submission_judge_outbox SET next_attempt_at='2000-01-01' WHERE tenant_id={SCHOOL_ID} AND submission_id={submission} AND assignment_item_seq={assignment_item};
RESET ROLE;
SET LOCAL ROLE chaimir_maintenance_teaching;
{claim};
RESET ROLE;
SET LOCAL ROLE chaimir_app;
{complete};
{result};
SELECT 'zero|' || status || '|' || score || '|' || (completed_at IS NOT NULL)
FROM submission_judge_outbox WHERE tenant_id={SCHOOL_ID} AND submission_id={submission} AND assignment_item_seq={assignment_item};
{failed};
SELECT 'failure|' || status || '|' || last_error || '|' || (lease_until IS NULL)
FROM submission_judge_outbox WHERE tenant_id={SCHOOL_ID} AND submission_id={submission} AND assignment_item_seq={assignment_item};
ROLLBACK;
""").splitlines()
    require({f"projection|{teacher}|{course}|{student}|{item_id}",
             f"claimed|1|{teacher}|{student}|1", "retry|1|1|true|true", "backoff|0", "zero|3|0|true",
             "failure|3|failed rejudge probe|true"} <= set(rows),
            f"{mode}: dispatch source joins, narrow maintenance access, lease retry and result writes disagree: {rows}")
    for column in ("content_ref", "manual_score", "comment"):
        require(sql(f"SELECT has_column_privilege('chaimir_maintenance_teaching','submission','{column}','SELECT')") == "f",
                "dispatch maintenance must not gain student answers, comments or grades")
    print(f"{mode}: normalized M6 dispatch, same-assignment constraints, narrow grants, leases and zero/failed results passed", flush=True)


def verify_execution_storage(sql, mode):
    task = sql(f"SELECT id FROM judge_task WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    append = sqlc_query("judge", "AppendJudgeResult")
    latest = sqlc_query("judge", "GetJudgeTaskWithResult").removesuffix(";")
    latest = latest.replace("$1", SCHOOL_ID).replace("$2", task)
    results = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
DELETE FROM judge_result WHERE tenant_id={SCHOOL_ID} AND task_id={task};
SELECT 'absent|' || result_version FROM ({latest}) visible;
PREPARE append_result (bigint,bigint,boolean,int,int,jsonb,jsonb,bigint,boolean) AS {append}
EXECUTE append_result({task},{SCHOOL_ID},true,10,10,'[]','{{"actions":[]}}',NULL,true);
SELECT 'first|' || version || '|' || is_rejudge FROM judge_result WHERE tenant_id={SCHOOL_ID} AND task_id={task};
EXECUTE append_result({task},{SCHOOL_ID},false,5,10,'[]','{{"actions":[]}}',NULL,true);
SELECT 'history|' || count(*) || '|' || max(version) FROM judge_result WHERE tenant_id={SCHOOL_ID} AND task_id={task};
SELECT 'latest|' || result_version || '|' || score FROM ({latest}) visible;
DO $$ BEGIN
    BEGIN
        INSERT INTO judge_result (task_id,tenant_id,version,passed,score,max_score,judged_at)
        VALUES ({task},{SCHOOL_ID},1,true,10,10,now());
        RAISE EXCEPTION 'duplicate result version accepted';
    EXCEPTION WHEN unique_violation THEN NULL;
    END;
END $$;
ROLLBACK;
""").splitlines()
    require({"absent|0", "first|1|true", "history|2|2", "latest|2|5"} <= set(results),
            f"{mode}: result identity must be task/version, retain history and allow first-result rejudge: {results}")

    first_package = 989000000000001000
    first_session = 989000000000002000
    owner = sql(f"SELECT id FROM account WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    create = sqlc_query("sim", "CreateSimSession")
    get = sqlc_query("sim", "GetSimSession")
    archive = sqlc_query("sim", "ArchiveSimSession")
    archive_scope = sqlc_query("sim", "ArchiveSimSessionsByScopeRef")
    count = sqlc_query("sim", "CountActiveIsolatedSimSessions").removesuffix(";").replace("$1", SCHOOL_ID)
    get_package = (sqlc_query("sim", "GetSimSessionWithPackage").removesuffix(";")
                   .replace("$1", SCHOOL_ID).replace("$2", str(first_session + 2)))
    results = sql(f"""
BEGIN;
INSERT INTO sim_package(id,code,version,name,category,max_nodes,max_tick,max_events,bundle_key,bundle_hash,entry,backend_adapter,author_type,author_id,status)
SELECT {first_package}+kind,
       CASE kind WHEN 1 THEN 'builtin__db_refactor_probe' WHEN 2 THEN 'teacher_{owner}__db_refactor_probe' ELSE 'org_probe__db_refactor_probe' END,
       '1.0.0','Execution storage probe','consensus',1,100,100,'fixture',decode(repeat('aa',32),'hex'),
       CASE WHEN kind=1 THEN NULL ELSE 'main.mjs' END,CASE WHEN kind=1 THEN NULL ELSE 'package-runner' END,
       kind,CASE WHEN kind=2 THEN {owner} ELSE NULL END,3
FROM generate_series(1,3) kind;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
PREPARE create_session (bigint,bigint,bigint,varchar,varchar,bigint,bigint,jsonb) AS {create}
CREATE TEMP TABLE baseline_quota AS SELECT ({count}) AS active_count;
EXECUTE create_session({first_session}+1,{SCHOOL_ID},{first_package}+1,'experiment:2026:instance:probe1','db-probe-scope',{owner},42,'{{}}');
EXECUTE create_session({first_session}+2,{SCHOOL_ID},{first_package}+2,'experiment:2026:instance:probe2','db-probe-scope',{owner},42,'{{}}');
EXECUTE create_session({first_session}+3,{SCHOOL_ID},{first_package}+3,'experiment:2026:instance:probe3','db-probe-scope',{owner},42,'{{}}');
PREPARE get_session (bigint,bigint) AS {get}
EXECUTE get_session({SCHOOL_ID},{first_session}+1);
SELECT 'quota|' || (({count})-active_count) FROM baseline_quota;
SELECT 'joined|' || author_type FROM ({get_package}) visible;
PREPARE archive_session (bigint,bigint) AS {archive}
EXECUTE archive_session({SCHOOL_ID},{first_session}+2);
SELECT 'after-one|' || (({count})-active_count) FROM baseline_quota;
PREPARE archive_scope (bigint,varchar,varchar) AS {archive_scope}
EXECUTE archive_scope({SCHOOL_ID},'db-probe-scope','experiment:2026:instance:probe3');
SELECT 'after-scope|' || (({count})-active_count) FROM baseline_quota;
SELECT 'status|' || status || '|' || count(*) FROM sim_session
WHERE tenant_id={SCHOOL_ID} AND id BETWEEN {first_session}+1 AND {first_session}+3 GROUP BY status;
ROLLBACK;
""").splitlines()
    require({"quota|2", "joined|2", "after-one|1", "after-scope|0", "status|1|1", "status|2|2"} <= set(results),
            f"{mode}: package-derived execution, isolated-only quota and scope archive must agree: {results}")
    print(f"{mode}: task/version result history and package-derived simulation execution/quota/archive passed", flush=True)


def verify_sms_code_storage(sql, mode):
    key = "tenant_id,phone_hash,scene"
    primary_key = sql("SELECT string_agg(a.attname, ',' ORDER BY key.ordinality) "
                      "FROM pg_constraint con "
                      "JOIN LATERAL unnest(con.conkey) WITH ORDINALITY AS key(attnum, ordinality) ON true "
                      "JOIN pg_attribute a ON a.attrelid=con.conrelid AND a.attnum=key.attnum "
                      "WHERE con.conrelid='sms_code'::regclass AND con.contype='p'")
    require(primary_key == key and
            sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                "AND table_name='sms_code' AND column_name IN ('id','created_at','used')") == "0" and
            sql("SELECT count(*) FROM pg_indexes WHERE schemaname='public' AND tablename='sms_code' "
                "AND indexname='idx_sms_code_expire_at' AND indexdef LIKE '%(expire_at)%'") == "1",
            f"{mode}: SMS state must use its natural key without history or consumed-marker fields and support expiry cleanup: {primary_key}")

    tenant_id = 989000000000000001
    create_code = sqlc_query("identity", "CreateSMSCode")
    consume_code = sqlc_query("identity", "ConsumeSMSCode")
    cleanup = sqlc_query("identity", "DeleteExpiredSMSCodes")
    result = sql(f"""
BEGIN;
SET LOCAL ROLE chaimir_maintenance_identity;
INSERT INTO tenant (id, code, name, type, status, deploy_mode)
VALUES ({tenant_id}, 'sms-refactor-{mode}', 'SMS refactor acceptance', 1, 1, 1);
RESET ROLE;
SET LOCAL app.tenant_id = '{tenant_id}';
SET LOCAL ROLE chaimir_app;
PREPARE sms_code_create (bigint, bytea, bytea, smallint, timestamptz) AS {create_code}
EXECUTE sms_code_create({tenant_id}, decode(repeat('11',32),'hex'), decode(repeat('aa',32),'hex'), 1, now() + interval '5 minutes');
UPDATE sms_code SET verify_attempts = 3 WHERE tenant_id = {tenant_id} AND scene = 1;
EXECUTE sms_code_create({tenant_id}, decode(repeat('11',32),'hex'), decode(repeat('bb',32),'hex'), 1, now() + interval '6 minutes');
SELECT 'replacement|' || count(*)::text || '|' || min(encode(code_hash,'hex')) || '|' || min(verify_attempts::text)
FROM sms_code WHERE tenant_id = {tenant_id} AND scene = 1;
PREPARE sms_code_consume (bigint, bytea, smallint) AS {consume_code}
SAVEPOINT sms_code_consume;
EXECUTE sms_code_consume({tenant_id}, decode(repeat('11',32),'hex'), 1);
SELECT 'consumed|' || count(*)::text FROM sms_code WHERE tenant_id = {tenant_id} AND scene = 1;
ROLLBACK TO SAVEPOINT sms_code_consume;
SELECT 'restored|' || count(*)::text || '|' || min(encode(code_hash,'hex')) FROM sms_code WHERE tenant_id = {tenant_id} AND scene = 1;
EXECUTE sms_code_create({tenant_id}, decode(repeat('11',32),'hex'), decode(repeat('cc',32),'hex'), 2, now() - interval '1 minute');
RESET ROLE;
SET LOCAL ROLE chaimir_maintenance_identity;
PREPARE sms_code_cleanup (integer) AS {cleanup}
EXECUTE sms_code_cleanup(10);
SELECT 'retained|' || count(*)::text || '|' || min(encode(code_hash,'hex'))
FROM sms_code WHERE tenant_id = {tenant_id} AND scene = 1;
SELECT 'expired|' || count(*)::text FROM sms_code WHERE tenant_id = {tenant_id} AND scene = 2;
ROLLBACK;
""")
    require("replacement|1|" + "bb" * 32 + "|0" in result.splitlines() and "consumed|0" in result.splitlines() and
            "restored|1|" + "bb" * 32 in result.splitlines(),
            f"{mode}: re-sending replaces the sole row, and transactional consumption deletes then rollback restores it: {result!r}")
    require("DELETE 1" in result.splitlines() and "retained|1|" + "bb" * 32 in result.splitlines() and
            "expired|0" in result.splitlines(),
            f"{mode}: cleanup must delete expired credentials while retaining the current unexpired credential: {result!r}")


def verify_activation_code_storage(sql, mode):
    primary_key = sql("SELECT string_agg(a.attname, ',' ORDER BY key.ordinality) "
                      "FROM pg_constraint con "
                      "JOIN LATERAL unnest(con.conkey) WITH ORDINALITY AS key(attnum, ordinality) ON true "
                      "JOIN pg_attribute a ON a.attrelid=con.conrelid AND a.attnum=key.attnum "
                      "WHERE con.conrelid='activation_code'::regclass AND con.contype='p'")
    require(primary_key == "code_hash" and
            sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                "AND table_name='activation_code' AND column_name IN ('id','created_at')") == "0" and
            sql("SELECT count(*) FROM pg_indexes WHERE schemaname='public' AND tablename='activation_code' "
                "AND indexname='idx_activation_code_expire_at' AND indexdef LIKE '%(expire_at)%'") == "1",
            f"{mode}: activation codes must use their unique HMAC as natural key and support expiry cleanup: {primary_key}")

    tenant_id = 989000000000000002
    first_account = 989000000000000003
    second_account = 989000000000000004
    create_code = sqlc_query("identity", "CreateActivationCode")
    consume_code = sqlc_query("identity", "ConsumeActivationCode")
    delete_account_codes = sqlc_query("identity", "DeleteActivationCodesForAccount")
    cleanup = sqlc_query("identity", "DeleteExpiredActivationCodes")
    result = sql(f"""
BEGIN;
SET LOCAL ROLE chaimir_maintenance_identity;
INSERT INTO tenant (id, code, name, type, status, deploy_mode)
VALUES ({tenant_id}, 'activation-refactor-{mode}', 'Activation refactor acceptance', 1, 1, 1);
INSERT INTO account (id, tenant_id, phone_enc, phone_hash, name, base_identity, status)
VALUES ({first_account}, {tenant_id}, decode(repeat('11',32),'hex'), decode(repeat('11',32),'hex'), 'activation-a', 2, 3),
       ({second_account}, {tenant_id}, decode(repeat('22',32),'hex'), decode(repeat('22',32),'hex'), 'activation-b', 2, 3);
RESET ROLE;
SET LOCAL app.tenant_id = '{tenant_id}';
SET LOCAL ROLE chaimir_app;
PREPARE activation_code_create (bigint, bigint, bytea, timestamptz) AS {create_code}
EXECUTE activation_code_create({tenant_id}, {first_account}, decode(repeat('aa',32),'hex'), now() + interval '1 hour');
EXECUTE activation_code_create({tenant_id}, {first_account}, decode(repeat('bb',32),'hex'), now() + interval '1 hour');
EXECUTE activation_code_create({tenant_id}, {second_account}, decode(repeat('cc',32),'hex'), now() - interval '1 minute');
EXECUTE activation_code_create({tenant_id}, {second_account}, decode(repeat('dd',32),'hex'), now() + interval '1 hour');
PREPARE activation_code_consume (bigint, bigint, bytea) AS {consume_code}
EXECUTE activation_code_consume({tenant_id}, {first_account}, decode(repeat('aa',32),'hex'));
PREPARE activation_code_delete_account (bigint, bigint) AS {delete_account_codes}
EXECUTE activation_code_delete_account({tenant_id}, {first_account});
SELECT 'first-account|' || count(*)::text FROM activation_code WHERE tenant_id = {tenant_id} AND account_id = {first_account};
RESET ROLE;
SET LOCAL ROLE chaimir_maintenance_identity;
PREPARE activation_code_cleanup (integer) AS {cleanup}
EXECUTE activation_code_cleanup(10);
SELECT 'second-account|' || count(*)::text || '|' || min(encode(code_hash,'hex'))
FROM activation_code WHERE tenant_id = {tenant_id} AND account_id = {second_account};
SELECT 'expired|' || count(*)::text FROM activation_code WHERE tenant_id = {tenant_id} AND expire_at <= now();
ROLLBACK;
""")
    require(result.splitlines().count("DELETE 1") >= 2 and "first-account|0" in result.splitlines(),
            f"{mode}: activation must consume the used code and clear other codes for that account atomically: {result!r}")
    require("second-account|1|" + "dd" * 32 in result.splitlines() and
            "expired|0" in result.splitlines(),
            f"{mode}: expiry cleanup must remove expired activation codes and preserve live credentials: {result!r}")


def verify_contest_ladder_storage(sql, mode):
    require(sql("SELECT count(*) FROM information_schema.tables WHERE table_schema='public' AND table_name='ladder_rank'") == "0",
            "retired ladder_rank must not remain as storage or compatibility view")
    require(sql("SELECT data_type FROM information_schema.columns WHERE table_schema='public' AND table_name='battle_rating' AND column_name='score'") == "double precision",
            "recursive ELO must retain its computation precision")
    require(sql("SELECT 'security_invoker=true'=ANY(reloptions) FROM pg_class WHERE oid='contest_ladder'::regclass") == "t",
            "live leaderboard must enforce the caller's tenant privileges")
    contest, problem = 9223000000000080000, 1
    teams = [9223000000000080010+n for n in range(4)]
    submission = 9223000000000080100
    account = sql(f"SELECT id FROM account WHERE tenant_id={SCHOOL_ID} AND status<>5 ORDER BY id LIMIT 1")
    team_rows = ",".join(f"({team},{SCHOOL_ID},{contest},'projection-{n}',2)" for n,team in enumerate(teams))
    members = ",".join(f"({SCHOOL_ID},{team},{account},{SCHOOL_ID})" for team in teams)
    def listing(limit, offset):
        return (sqlc_query("contest", "ListLadder").removesuffix(";")
                .replace("$1", str(SCHOOL_ID)).replace("$2", str(contest))
                .replace("$3", str(limit)).replace("$4", str(offset)))
    query = f"""
BEGIN;
SET LOCAL app.tenant_id='{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
INSERT INTO contest (id,tenant_id,organizer_id,name,mode,team_mode,signup_start,signup_end,start_at,end_at,status)
VALUES ({contest},{SCHOOL_ID},{account},'CI projection',1,1,now()-interval '3 hours',now()-interval '2 hours',now()-interval '1 hour',now()+interval '1 hour',1);
INSERT INTO contest_problem (tenant_id,contest_id,item_id,score,seq)
SELECT {SCHOOL_ID},{contest},id,100,{problem} FROM content_item WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1;
UPDATE contest SET status=3 WHERE tenant_id={SCHOOL_ID} AND id={contest};
INSERT INTO team (id,tenant_id,contest_id,name,status) VALUES {team_rows};
INSERT INTO team_member (tenant_id,team_id,account_id,member_tenant_id) VALUES {members};
INSERT INTO solve_submission (id,tenant_id,contest_id,problem_seq,team_id,submitter_tenant_id,submitter_id,judge_status,passed,score,submitted_at)
SELECT {submission}+n,{SCHOOL_ID},{contest},{problem},team,{SCHOOL_ID},{account},2,true,score,time
FROM (VALUES (0,{teams[0]},60,'2001-01-01'::timestamptz),
             (1,{teams[0]},80,'2001-01-03'::timestamptz),
             (2,{teams[0]},80,'2001-01-02'::timestamptz),
             (3,{teams[1]},80,'2001-01-02'::timestamptz),
             (4,{teams[2]},100,'2001-01-04'::timestamptz)) AS source(n,team,score,time);
INSERT INTO solve_submission (id,tenant_id,contest_id,problem_seq,team_id,submitter_tenant_id,submitter_id)
VALUES ({submission}+5,{SCHOOL_ID},{contest},{problem},{teams[3]},{SCHOOL_ID},{account});
SELECT 'best|' || score || '|' || solved_count || '|' || (last_solve_at='2001-01-02'::timestamptz)::text
FROM contest_ladder WHERE tenant_id={SCHOOL_ID} AND contest_id={contest} AND team_id={teams[0]};
SELECT 'page|' || team_id || '|' || rank FROM ({listing(1,1)}) current;
SELECT 'pending|' || score || '|' || solved_count || '|' || rank FROM contest_ladder WHERE tenant_id={SCHOOL_ID} AND contest_id={contest} AND team_id={teams[3]};
INSERT INTO cheat_record (id,tenant_id,contest_id,team_id,type,evidence,action,operator_id)
VALUES ({submission}+10,{SCHOOL_ID},{contest},{teams[2]},1,'{{}}',3,{account});
SELECT 'disqualified|' || team_id || '|' || rank FROM ({listing(1,0)}) current;
INSERT INTO cheat_record (id,tenant_id,contest_id,team_id,type,evidence,action,operator_id)
VALUES ({submission}+11,{SCHOOL_ID},{contest},{teams[0]},1,'{{"penalty_score":100}}',2,{account});
SELECT 'penalty|' || score FROM contest_ladder WHERE tenant_id={SCHOOL_ID} AND contest_id={contest} AND team_id={teams[0]};
SAVEPOINT rejudge;
UPDATE solve_submission SET passed=false,score=0,judge_status=1 WHERE tenant_id={SCHOOL_ID} AND contest_id={contest} AND team_id={teams[1]};
SELECT 'rejudge|' || score || '|' || solved_count || '|' || (last_solve_at IS NULL)::text FROM contest_ladder WHERE tenant_id={SCHOOL_ID} AND contest_id={contest} AND team_id={teams[1]};
ROLLBACK TO SAVEPOINT rejudge;
SELECT 'rollback|' || score FROM contest_ladder WHERE tenant_id={SCHOOL_ID} AND contest_id={contest} AND team_id={teams[1]};
UPDATE contest SET mode=2,match_mode=2 WHERE tenant_id={SCHOOL_ID} AND id={contest};
INSERT INTO battle_rating (tenant_id,contest_id,team_id,score) VALUES ({SCHOOL_ID},{contest},{teams[0]},1000.123456789012),({SCHOOL_ID},{contest},{teams[1]},1000.123456789013);
SELECT 'precision|' || (score=1000.123456789012::float8)::text FROM battle_rating WHERE tenant_id={SCHOOL_ID} AND contest_id={contest} AND team_id={teams[0]};
SELECT 'battle|' || team_id || '|' || rank || '|' || solved_count || '|' || (last_solve_at IS NULL)::text FROM ({listing(1,0)}) current;
SET LOCAL app.tenant_id='0';
SELECT 'rls|' || count(*) FROM contest_ladder WHERE contest_id={contest};
ROLLBACK;
"""
    lines = set(sql(query).splitlines())
    require({"best|80|1|true", f"page|{teams[0]}|2", "pending|0|0|4",
             f"disqualified|{teams[0]}|1", "penalty|0", "rejudge|0|0|true",
             "rollback|80", "precision|true", f"battle|{teams[1]}|1|0|true", "rls|0"} <= lines,
            f"{mode}: live ranking must follow authoritative solve/penalty facts, stable ordering, rollback and precise ELO: {lines}")
    for invalid in ("NaN", "Infinity", "-Infinity"):
        sql("BEGIN; INSERT INTO battle_rating (tenant_id,contest_id,team_id,score) "
            f"SELECT tenant_id,contest_id,team_id,'{invalid}'::float8 FROM battle_rating LIMIT 1",
            error="battle_rating_score_check")
    print(f"{mode}: source-derived ladder, best-score ties, pagination, disqualification, rejudge rollback, RLS and ELO precision passed", flush=True)



def verify_business_composition_references(sql, mode):
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND table_name IN ('contest_problem','vuln_problem') AND column_name='composition_snapshot'") == "0",
            "business modules must reference the unique M2 frozen registry")
    require(sql("SELECT count(*) FROM pg_constraint WHERE conrelid IN ('contest_problem'::regclass,'vuln_problem'::regclass) AND confrelid='sandbox_composition'::regclass AND contype='f'") == "2",
            "contest and vulnerability frozen references require registry foreign keys")
    compact = sql("SELECT count(*) FILTER (WHERE env ?| ARRAY['id','composition_snapshot'] OR c.composition_digest IS NULL), count(*) "
                  "FROM experiment e CROSS JOIN LATERAL jsonb_array_elements(e.components->'envs') env "
                  "LEFT JOIN sandbox_composition c ON c.composition_digest=env->>'composition_digest'")
    invalid, count = map(int, compact.split('|'))
    require(invalid == 0 and count > 0, f"experiment environments must contain only registered references: {compact}")
    experiment = sql(f"SELECT e.id FROM experiment e WHERE e.tenant_id={SCHOOL_ID} AND jsonb_array_length(e.components->'envs')>0 ORDER BY e.id LIMIT 1")
    context = f"BEGIN; SET LOCAL ROLE chaimir_app; SET LOCAL app.tenant_id='{SCHOOL_ID}'; "
    missing = 'sha256:' + '0' * 64
    sql(context + f"UPDATE experiment SET components=jsonb_set(components,'{{envs,0,composition_digest}}',to_jsonb('{missing}'::text)) WHERE id={experiment}",
        error="experiment composition reference is not registered")
    sql(context + f"UPDATE experiment SET components=jsonb_set(components,'{{envs,0,id}}','\"redundant\"') WHERE id={experiment}",
        error="invalid experiment composition reference")
    sql(context + f"UPDATE experiment SET components=jsonb_set(components,'{{envs}}',(components->'envs') || jsonb_build_array(components->'envs'->0)) WHERE id={experiment}",
        error="duplicate experiment environment id")
    for table in ("contest_problem", "vuln_problem"):
        draft = "content_item_id=NULL," if table == "vuln_problem" else ""
        editable = (f"UPDATE contest SET status=1 WHERE tenant_id={SCHOOL_ID} AND id IN "
                    f"(SELECT contest_id FROM contest_problem WHERE tenant_id={SCHOOL_ID}); "
                    if table == "contest_problem" else "")
        sql(context + editable + f"UPDATE {table} SET {draft} composition_digest='{missing}' WHERE tenant_id={SCHOOL_ID}",
            error=table + "_composition_digest_fkey")
    sql(f"BEGIN; SET LOCAL app.tenant_id='0'; DELETE FROM sandbox_composition WHERE composition_digest=(SELECT components->'envs'->0->>'composition_digest' FROM experiment WHERE id={experiment})",
        error="composition is referenced by an experiment")
    sql(context + f"UPDATE experiment SET components=components WHERE id={experiment}; ROLLBACK")
    print(f"{mode}: M7/M8 digest-only storage, registered-reference rejection, duplicate ID rejection and cross-RLS deletion protection passed", flush=True)


def verify_judge_composition_references(sql, mode):
    retired = sql("SELECT table_name || '.' || column_name FROM information_schema.columns WHERE table_schema='public' AND "
                  "((table_name IN ('sso_config','content_category','chapter','lesson','alert_rule','grade_level_config') AND column_name IN ('created_at','updated_at')) "
                  "OR (table_name='judger' AND column_name IN ('executor_ref','default_timeout_sec')))")
    require(retired == "", f"retired catalog/config metadata still exists: {retired}")
    require(sql("SELECT count(*) FROM judger WHERE timeout_sec <= 0 OR resource_spec ? 'timeout_sec'") == "0", "catalog must have one positive timeout")
    sql("BEGIN; UPDATE judger SET timeout_sec=0 WHERE code='theory-question'", error="check constraint")
    sql("BEGIN; UPDATE judger SET resource_spec=resource_spec || '{\"timeout_sec\":99}'::jsonb WHERE code='theory-question'", error="check constraint")
    sql("BEGIN; UPDATE judger SET composition_digest=(SELECT composition_digest FROM sandbox_composition LIMIT 1) WHERE code='theory-question'", error="check constraint")
    sql("BEGIN; UPDATE judger SET resource_spec=resource_spec || '{\"pending_composition\":{}}'::jsonb WHERE code='theory-question'", error="check constraint")
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND table_name='judger' AND column_name='created_at'") == "0",
            "catalog creation metadata has no product consumer")
    require(sql("SELECT count(*) FROM pg_constraint WHERE conrelid IN ('judger'::regclass,'judge_task'::regclass) AND confrelid='sandbox_composition'::regclass AND contype='f'") == "2",
            "catalog and historical tasks each require their own immutable composition FK")
    require(sql("SELECT count(*) FROM judger WHERE resource_spec ?| ARRAY['composition_snapshot','execution_sidecars'] OR (composition_digest IS NOT NULL AND resource_spec ? 'pending_composition')") == "0",
            "compiled catalog must not duplicate M2 snapshot or pending declaration")
    require(sql("SELECT count(*) FROM judge_task WHERE input_snapshot ?| ARRAY['composition_snapshot','execution_sidecars','judger_version','code_hash']") == "0",
            "tasks must not duplicate composition, sidecars, executor label or code digest")
    require(sql("SELECT count(*) FROM judge_task t JOIN sandbox_composition c USING(composition_digest) WHERE c.snapshot->'spec'->>'access_profile'<>'judge-private'") == "0",
            "judge task execution facts must remain private")
    context = f"BEGIN; SET LOCAL ROLE chaimir_app; SET LOCAL app.tenant_id='{SCHOOL_ID}'; "
    missing = 'sha256:' + '0' * 64
    sql(context + f"UPDATE judge_task SET composition_digest='{missing}' WHERE tenant_id={SCHOOL_ID}", error="accepted judge task composition is immutable")
    sql("BEGIN; SET LOCAL ROLE chaimir_maintenance_judge; UPDATE judger SET composition_digest='" + missing + "' WHERE code='testcase-evm'", error="judger_composition_digest_fkey")
    # An insert proves the FK separately from the update identity guard.
    sql(context + f"INSERT INTO judge_task(id,tenant_id,judger_id,source_ref,source_owner_id,source_course_id,source_scope,submitter_tenant_id,submitter_id,problem_ref,composition_digest,status) "
        f"SELECT 9223000000000099900,tenant_id,judger_id,'ci:missing-composition',source_owner_id,source_course_id,source_scope,submitter_tenant_id,submitter_id,'ci:missing','{missing}',1 "
        f"FROM judge_task WHERE tenant_id={SCHOOL_ID} LIMIT 1", error="judge_task_composition_digest_fkey")
    for key in ('composition_snapshot','execution_sidecars','judger_version','code_hash'):
        sql(context + f"UPDATE judge_task SET input_snapshot=input_snapshot || jsonb_build_object('{key}','redundant') WHERE tenant_id={SCHOOL_ID}", error="check constraint")
    sql("BEGIN; UPDATE judger SET resource_spec=resource_spec || jsonb_build_object('composition_snapshot','{}'::jsonb) WHERE code='testcase-evm'", error="check constraint")
    sql("BEGIN; UPDATE judger SET resource_spec=resource_spec || jsonb_build_object('pending_composition','{}'::jsonb) WHERE composition_digest IS NOT NULL", error="check constraint")
    sql("BEGIN; UPDATE judger SET resource_spec=resource_spec || jsonb_build_object('execution_sidecars','[]'::jsonb) WHERE code='testcase-evm'", error="check constraint")
    pending = sql("BEGIN; UPDATE judger SET composition_digest=NULL, resource_spec=jsonb_set(resource_spec,'{pending_composition}', "
                  "jsonb_build_object('spec',c.snapshot->'spec','private_sidecars',c.snapshot->'private_sidecars')) "
                  "FROM sandbox_composition c WHERE judger.composition_digest=c.composition_digest AND judger.code='testcase-evm'; "
                  "SELECT resource_spec->'pending_composition'->'spec'->>'access_profile', "
                  "jsonb_array_length(resource_spec->'pending_composition'->'private_sidecars'), "
                  "resource_spec ? 'execution_sidecars' FROM judger WHERE code='testcase-evm'; ROLLBACK")
    require("judge-private|1|f" in pending.splitlines(), "pending recovery must hold the sole private-container input")
    # Removing the catalog pointer cannot rewrite an already accepted task's frozen environment.
    unchanged = sql(f"BEGIN; SET LOCAL app.tenant_id='{SCHOOL_ID}'; UPDATE judger SET composition_digest=NULL WHERE code='testcase-evm'; "
                    "SELECT count(*) FROM judge_task t JOIN judger j ON j.id=t.judger_id JOIN sandbox_composition c ON c.composition_digest=t.composition_digest "
                    "WHERE j.code='testcase-evm' AND j.composition_digest IS NULL; ROLLBACK").splitlines()[-2]
    require(int(unchanged)>0, "historical task composition must be independent of mutable catalog state")
    sql("BEGIN; DELETE FROM sandbox_composition WHERE composition_digest=(SELECT composition_digest FROM judger WHERE code='testcase-evm')", error="foreign key constraint")
    print(f"{mode}: M3 digest-only catalog/task references, retired input rejection, pending declaration exclusion and independent task history passed", flush=True)


def verify_contest_ladder_plan(sql, mode):
    base = 9223000000000100000
    actor = sql(f"SELECT id FROM account WHERE tenant_id={SCHOOL_ID} AND status<>5 ORDER BY id LIMIT 1")
    query = (sqlc_query('contest','ListLadder').removesuffix(';').replace('$1',SCHOOL_ID)
             .replace('$2',str(base)).replace('$3','50').replace('$4','0'))
    output = sql(f"""BEGIN;
SET LOCAL app.tenant_id='{SCHOOL_ID}';
INSERT INTO contest(id,tenant_id,organizer_id,name,mode,team_mode,signup_start,signup_end,start_at,end_at,status)
SELECT {base}+n,{SCHOOL_ID},{actor},'CI scale '||n,1,1,now()-interval '3 hours',now()-interval '2 hours',now()-interval '1 hour',now()+interval '1 hour',1 FROM generate_series(0,9) n;
INSERT INTO contest_problem(tenant_id,contest_id,item_id,score,seq)
SELECT {SCHOOL_ID},{base}+n,(SELECT id FROM content_item WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1),100,1 FROM generate_series(0,9) n;
UPDATE contest SET status=3 WHERE tenant_id={SCHOOL_ID} AND id BETWEEN {base} AND {base}+9;
INSERT INTO team(id,tenant_id,contest_id,name,status)
SELECT {base}+1000+n,{SCHOOL_ID},{base}+n/250,'CI team '||n,2 FROM generate_series(0,2499) n;
INSERT INTO team_member(tenant_id,team_id,account_id,member_tenant_id)
SELECT {SCHOOL_ID},{base}+1000+n,{actor},{SCHOOL_ID} FROM generate_series(0,2499) n;
INSERT INTO solve_submission(id,tenant_id,contest_id,problem_seq,team_id,submitter_tenant_id,submitter_id,judge_status,passed,score,submitted_at)
SELECT {base}+10000+n,{SCHOOL_ID},{base}+(n/20)/250,1,{base}+1000+n/20,{SCHOOL_ID},{actor},2,true,n%20,now()-(n%20)*interval '1 second'
FROM generate_series(0,49999) n;
ANALYZE contest; ANALYZE team; ANALYZE solve_submission; ANALYZE cheat_record;
SET LOCAL ROLE chaimir_app;
EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) {query};
ROLLBACK;""")
    start = output.index('[\n')
    plan, _ = json.JSONDecoder().raw_decode(output[start:])
    root = plan[0]
    def walk(node):
        yield node
        for child in node.get('Plans',[]):
            yield from walk(child)
    scans = [node for node in walk(root['Plan']) if node.get('Relation Name')=='solve_submission']
    require(root['Plan']['Actual Rows']==50 and scans, f"live ladder plan returned incorrect pagination: {root}")
    require(all(node['Actual Rows']*node['Actual Loops']<=5000 and node.get('Rows Removed by Filter',0)*node['Actual Loops']<=5000 for node in scans),
            f"leaderboard query must restrict source facts to the requested contest, not aggregate every contest: {scans}")
    print(f"{mode}: live ladder 50000 submissions/10 contests, bounded source scans and 50-row page, execution={root['Execution Time']}ms", flush=True)

def verify_sandbox_composition_storage(sql, mode):
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                "AND table_name='sandbox' AND column_name='composition_snapshot'") == "0",
            "sandbox instances must not duplicate the immutable composition snapshot")
    require(sql("SELECT count(*) FROM pg_constraint WHERE conrelid='sandbox'::regclass "
                "AND confrelid='sandbox_composition'::regclass AND contype='f' "
                "AND pg_get_constraintdef(oid)='FOREIGN KEY (composition_digest) REFERENCES sandbox_composition(composition_digest)'") == "1",
            "each sandbox composition must be bound to its immutable authoritative registry row")
    sandbox_id = sql(f"SELECT id FROM sandbox WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    require(sandbox_id.isdecimal(), "sandbox composition verification requires a seeded sandbox")
    sql(f"BEGIN; UPDATE sandbox SET composition_digest='sha256:{'0' * 64}' WHERE id={sandbox_id}",
        error="sandbox_composition_digest_fkey")
    sql(f"BEGIN; UPDATE sandbox SET access_profile=CASE WHEN access_profile=1 THEN 2 ELSE 1 END WHERE id={sandbox_id}",
        error="sandbox access profile must match its frozen composition")
    batch = (sqlc_query("sandbox", "ListCompositionSnapshots").removesuffix(";")
             .replace("sqlc.arg(composition_digests)",
                      f"ARRAY(SELECT DISTINCT composition_digest FROM sandbox WHERE tenant_id={SCHOOL_ID})"))
    require(sql(f"WITH frozen AS ({batch}) SELECT count(*) = (SELECT count(DISTINCT composition_digest) "
                f"FROM sandbox WHERE tenant_id={SCHOOL_ID}) AND count(*) > 0 FROM frozen") == "t",
            "batch snapshot reads must return exactly one authoritative row per distinct instance digest")
    scan = sqlc_query("sandbox", "ListImageRevocationCandidates").removesuffix(";")
    def candidates(admitted):
        return (scan.replace("sqlc.arg(after_id)", "0").replace("sqlc.arg(page_limit)", "10000")
                .replace("sqlc.arg(admitted_image_urls)", admitted))
    admitted = ("ARRAY(SELECT DISTINCT item->>'image_url' FROM sandbox_composition c "
                "CROSS JOIN LATERAL jsonb_array_elements(c.snapshot->'image_closure') AS item)")
    observations = sql(f"BEGIN; UPDATE sandbox SET status=1, image_security_revoked=false, resource_lease_token='', "
                       f"resource_lease_until=NULL WHERE id={sandbox_id}; "
                       f"SELECT 'admitted|' || count(*) FROM ({candidates(admitted)}) c WHERE id={sandbox_id}; "
                       f"SELECT 'revoked|' || count(*) FROM ({candidates('ARRAY[]::text[]')}) c WHERE id={sandbox_id}; ROLLBACK")
    require({"admitted|0", "revoked|1"} <= set(observations.splitlines()),
            f"image revocation must inspect the registry snapshot using its canonical digest field: {observations!r}")
    print(f"{mode}: normalized composition references, profile integrity, batch reads and image revocation selection passed", flush=True)



def verify_sandbox_identity_and_delivery(sql, mode):
    sandbox_id = sql(f"SELECT id FROM sandbox WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    expected = sql(f"SELECT source_ref || '|' || scope_ref FROM sandbox WHERE id={sandbox_id}")
    for field in ("source_ref", "scope_ref"):
        sql(f"BEGIN; UPDATE sandbox SET {field}={field} || ':changed' WHERE id={sandbox_id}",
            error="sandbox lifecycle source is immutable")
    require(sql(f"BEGIN; UPDATE sandbox SET source_ref=source_ref,scope_ref=scope_ref WHERE id={sandbox_id}; "
                "SELECT 1; ROLLBACK").splitlines().count("1") == 1,
            "same-source writes must preserve the immutable identity")
    def statement(name, values):
        query = sqlc_query("sandbox", name).removesuffix(";")
        for key, value in values.items():
            query = query.replace(f"sqlc.arg({key})", value)
        return query
    event_id = "9223000000000004300"
    inserted = statement("CreateSandboxLifecycleOutbox", {
        "id": event_id, "tenant_id": str(SCHOOL_ID), "sandbox_id": sandbox_id,
        "reason": "'ci-normalized'", "trace_id": "'ci-normalized-trace'", "event_type": "1",
        "occurred_at": "'2001-01-01'::timestamptz"})
    claimed = statement("ClaimSandboxLifecycleOutboxByID", {
        "id": event_id, "tenant_id": str(SCHOOL_ID), "max_attempts": "3", "stale_before": "now()",
        "lease_token": "'ci-normalized-lease'", "lease_until": "(now()+interval '1 minute')"})
    published = statement("MarkSandboxLifecycleOutboxPublished", {
        "id": event_id, "tenant_id": str(SCHOOL_ID), "lease_token": "'ci-normalized-lease'"})
    observed = sql(f"BEGIN; WITH event AS ({inserted}) "
                   "SELECT 'insert|' || source_ref || '|' || scope_ref FROM event; "
                   f"WITH event AS ({claimed}) SELECT 'claim|' || source_ref || '|' || scope_ref FROM event; "
                   f"WITH event AS ({published}) SELECT 'published|' || source_ref || '|' || scope_ref || '|' || status FROM event; "
                   f"SELECT 'time|' || (occurred_at='2001-01-01'::timestamptz)::text FROM sandbox_lifecycle_outbox WHERE id={event_id}; ROLLBACK")
    require({"insert|"+expected, "claim|"+expected, "published|"+expected+"|3", "time|true"} <= set(observed.splitlines()),
            f"lifecycle consumers must project the same authoritative source and retain event time: {observed!r}")
    print(f"{mode}: immutable sandbox identity and normalized lifecycle insert/claim/complete projection passed", flush=True)


def verify_sandbox_preparation_storage(sql, mode):
    columns = sql("SELECT COALESCE(string_agg(column_name || '|' || data_type || '|' || is_nullable, ',' ORDER BY column_name), '') "
                  "FROM information_schema.columns WHERE table_schema='public' AND table_name='sandbox' "
                  "AND column_name IN ('preparation_outcome','preparation_finished_at')")
    require(columns == "preparation_finished_at|timestamp with time zone|YES,preparation_outcome|smallint|YES",
            f"{mode}: sandbox preparation result must use nullable smallint and timestamptz fields: {columns}")
    constraint = sql("SELECT count(*) FROM pg_constraint c JOIN pg_class t ON t.oid=c.conrelid "
                     "JOIN pg_namespace n ON n.oid=t.relnamespace WHERE n.nspname='public' AND t.relname='sandbox' "
                     "AND c.conname='chk_sandbox_preparation_result' AND c.contype='c' "
                     "AND pg_get_constraintdef(c.oid) ILIKE '%preparation_outcome%' "
                     "AND pg_get_constraintdef(c.oid) ILIKE '%preparation_finished_at%'")
    require(constraint == "1", f"{mode}: preparation outcome and finish time must be null or set together")
    trigger = sql("SELECT count(*) FROM pg_trigger t JOIN pg_class r ON r.oid=t.tgrelid "
                  "JOIN pg_namespace n ON n.oid=r.relnamespace WHERE n.nspname='public' "
                  "AND r.relname='sandbox' AND t.tgname='sandbox_preparation_result_immutable' "
                  "AND NOT t.tgisinternal")
    require(trigger == "1", f"{mode}: recorded preparation results must be database-enforced immutable")
    index = sql("SELECT indexdef FROM pg_indexes WHERE schemaname='public' AND tablename='sandbox' "
                "AND indexname='idx_sandbox_tenant_preparation_finished'").lower()
    require("(tenant_id, preparation_finished_at)" in index and
            "where (preparation_outcome is not null)" in index,
            f"{mode}: preparation-window lookup index is missing or has the wrong predicate: {index}")

    candidate_ids = [line for line in sql(f"SELECT id FROM sandbox WHERE tenant_id={SCHOOL_ID} "
                                          "AND preparation_outcome IS NULL ORDER BY id LIMIT 2").splitlines()
                     if line.isdecimal()]
    require(len(candidate_ids) == 2, f"{mode}: preparation result test requires two seeded sandboxes")

    def update_phase_status(sandbox_id, phase, status):
        values = {1: str(SCHOOL_ID), 2: sandbox_id, 3: str(phase), 4: str(status)}
        query = sqlc_query("sandbox", "UpdateSandboxPhaseStatus").removesuffix(";")
        return re.sub(r"\$(\d+)", lambda match: values[int(match.group(1))], query)

    success_id, failure_id = candidate_ids
    metrics = (sqlc_query("sandbox", "ReadSandboxAlertMetrics").removesuffix(";")
               .replace("sqlc.arg(observed_at)::timestamptz", "clock_timestamp()")
               .replace("sqlc.arg(window_from)::timestamptz", "clock_timestamp() - interval '5 minutes'"))
    result = sql(f"""
BEGIN;
WITH changed AS ({update_phase_status(success_id, 4, 7)}) SELECT 'success-update|' || count(*) FROM changed;
SELECT 'success-before|' || preparation_outcome::text || '|' || preparation_finished_at::text FROM sandbox WHERE id={success_id};
WITH changed AS ({update_phase_status(success_id, 4, 6)}) SELECT 'success-retry|' || count(*) FROM changed;
SELECT 'success-after|' || preparation_outcome::text || '|' || preparation_finished_at::text FROM sandbox WHERE id={success_id};
WITH changed AS ({update_phase_status(failure_id, 1, 6)}) SELECT 'failure-update|' || count(*) FROM changed;
SELECT 'failed-rate|' || failed_rate::text FROM ({metrics}) AS metric;
DO $$
BEGIN
    BEGIN
        UPDATE sandbox SET preparation_outcome=2,
            preparation_finished_at=preparation_finished_at + interval '1 second' WHERE id={success_id};
        RAISE EXCEPTION 'sandbox preparation result immutability trigger is missing';
    EXCEPTION WHEN check_violation THEN
        NULL;
    END;
    BEGIN
        UPDATE sandbox SET preparation_finished_at=NULL WHERE id={success_id};
        RAISE EXCEPTION 'sandbox preparation result pair constraint is missing';
    EXCEPTION WHEN check_violation THEN
        NULL;
    END;
END
$$;
SELECT 'paired-constraint|ok';
ROLLBACK;
""")
    lines = set(result.splitlines())
    before = next((line.removeprefix("success-before|") for line in lines if line.startswith("success-before|")), "")
    after = next((line.removeprefix("success-after|") for line in lines if line.startswith("success-after|")), "")
    require({"success-update|1", "success-retry|1", "failure-update|1", "failed-rate|0.5", "paired-constraint|ok"} <= lines and
            before.startswith("1|") and after == before,
            f"{mode}: preparation result must be written once, immutable, paired, and used by failure-rate metrics: {result!r}")


def verify_teaching_grade_claims(sql, mode, connection):
    def query(name, **parameters):
        source = sqlc_query("teaching", name).removesuffix(";")
        for parameter, value in parameters.items():
            source = source.replace(f"sqlc.arg({parameter})", str(value))
            source = re.sub(r"@" + re.escape(parameter) + r"\b", str(value), source)
        return source

    def claim(limit):
        return query("ClaimPendingTeachingGradeEventOutbox", lease_token="'ci-grade-renewed'",
                     lease_until="(now() + interval '1 minute')", stale_before="now()", page_limit=limit)

    def finish(name, token, revision, **parameters):
        return query(name, tenant_id=SCHOOL_ID, revision=revision, lease_token=f"'{token}'", **parameters)

    first = "(SELECT min(revision) FROM ci_grade_claimed)"
    second = "(SELECT max(revision) FROM ci_grade_claimed)"
    stale_ack = finish("MarkTeachingGradeEventOutboxPublished", "ci-grade-expired", first)
    stale_failure = finish("MarkTeachingGradeEventOutboxFailed", "ci-grade-expired", first, last_error="'stale'")
    failed = finish("MarkTeachingGradeEventOutboxFailed", "ci-grade-renewed", first, last_error="'ci retry'")
    published = finish("MarkTeachingGradeEventOutboxPublished", "ci-grade-renewed", second)
    result = sql(f"""
BEGIN;
UPDATE teaching_grade_event_outbox SET status=3, lease_token='', lease_until=NULL;
INSERT INTO teaching_grade_event_outbox
    (lock_revision, tenant_id, course_id, student_id, trace_id, event_updated_at,
     status, retry_count, next_attempt_at, lease_token, lease_until)
SELECT c.grade_lock_revision, c.tenant_id, c.id, a.id, 'ci-grade-claim-' || n,
       now() - interval '1 day', CASE WHEN n=1001 THEN 1 WHEN n=1003 THEN 3 ELSE 2 END, 7,
       CASE WHEN n=1001 THEN now() + interval '1 day' ELSE now() - interval '1 day' END,
       CASE WHEN n=1001 OR n=1003 THEN '' ELSE 'ci-grade-expired' END,
       CASE WHEN n=1002 THEN now() + interval '1 day' WHEN n=1001 OR n=1003 THEN NULL
            ELSE now() - interval '1 day' END
FROM (SELECT * FROM course WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1) c
CROSS JOIN (SELECT id FROM account WHERE tenant_id={SCHOOL_ID} AND base_identity=1 ORDER BY id LIMIT 1) a
CROSS JOIN generate_series(1,1003) n;
CREATE TEMP TABLE ci_grade_before AS
SELECT revision, to_jsonb(o) AS state FROM teaching_grade_event_outbox o WHERE trace_id LIKE 'ci-grade-claim-%';
CREATE TEMP TABLE ci_grade_claimed (revision bigint PRIMARY KEY);
GRANT SELECT ON ci_grade_before, ci_grade_claimed TO chaimir_maintenance_teaching;
GRANT INSERT ON ci_grade_claimed TO chaimir_maintenance_teaching;
SET LOCAL ROLE chaimir_maintenance_teaching;
WITH claimed AS ({claim(1)}) INSERT INTO ci_grade_claimed SELECT revision FROM claimed;
DO $$ BEGIN
    IF (SELECT count(*) FROM ci_grade_claimed) <> 1 OR
       (SELECT count(*) FROM teaching_grade_event_outbox o JOIN ci_grade_before b USING (revision)
         WHERE to_jsonb(o) IS DISTINCT FROM b.state) <> 1 THEN
        RAISE EXCEPTION 'bounded reclaim changed unclaimed overdue deliveries';
    END IF;
    IF NOT EXISTS (SELECT FROM teaching_grade_event_outbox WHERE revision={first}
                   AND status=2 AND retry_count=8 AND lease_token='ci-grade-renewed' AND lease_until>now()) THEN
        RAISE EXCEPTION 'reclaim did not atomically replace the expired lease';
    END IF;
END $$;
{stale_ack};
{stale_failure};
DO $$ BEGIN
    IF NOT EXISTS (SELECT FROM teaching_grade_event_outbox WHERE revision={first}
                   AND status=2 AND lease_token='ci-grade-renewed' AND retry_count=8) THEN
        RAISE EXCEPTION 'expired owner acknowledged or failed a renewed delivery';
    END IF;
END $$;
{failed};
WITH claimed AS ({claim(1)}) INSERT INTO ci_grade_claimed SELECT revision FROM claimed;
{published};
DO $$ BEGIN
    IF (SELECT count(*) FROM ci_grade_claimed) <> 2 OR
       NOT EXISTS (SELECT FROM teaching_grade_event_outbox WHERE revision={first}
                    AND status=4 AND retry_count=8 AND next_attempt_at>now() AND last_error='ci retry'
                    AND lease_token='' AND lease_until IS NULL) OR
       NOT EXISTS (SELECT FROM teaching_grade_event_outbox WHERE revision={second}
                    AND status=3 AND retry_count=8 AND lease_token='' AND lease_until IS NULL) OR
       EXISTS (SELECT FROM teaching_grade_event_outbox o JOIN ci_grade_before b USING (revision)
                WHERE o.revision NOT IN (SELECT revision FROM ci_grade_claimed) AND to_jsonb(o) IS DISTINCT FROM b.state) THEN
        RAISE EXCEPTION 'reclaim must preserve backoff, future leases, published and unclaimed deliveries';
    END IF;
END $$;
SELECT 'bounded-reclaim-and-ownership|ok';
ROLLBACK;
""")
    require("bounded-reclaim-and-ownership|ok" in result.splitlines(), f"{mode}: teaching grade reclaim regression")

    sql(f"""
INSERT INTO teaching_grade_event_outbox
    (lock_revision, tenant_id, course_id, student_id, trace_id, event_updated_at,
     status, retry_count, next_attempt_at, lease_token, lease_until)
SELECT c.grade_lock_revision, c.tenant_id, c.id, a.id, 'ci-grade-lock-' || n, now(),
       2, 0, now(), 'ci-grade-expired', now() - interval '1 day'
FROM (SELECT * FROM course WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1) c
CROSS JOIN (SELECT id FROM account WHERE tenant_id={SCHOOL_ID} AND base_identity=1 ORDER BY id LIMIT 1) a
CROSS JOIN generate_series(1,2) n;
""")
    command, env = connection

    def scan():
        rows = sql(f"""
BEGIN;
SET LOCAL lock_timeout='2s';
SET LOCAL ROLE chaimir_maintenance_teaching;
{claim(2147483647)};
SELECT 'lock-scan|' || trace_id || '|' || retry_count || '|' || lease_token
FROM teaching_grade_event_outbox WHERE trace_id LIKE 'ci-grade-lock-%' ORDER BY trace_id;
ROLLBACK;
""").splitlines()
        return [row for row in rows if row.startswith("lock-scan|")]

    try:
        with ThreadPoolExecutor(max_workers=1) as executor, subprocess.Popen(
            [*command, "-q"], env=env, text=True, encoding="utf-8", stdin=subprocess.PIPE,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
        ) as locker:
            try:
                locker.stdin.write("BEGIN; SET LOCAL statement_timeout='5s';\n"
                                   "SELECT trace_id FROM teaching_grade_event_outbox WHERE trace_id='ci-grade-lock-1' FOR UPDATE;\n")
                locker.stdin.flush()
                locked = executor.submit(locker.stdout.readline).result(timeout=10).strip()
                require(locked == "ci-grade-lock-1", f"teaching delivery lock missing: {locked!r}")
                require(scan() == ["lock-scan|ci-grade-lock-1|0|ci-grade-expired",
                                   "lock-scan|ci-grade-lock-2|1|ci-grade-renewed"],
                        "teaching grade reclaim must skip an expired lease held by another transaction")
                locker.stdin.write("ROLLBACK;\n")
                locker.stdin.close()
                require(locker.wait(timeout=5) == 0, "teaching delivery lock session did not exit")
            finally:
                if locker.poll() is None:
                    locker.kill()
                    locker.wait(timeout=5)
        require(scan() == ["lock-scan|ci-grade-lock-1|1|ci-grade-renewed",
                           "lock-scan|ci-grade-lock-2|1|ci-grade-renewed"],
                "the next claim must recover the previously locked teaching delivery")
    finally:
        sql("DELETE FROM teaching_grade_event_outbox WHERE trace_id LIKE 'ci-grade-lock-%'")
    print(f"{mode}: teaching grade bounded reclaim, stale-owner rejection, backoff and SKIP LOCKED passed", flush=True)



def verify_sim_review_lifecycle(sql, mode, connection):
    base = 980000000000078000
    failed = json.dumps({"determinism_check": {"status": "failed", "message": "retry exhausted"},
                         "worker_preview": {"status": "failed", "message": "retry exhausted"}})
    passed = json.dumps({"determinism_check": {"status": "passed"}, "worker_preview": {"status": "passed"}})
    def query(name, **parameters):
        source = sqlc_query("sim", name).removesuffix(";")
        for parameter, value in parameters.items():
            source = source.replace(f"sqlc.arg({parameter})", str(value))
        return source
    def exhaust(limit):
        return query("ExhaustSimPreviewAttempts", max_attempts=2, page_limit=limit,
                     stale_before="clock_timestamp()", preview_report=f"'{failed}'::jsonb")
    def claim():
        return query("ClaimSimPackagesForPreview", max_attempts=2, page_limit=1, stale_before="clock_timestamp()",
                     lease_token="'ci-review-owner'", lease_until="(clock_timestamp() + interval '1 minute')")
    owned = {"review_id": base+1003, "package_id": base, "lease_token": "'ci-review-owner'"}
    renew = query("RenewSimPreviewLease", **owned, lease_until="(clock_timestamp() + interval '2 minutes')")
    release = query("ReleaseSimPreviewLease", **owned)
    merge = query("MergeSimValidationReport", **owned, preview_report=f"'{passed}'::jsonb")
    def complete(review_id):
        source = sqlc_query("sim", "CompleteSimReview").removesuffix(";")
        for i, value in enumerate((review_id,2,1,"'ci decision'"),1):
            source = source.replace(chr(36)+str(i), str(value))
        return source
    package = f"""
INSERT INTO sim_package (id,code,version,name,category,max_nodes,max_tick,max_events,bundle_key,bundle_hash,entry,backend_adapter,author_type,author_id,status)
VALUES ({base},'teacher_1__ci_review_time','1.0.0','CI review lifecycle','other',1,100,100,'fixture',
        decode(repeat('ab',32),'hex'),'index.js','fixture',2,1,2);
"""
    result = sql(f"""
BEGIN;
{package}
INSERT INTO sim_package_review (id,package_id,submitter_id,result,submitted_at,preview_attempt_count,
                                preview_report,preview_lease_token,preview_lease_until)
SELECT {base}+n,{base},1,1,'2001-01-01T00:00:00Z',CASE WHEN n=1003 THEN 0 ELSE 2 END,
       CASE WHEN n=1002 THEN '{passed}'::jsonb ELSE '{{}}'::jsonb END,
       CASE WHEN n<=1001 THEN 'ci-expired-preview' ELSE '' END,
       CASE WHEN n=1001 THEN now()+interval '1 day' WHEN n<=1000 THEN now()-interval '1 day' ELSE NULL END
FROM generate_series(1,1003) n;
CREATE TEMP TABLE ci_review_before AS SELECT id,to_jsonb(r) state FROM sim_package_review r WHERE package_id={base};
GRANT SELECT ON ci_review_before TO chaimir_maintenance_sim;
SET LOCAL ROLE chaimir_maintenance_sim;
{exhaust(1)};
DO $$ BEGIN
    IF (SELECT count(*) FROM sim_package_review r JOIN ci_review_before b USING(id)
        WHERE to_jsonb(r) IS DISTINCT FROM b.state) <> 1
       OR NOT EXISTS (SELECT FROM sim_package_review WHERE id={base+1} AND package_id={base}
                       AND preview_report #>> '{{worker_preview,status}}'='failed'
                       AND preview_lease_token='' AND preview_lease_until IS NULL) THEN
        RAISE EXCEPTION 'preview exhaustion changed rows outside its bounded candidate';
    END IF;
END $$;
{claim()};
{renew};
{release};
{claim()};
{merge};
DO $$ BEGIN
    IF EXISTS (SELECT FROM sim_package_review WHERE package_id={base}
               AND (submitted_at <> '2001-01-01T00:00:00Z' OR reviewed_at IS NOT NULL OR reviewer_id IS NOT NULL))
       OR NOT EXISTS (SELECT FROM sim_package_review WHERE id={base+1003} AND preview_attempt_count=2
                       AND preview_report #>> '{{worker_preview,status}}'='passed'
                       AND preview_lease_token='' AND preview_lease_until IS NULL) THEN
        RAISE EXCEPTION 'preview work changed submission or review facts';
    END IF;
END $$;
{complete(base+1003)};
{complete(base+1001)};
{renew};
{release};
{merge};
DO $$ BEGIN
    IF (SELECT count(*) FROM sim_package_review WHERE id IN ({base+1001},{base+1003})
         AND result=2 AND reviewed_at>=submitted_at AND reviewer_id=1
         AND preview_lease_token='' AND preview_lease_until IS NULL) <> 2 THEN
        RAISE EXCEPTION 'review decision did not set its own time or invalidate preview owners';
    END IF;
    IF EXISTS (SELECT FROM sim_package_review r JOIN ci_review_before b USING(id)
                WHERE r.id NOT IN ({base+1},{base+1001},{base+1003}) AND to_jsonb(r) IS DISTINCT FROM b.state) THEN
        RAISE EXCEPTION 'unclaimed or finished-preview records changed';
    END IF;
    BEGIN
        UPDATE sim_package_review SET reviewer_id=1 WHERE id={base+1002};
        RAISE EXCEPTION 'pending review accepted a decision maker';
    EXCEPTION WHEN check_violation THEN NULL; END;
    BEGIN
        UPDATE sim_package_review SET result=2 WHERE id={base+1002};
        RAISE EXCEPTION 'review accepted missing decision facts';
    EXCEPTION WHEN check_violation THEN NULL; END;
    BEGIN
        UPDATE sim_package_review SET result=2,reviewer_id=1,reviewed_at='2000-01-01' WHERE id={base+1002};
        RAISE EXCEPTION 'review decision predates submission';
    EXCEPTION WHEN check_violation THEN NULL; END;
    BEGIN
        UPDATE sim_package_review SET preview_lease_token='partial' WHERE id={base+1002};
        RAISE EXCEPTION 'preview accepted a partial lease';
    EXCEPTION WHEN check_violation THEN NULL; END;
    BEGIN
        UPDATE sim_package_review SET preview_lease_token='terminal',preview_lease_until=now()+interval '1 day'
        WHERE id={base+1003};
        RAISE EXCEPTION 'completed review retained an executable preview lease';
    EXCEPTION WHEN check_violation THEN NULL; END;
END $$;
SELECT 'review-lifecycle|ok';
ROLLBACK;
""")
    require("review-lifecycle|ok" in result.splitlines(), f"{mode}: preview/review temporal invariant failed")
    sql(package+f"""
INSERT INTO sim_package_review (id,package_id,submitter_id,result,submitted_at,preview_attempt_count)
SELECT {base}+2000+n,{base},1,1,'2001-01-01T00:00:00Z',2 FROM generate_series(1,2) n;
""")
    command,env=connection
    def scan():
        rows=sql(f"""
BEGIN;
SET LOCAL lock_timeout='2s';
SET LOCAL ROLE chaimir_maintenance_sim;
{exhaust(1)};
SELECT 'preview-lock|' || id || '|' || COALESCE(preview_report #>> '{{worker_preview,status}}','pending')
FROM sim_package_review WHERE package_id={base} ORDER BY id;
ROLLBACK;
""").splitlines()
        return [row for row in rows if row.startswith("preview-lock|")]
    try:
        with ThreadPoolExecutor(max_workers=1) as executor,subprocess.Popen(
            [*command,"-q"],env=env,text=True,encoding="utf-8",stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,stderr=subprocess.STDOUT,
        ) as locker:
            try:
                locker.stdin.write("BEGIN; SET LOCAL statement_timeout='5s';"+chr(10)+
                                   f"SELECT id FROM sim_package_review WHERE id={base+2001} FOR UPDATE;"+chr(10))
                locker.stdin.flush()
                locked=executor.submit(locker.stdout.readline).result(timeout=10).strip()
                require(locked==str(base+2001),f"preview lock missing: {locked!r}")
                require(scan()==[f"preview-lock|{base+2001}|pending",f"preview-lock|{base+2002}|failed"],
                        "preview exhaustion must skip a concurrently locked record")
                locker.stdin.write("ROLLBACK;"+chr(10));locker.stdin.close()
                require(locker.wait(timeout=5)==0,"preview lock session did not exit")
            finally:
                if locker.poll() is None:
                    locker.kill();locker.wait(timeout=5)
        require(scan()==[f"preview-lock|{base+2001}|failed",f"preview-lock|{base+2002}|pending"],
                "the next exhaustion must recover the formerly locked record within its limit")
    finally:
        sql(f"DELETE FROM sim_package WHERE id={base}")
    print(f"{mode}: bounded preview exhaustion, SKIP LOCKED, review facts, lease invalidation and temporal constraints passed",flush=True)


def verify_transaction_outbox_storage(sql, mode):
    retired = "('tenant_provision_outbox','updated_at'),('judge_event_outbox','created_at'),('judge_event_outbox','updated_at'),('teaching_grade_event_outbox','created_at'),('teaching_grade_event_outbox','updated_at'),('experiment_event_outbox','created_at'),('experiment_event_outbox','updated_at'),('experiment_event_outbox','occurred_at'),('experiment_event_outbox','trace_id'),('grade_lock_outbox','updated_at')"
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                f"AND (table_name,column_name) IN ({retired})") == "0",
            "outboxes must not retain duplicate payload facts or unused timestamps")
    require(sql("SELECT udt_name FROM information_schema.columns WHERE table_schema='public' "
                "AND table_name='judge_event_outbox' AND column_name='subject'") == "int2",
            "judge terminal event subject must use constrained SMALLINT")
    revision = sql(f"SELECT revision FROM grade_lock_outbox WHERE tenant_id={SCHOOL_ID} ORDER BY revision LIMIT 1")
    require(revision.isdigit(), "grade outbox acceptance fixture missing")

    def query(name, **parameters):
        source = sqlc_query("grade", name)
        for name, value in parameters.items():
            source = source.replace(f"sqlc.arg({name})", str(value))
            source = re.sub(r"@" + re.escape(name) + r"\b", str(value), source)
        return source

    claim = query("ClaimPendingGradeLockOutbox", lease_token="'ci-lock-facts'", lease_until="(now() + interval '1 minute')",
                  stale_before="now()", max_attempts=2, page_limit=1)
    failed = query("MarkGradeLockOutboxFailed", tenant_id=SCHOOL_ID, revision=revision,
                   last_error="'ci publication failed'", lease_token="'ci-lock-facts'")
    published = query("MarkGradeLockOutboxPublished", tenant_id=SCHOOL_ID, revision=revision, lease_token="'ci-lock-facts'")
    stale_ack = query("MarkGradeLockOutboxPublished", tenant_id=SCHOOL_ID, revision=revision, lease_token="'stale-token'")
    requeue = query("RequeueExhaustedGradeLockOutbox").replace("$1", "60")

    def state(label):
        return (f"SELECT '{label}|' || status || '|' || retry_count || '|' || (failed_at IS NOT NULL)::text "
                f"|| '|' || (created_at = '2000-01-01T00:00:00Z'::timestamptz)::text "
                f"FROM grade_lock_outbox WHERE revision={revision};")

    rows = sql(f"""
BEGIN;
SET LOCAL app.tenant_id='{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
UPDATE grade_lock_outbox SET status=3, failed_at=NULL, lease_token='', lease_until=NULL WHERE tenant_id={SCHOOL_ID};
UPDATE grade_lock_outbox SET status=1, retry_count=0, last_error=NULL, created_at='2000-01-01T00:00:00Z' WHERE revision={revision};
{claim}
{stale_ack}
{state('lock:claimed')}
{failed}
{state('lock:failed')}
{claim}
{state('lock:retry')}
UPDATE grade_lock_outbox SET lease_until=now() - interval '1 second' WHERE revision={revision};
{claim}
{state('lock:exhausted')}
{requeue}
{state('lock:waiting')}
UPDATE grade_lock_outbox SET failed_at=now() - interval '61 seconds' WHERE revision={revision};
{requeue}
{state('lock:requeued')}
{claim}
{published}
{state('lock:published')}
DO $$ BEGIN
    BEGIN
        UPDATE grade_lock_outbox SET status=4, failed_at=NULL WHERE revision={revision};
        RAISE EXCEPTION 'missing failure time accepted';
    EXCEPTION WHEN check_violation THEN NULL; END;
    BEGIN
        UPDATE grade_lock_outbox SET status=3, failed_at=now() WHERE revision={revision};
        RAISE EXCEPTION 'failure time retained after completion';
    EXCEPTION WHEN check_violation THEN NULL; END;
END $$;
INSERT INTO judge_event_outbox (id, tenant_id, task_id, subject, payload, status)
SELECT 9223000000000038001, tenant_id, id, 1, '{{"trace_id":"ci-judge-facts"}}', 1 FROM judge_task
WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1;
UPDATE judge_event_outbox SET subject=2 WHERE id=9223000000000038001;
DO $$ BEGIN
    BEGIN
        UPDATE judge_event_outbox SET subject=3 WHERE id=9223000000000038001;
        RAISE EXCEPTION 'unsupported terminal subject accepted';
    EXCEPTION WHEN check_violation THEN NULL; END;
    BEGIN
        UPDATE experiment_event_outbox SET payload=payload - 'trace_id' WHERE tenant_id={SCHOOL_ID};
        RAISE EXCEPTION 'missing event trace accepted';
    EXCEPTION WHEN check_violation THEN NULL; END;
    BEGIN
        UPDATE experiment_event_outbox SET payload=jsonb_set(payload,'{{trace_id}}','"   "'::jsonb) WHERE tenant_id={SCHOOL_ID};
        RAISE EXCEPTION 'blank event trace accepted';
    EXCEPTION WHEN check_violation THEN NULL; END;
    BEGIN
        UPDATE experiment_event_outbox SET payload=jsonb_set(payload,'{{trace_id}}','1'::jsonb) WHERE tenant_id={SCHOOL_ID};
        RAISE EXCEPTION 'non-string event trace accepted';
    EXCEPTION WHEN check_violation THEN NULL; END;
END $$;
SELECT 'facts:constraints|ok';
ROLLBACK;
""").splitlines()
    expected = {"lock:claimed|2|1|false|true", "lock:failed|4|1|true|true", "lock:retry|2|2|false|true",
                "lock:exhausted|4|2|true|true", "lock:waiting|4|2|true|true", "lock:requeued|1|0|false|true",
                "lock:published|3|1|false|true", "facts:constraints|ok"}
    require(expected <= set(rows), f"{mode}: frozen lock time, failure cooldown, budget reset, stale ACK and payload constraints: {rows}")
    print(f"{mode}: minimal outbox facts, typed subjects, frozen lock time, failed-at cooldown, lease exhaustion and replay passed", flush=True)


def verify_contest_fact_storage(sql, mode):
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND table_name='contest_problem' AND column_name='id'") == '0',
            'contest_problem must use the contest-scoped sequence as its identity')
    require(sql("SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid='contest_problem'::regclass AND contype='p'") ==
            'PRIMARY KEY (tenant_id, contest_id, seq)',
            'contest problem identity must be the tenant-scoped contest sequence')
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND column_name='problem_seq' AND table_name IN ('solve_submission','battle_entry','battle_match') AND data_type='integer'") == '3',
            'all contest problem references must use the bounded integer sequence type')
    expected = (
        ('assignment', ('tenant_id','course_id','chapter_id'), 'chapter', ('tenant_id','course_id','id')),
        ('discussion_post', ('tenant_id','course_id','parent_id'), 'discussion_post', ('tenant_id','course_id','id')),
        ('experiment_instance', ('tenant_id','experiment_id','group_id'), 'experiment_group', ('tenant_id','experiment_id','id')),
        ('solve_submission', ('tenant_id','contest_id','problem_seq'), 'contest_problem', ('tenant_id','contest_id','seq')),
        ('solve_submission', ('tenant_id','contest_id','team_id'), 'team', ('tenant_id','contest_id','id')),
        ('battle_entry', ('tenant_id','contest_id','problem_seq'), 'contest_problem', ('tenant_id','contest_id','seq')),
        ('battle_entry', ('tenant_id','contest_id','team_id'), 'team', ('tenant_id','contest_id','id')),
        ('battle_match', ('tenant_id','contest_id','problem_seq'), 'contest_problem', ('tenant_id','contest_id','seq')),
        ('battle_match', ('tenant_id','contest_id','problem_seq','entry_a_id'), 'battle_entry', ('tenant_id','contest_id','problem_seq','id')),
        ('battle_match', ('tenant_id','contest_id','problem_seq','entry_b_id'), 'battle_entry', ('tenant_id','contest_id','problem_seq','id')),
        ('contest_access_grant', ('tenant_id','contest_id','team_id'), 'team', ('tenant_id','contest_id','id')),
        ('contest_access_grant', ('tenant_id','sandbox_id'), 'sandbox', ('tenant_id','id')),
        ('cheat_record', ('tenant_id','contest_id','team_id'), 'team', ('tenant_id','contest_id','id')),
        ('contest_safety_notification', ('tenant_id','contest_id','event_id'), 'contest_safety_incident', ('tenant_id','contest_id','event_id')),
        ('grade_lock_outbox', ('tenant_id','course_id','review_id'), 'grade_review', ('tenant_id','course_id','id')),
        ('grade_appeal', ('tenant_id','course_id','unlock_revision'), 'grade_lock_outbox', ('tenant_id','course_id','revision')),
    )
    for child, cols, parent, refs in expected:
        definition = f"FOREIGN KEY ({', '.join(cols)}) REFERENCES {parent}({', '.join(refs)})"
        require(sql(f"SELECT count(*) FROM pg_constraint WHERE conrelid='{child}'::regclass "
                    f"AND contype='f' AND pg_get_constraintdef(oid) LIKE '{definition}%'") == '1',
                f'common parent relationship missing: {child} -> {parent}')
    source = sql(f"SELECT id,contest_id,problem_seq,team_id,submitter_id FROM solve_submission WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1").split('|')
    submission, solve_contest, solve_problem, solve_team, student = source
    match, battle_contest, battle_problem, entry_a, entry_b, judge = sql(
        f"SELECT id,contest_id,problem_seq,entry_a_id,entry_b_id,judge_task_id FROM battle_match WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1").split('|')
    assignment, course, teacher, semester = sql(
        f"SELECT a.id,a.course_id,c.teacher_id,c.semester_id FROM assignment a JOIN course c ON c.tenant_id=a.tenant_id AND c.id=a.course_id "
        f"WHERE a.tenant_id={SCHOOL_ID} ORDER BY a.id LIMIT 1").split('|')
    instance = sql(f"SELECT id FROM experiment_instance WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    base = 980000000000149000
    other_battle_problem = int(sql(f"SELECT COALESCE(MAX(seq),0)+1 FROM contest_problem WHERE tenant_id={SCHOOL_ID} AND contest_id={battle_contest}"))

    def bind(name, positional=(), **named):
        statement = sqlc_query('contest', name).removesuffix(';')
        for n, value in reversed(list(enumerate(positional, 1))):
            statement = statement.replace('$'+str(n), str(value))
        for key, value in named.items():
            statement = statement.replace(f'sqlc.arg({key})', str(value))
        require('$' not in statement and 'sqlc.arg(' not in statement, f'unbound native contest probe: {name}')
        return statement

    created = bind('CreateBattleMatch', (base+20,SCHOOL_ID,battle_contest,battle_problem,entry_a,entry_b,"'2026-01-01T00:30:00+01'"))
    finished = bind('FinishBattleMatch', (SCHOOL_ID,base+20,'NULL',judge,1),
                    rating_a_before='1000.123456789012', rating_b_before='1200.5', rating_delta='13.123456789012',
                    k_factor=32, replay_ref="'s3://ci/native-replay'")
    read = bind('GetBattleMatch', (SCHOOL_ID,base+20))
    source_ref = f"'contest:2025:battle:{base+20}'"
    find = bind('FindContestForSandboxSecurityRevoke', tenant_id=SCHOOL_ID, source_ref=source_ref, scope_ref=source_ref,
                submission_ids='ARRAY[]::bigint[]', battle_ids=f'ARRAY[{base+20}]::bigint[]')
    statements = [
        (f'UPDATE assignment SET chapter_id={base+2} WHERE id={assignment}', 'foreign_key_violation'),
        (f'UPDATE discussion_post SET parent_id={base+4} WHERE tenant_id={SCHOOL_ID} AND course_id={course} AND id={base+3}', 'foreign_key_violation'),
        (f'UPDATE experiment_instance SET group_id={base+6} WHERE id={instance}', 'foreign_key_violation'),
        (f'UPDATE solve_submission SET problem_seq=2147483647 WHERE id={submission}', 'foreign_key_violation'),
        (f'UPDATE contest_problem SET seq=seq+10000 WHERE tenant_id={SCHOOL_ID} AND contest_id={solve_contest} AND seq={solve_problem}', 'foreign_key_violation'),
        (f'UPDATE solve_submission SET team_id=(SELECT team_id FROM battle_entry WHERE id={entry_a}) WHERE id={submission}', 'foreign_key_violation'),
        (f'UPDATE battle_entry SET problem_seq=2147483647 WHERE id={entry_a}', 'foreign_key_violation'),
        (f'UPDATE battle_match SET entry_a_id={base+8} WHERE id={match}', 'foreign_key_violation'),
        (f'UPDATE grade_lock_outbox SET course_id={base+1} WHERE review_id={base+10}', 'foreign_key_violation'),
        (f'UPDATE grade_appeal SET course_id={base+1} WHERE id={base+11}', 'foreign_key_violation'),
        (f"UPDATE battle_match SET rating_a_before='NaN'::float8 WHERE id={match}", 'check_violation'),
        (f"UPDATE battle_match SET rating_delta='Infinity'::float8 WHERE id={match}", 'check_violation'),
        (f'UPDATE battle_match SET k_factor=NULL WHERE id={match}', 'check_violation'),
        (f'UPDATE battle_match SET k_factor=-1 WHERE id={match}', 'check_violation'),
        (f'UPDATE battle_match SET finished_at=NULL WHERE id={match}', 'check_violation'),
        (f"UPDATE battle_match SET finished_at=matched_at-interval '1 second' WHERE id={match}", 'check_violation'),
        (f'UPDATE contest_problem SET min_score=1,decay_per_solve=NULL WHERE tenant_id={SCHOOL_ID} AND contest_id={solve_contest} AND seq={solve_problem}', 'check_violation'),
        (f'UPDATE contest_problem SET min_score=score+1,decay_per_solve=1 WHERE tenant_id={SCHOOL_ID} AND contest_id={solve_contest} AND seq={solve_problem}', 'check_violation'),
        (f'UPDATE contest_problem SET min_score=1,decay_per_solve=0 WHERE tenant_id={SCHOOL_ID} AND contest_id={solve_contest} AND seq={solve_problem}', 'check_violation'),
        (f"INSERT INTO contest_problem(tenant_id,contest_id,item_id,score,seq) SELECT {SCHOOL_ID},{solve_contest},id,100,{solve_problem} FROM content_item WHERE tenant_id={SCHOOL_ID} AND id NOT IN (SELECT item_id FROM contest_problem WHERE tenant_id={SCHOOL_ID} AND contest_id={solve_contest}) ORDER BY id LIMIT 1", 'unique_violation'),
    ]
    rejected = '\n'.join(f"BEGIN {statement}; RAISE EXCEPTION 'invalid fact accepted {i}'; EXCEPTION WHEN {error} THEN NULL; END;"
                         for i,(statement,error) in enumerate(statements))
    output = sql(f"""BEGIN;
SET LOCAL app.tenant_id='{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
UPDATE contest SET status=1 WHERE tenant_id={SCHOOL_ID} AND id IN ({solve_contest},{battle_contest});
INSERT INTO course(id,tenant_id,teacher_id,name,type,difficulty,semester_id,credits,start_at,end_at,invite_code,status,visibility)
VALUES ({base+1},{SCHOOL_ID},{teacher},'CI other course',1,1,{semester},0,now(),now()+interval '1 day','ci-rel-149',1,1);
INSERT INTO chapter(id,tenant_id,course_id,title) VALUES ({base+2},{SCHOOL_ID},{base+1},'Other course chapter');
INSERT INTO discussion_post(id,tenant_id,course_id,author_id,content)
VALUES ({base+3},{SCHOOL_ID},{course},{teacher},'Current course'),({base+4},{SCHOOL_ID},{base+1},{teacher},'Other course');
INSERT INTO experiment(id,tenant_id,author_id,name,collab_mode,status)
VALUES ({base+5},{SCHOOL_ID},{teacher},'Other experiment',1,1);
INSERT INTO experiment_group(id,tenant_id,experiment_id,name) VALUES ({base+6},{SCHOOL_ID},{base+5},'Other group');
INSERT INTO contest_problem(tenant_id,contest_id,item_id,score,seq)
SELECT {SCHOOL_ID},{battle_contest},id,100,{other_battle_problem} FROM content_item
WHERE tenant_id={SCHOOL_ID} AND id NOT IN (SELECT item_id FROM contest_problem WHERE tenant_id={SCHOOL_ID} AND contest_id={battle_contest}) ORDER BY id LIMIT 1;
INSERT INTO battle_entry(id,tenant_id,contest_id,problem_seq,team_id,role,artifact_ref,artifact_hash,version_no)
SELECT {base+8},{SCHOOL_ID},{battle_contest},{other_battle_problem},team_id,0,'s3://ci/other-entry',decode(repeat('49',32),'hex'),1 FROM battle_entry WHERE id={entry_a};
INSERT INTO grade_review(id,tenant_id,course_id,semester_id,submitter_id,status)
VALUES ({base+10},{SCHOOL_ID},{course},{semester},{teacher},1);
INSERT INTO grade_lock_outbox(tenant_id,review_id,course_id,locked,reason,trace_id)
VALUES ({SCHOOL_ID},{base+10},{course},true,'ci','ci-native-parent');
INSERT INTO grade_appeal(id,tenant_id,student_id,course_id,reason,status,handler_id,handled_at,unlock_revision)
SELECT {base+11},{SCHOOL_ID},{student},{course},'CI appeal',3,{teacher},now(),revision FROM grade_lock_outbox WHERE review_id={base+10};
DO $$ BEGIN {rejected} END $$;
UPDATE contest_problem SET min_score=1,decay_per_solve=2 WHERE tenant_id={SCHOOL_ID} AND contest_id={solve_contest} AND seq={solve_problem};
SELECT 'dynamic|' || (min_score=1 AND decay_per_solve=2) FROM contest_problem WHERE tenant_id={SCHOOL_ID} AND contest_id={solve_contest} AND seq={solve_problem};
UPDATE contest SET status=3,end_at=greatest(end_at,now()+interval '1 hour') WHERE id={battle_contest};
WITH created AS ({created}) SELECT 'created|' || (extract(year FROM matched_at AT TIME ZONE 'UTC')=2025) || '|' || (rating_a_before IS NULL) FROM created;
UPDATE battle_match SET status=2,judge_task_id={judge} WHERE id={base+20};
WITH changed AS ({finished}) SELECT 'finished|' || (rating_a_before=1000.123456789012::float8 AND rating_delta=13.123456789012::float8 AND k_factor=32) || '|' || (team_a_id>0 AND team_b_id>0) FROM changed;
WITH found AS ({find}) SELECT 'source|' || count(*) FROM found;
WITH found AS ({find.replace('contest:2025:battle:', 'contest:2026:battle:')}) SELECT 'forged|' || count(*) FROM found;
SET LOCAL ROLE chaimir_maintenance_contest;
WITH found AS ({read}) SELECT 'maintenance|' || count(*) || '|' || bool_and(team_a_id>0 AND team_b_id>0) FROM found;
ROLLBACK;""").splitlines()
    require({'dynamic|true','created|true|true','finished|true|true','source|1','forged|0','maintenance|1|true'} <= set(output),
            f'native contest identity, settlement or narrow maintenance projection disagree: {output}')
    print(f'{mode}: common course/experiment/contest parents, typed dynamic scoring, finite ELO, UTC identity, forged year rejection and narrow entry reads passed', flush=True)


def verify_content_identity_storage(sql, mode):
    retired = "('assignment_item','item_code'),('assignment_item','item_version')," \
              "('contest_problem','item_code'),('contest_problem','item_version')," \
              "('vuln_problem','content_item_code'),('vuln_problem','content_item_version'),('vuln_problem','status')"
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                f"AND (table_name,column_name) IN ({retired})") == '0',
            'business content references must store one exact content identity')
    for table, column in (('assignment_item', 'item_id'), ('experiment', 'template_item_id'), ('contest_problem', 'item_id'),
                          ('vuln_problem', 'content_item_id')):
        require(sql("SELECT count(*) FROM pg_constraint WHERE contype='f' "
                    f"AND conrelid='{table}'::regclass AND confrelid='content_item'::regclass "
                    f"AND pg_get_constraintdef(oid) LIKE 'FOREIGN KEY (tenant_id, {column}) REFERENCES content_item(tenant_id, id)%'") == '1',
                f'{table}: exact version references require a native tenant-scoped content FK')
    item, code, version = sql(f"SELECT id,code,version FROM content_item WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1").split('|')
    resolve = (sqlc_query('content', 'ResolveContentReferenceIDs').removesuffix(';')
               .replace('sqlc.arg(tenant_id)', SCHOOL_ID)
               .replace('sqlc.arg(codes)', f"ARRAY['{code}','ci:missing:identity']")
               .replace('sqlc.arg(versions)', f"ARRAY['{version}','1']"))
    names = (sqlc_query('content', 'ReadContentReferenceNames').removesuffix(';')
             .replace('sqlc.arg(tenant_id)', SCHOOL_ID)
             .replace('sqlc.arg(item_ids)', f'ARRAY[{item},980000000000146099]'))
    problem = 980000000000146001
    draft = (sqlc_query('contest', 'CreateVulnProblem').removesuffix(';'))
    for index, value in reversed(list(enumerate((str(problem), SCHOOL_ID, 'NULL', "'ci-identity-workshop'",
                                                "'Identity workshop'", '1', '1', "'{}'::jsonb"), 1))):
        draft = draft.replace('$' + str(index), value)
    finalize = (sqlc_query('contest', 'FinalizeVulnProblem').removesuffix(';')
                .replace('$1', SCHOOL_ID).replace('$2', str(problem)).replace('$3', item)
                .replace('sqlc.arg(expected_updated_at)', "'2030-01-01'"))
    listing = (sqlc_query('contest', 'ListVulnProblems').removesuffix(';')
               .replace('sqlc.arg(tenant_id)', SCHOOL_ID).replace('sqlc.arg(source_id)', '0')
               .replace('sqlc.arg(status)', '2').replace('sqlc.arg(prevalidate_status)', '0')
               .replace('sqlc.arg(page_limit)', '200').replace('sqlc.arg(page_offset)', '0'))
    facets = (sqlc_query('contest', 'CountVulnProblemsByStatus').removesuffix(';')
              .replace('sqlc.arg(tenant_id)', SCHOOL_ID).replace('sqlc.arg(source_id)', '0'))
    output = sql(f"""
BEGIN;
SET LOCAL app.tenant_id='{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
SELECT 'resolve|' || count(*) || '|' || min(id) FROM ({resolve}) found;
SELECT 'projection|' || count(*) || '|' || bool_and(NOT (to_jsonb(found) ?| ARRAY['body','sensitive_fields'])) FROM ({names}) found;
WITH created AS ({draft}) SELECT 'workshop:draft|' || (content_item_id IS NULL) FROM created;
DO $$ BEGIN
    BEGIN
        UPDATE vuln_problem SET content_item_id={item} WHERE id={problem};
        RAISE EXCEPTION 'unvalidated vulnerability finalized';
    EXCEPTION WHEN check_violation THEN NULL; END;
END $$;
UPDATE vuln_problem SET prevalidate_status=2,updated_at='2030-01-01' WHERE id={problem};
WITH changed AS ({finalize.replace("'2030-01-01'", "'2000-01-01'")}) SELECT 'workshop:stale|' || count(*) FROM changed;
WITH changed AS ({finalize}) SELECT 'workshop:finalized|' || (content_item_id={item}) FROM changed;
WITH changed AS ({finalize}) SELECT 'workshop:repeat|' || count(*) FROM changed;
SELECT 'workshop:filter|' || count(*) FROM ({listing}) listed WHERE id={problem};
SELECT 'workshop:facets|' || bool_and(status IN (1,2)) FROM ({facets}) counted;
UPDATE contest SET status=1 WHERE tenant_id={SCHOOL_ID} AND id=(SELECT contest_id FROM contest_problem WHERE tenant_id={SCHOOL_ID} ORDER BY contest_id,seq LIMIT 1);
DO $$ BEGIN
    BEGIN
        UPDATE assignment_item SET item_id=980000000000146099
        WHERE (tenant_id,assignment_id,seq)=(SELECT tenant_id,assignment_id,seq FROM assignment_item WHERE tenant_id={SCHOOL_ID} ORDER BY assignment_id,seq LIMIT 1);
        RAISE EXCEPTION 'assignment accepted dangling content';
    EXCEPTION WHEN foreign_key_violation THEN NULL; END;
    BEGIN
        UPDATE experiment SET template_item_id=980000000000146099 WHERE id=(SELECT id FROM experiment WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1);
        RAISE EXCEPTION 'experiment accepted dangling template';
    EXCEPTION WHEN foreign_key_violation THEN NULL; END;
    BEGIN
        UPDATE experiment SET course_id=980000000000146099 WHERE id=(SELECT id FROM experiment WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1);
        RAISE EXCEPTION 'experiment accepted dangling course';
    EXCEPTION WHEN foreign_key_violation THEN NULL; END;
    BEGIN
        UPDATE contest_problem SET item_id=980000000000146099 WHERE (tenant_id,contest_id,seq)=(SELECT tenant_id,contest_id,seq FROM contest_problem WHERE tenant_id={SCHOOL_ID} ORDER BY contest_id,seq LIMIT 1);
        RAISE EXCEPTION 'contest accepted dangling content';
    EXCEPTION WHEN foreign_key_violation THEN NULL; END;
    BEGIN
        UPDATE vuln_problem SET content_item_id=980000000000146099 WHERE id=(SELECT id FROM vuln_problem WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1);
        RAISE EXCEPTION 'vulnerability accepted dangling content';
    EXCEPTION WHEN foreign_key_violation THEN NULL; END;
END $$;
SET LOCAL app.tenant_id='77';
SELECT 'isolation|' || count(*) FROM ({names}) found;
ROLLBACK;
""").splitlines()
    require({f'resolve|1|{item}', 'projection|1|true', 'isolation|0', 'workshop:draft|true',
             'workshop:stale|0', 'workshop:finalized|true', 'workshop:repeat|0',
             'workshop:filter|1', 'workshop:facets|true'} <= set(output),
            f'batched content identity resolution, projection and RLS disagree: {output}')
    if mode == 'saas':
        other = '980000000000146002'
        sql(f"""BEGIN;
INSERT INTO content_item(id,tenant_id,code,version,type,title,difficulty,author_id,author_type,visibility,status,version_hash)
SELECT {other},tenant_id,'ci-other-content-identity','1',3,'Other school identity',2,id,1,1,2,decode(repeat('46',32),'hex')
FROM account WHERE tenant_id<>{SCHOOL_ID} AND tenant_id>0 ORDER BY id LIMIT 1;
UPDATE contest SET status=1 WHERE tenant_id={SCHOOL_ID} AND id=(SELECT contest_id FROM contest_problem WHERE tenant_id={SCHOOL_ID} ORDER BY contest_id,seq LIMIT 1);
DO $$ BEGIN
    BEGIN
        UPDATE assignment_item SET item_id={other}
        WHERE (tenant_id,assignment_id,seq)=(SELECT tenant_id,assignment_id,seq FROM assignment_item WHERE tenant_id={SCHOOL_ID} ORDER BY assignment_id,seq LIMIT 1);
        RAISE EXCEPTION 'assignment accepted another school content';
    EXCEPTION WHEN foreign_key_violation THEN NULL; END;
    BEGIN
        UPDATE experiment SET template_item_id={other} WHERE id=(SELECT id FROM experiment WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1);
        RAISE EXCEPTION 'experiment accepted another school template';
    EXCEPTION WHEN foreign_key_violation THEN NULL; END;
    BEGIN
        UPDATE contest_problem SET item_id={other} WHERE (tenant_id,contest_id,seq)=(SELECT tenant_id,contest_id,seq FROM contest_problem WHERE tenant_id={SCHOOL_ID} ORDER BY contest_id,seq LIMIT 1);
        RAISE EXCEPTION 'contest accepted another school content';
    EXCEPTION WHEN foreign_key_violation THEN NULL; END;
    BEGIN
        UPDATE vuln_problem SET content_item_id={other} WHERE id=(SELECT id FROM vuln_problem WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1);
        RAISE EXCEPTION 'vulnerability accepted another school content';
    EXCEPTION WHEN foreign_key_violation THEN NULL; END;
END $$;
ROLLBACK;""")
    for role in ('chaimir_maintenance_teaching', 'chaimir_maintenance_experiment', 'chaimir_maintenance_contest'):
        require(sql(f"SELECT has_table_privilege('{role}','content_item','SELECT')") == 'f',
                'business maintenance must not gain direct content access')
    print(f'{mode}: batched content identity projections, tenant FKs, missing identity rejection and unchanged maintenance grants passed', flush=True)


def verify_retirement_storage(sql, mode):
    retired = ('account', 'paper', 'course', 'assignment', 'announcement', 'experiment', 'contest',
               'content_item', 'content_category', 'organization_unit', 'chapter', 'lesson',
               'discussion_post', 'notification')
    tables = ','.join("'" + name + "'" for name in retired)
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                f"AND table_name IN ({tables}) AND column_name='deleted_at'") == '0',
            'deletion must follow business state rather than generic timestamps')
    flags = sql("SELECT table_name,data_type,is_nullable,column_default FROM information_schema.columns "
                "WHERE table_schema='public' AND column_name='is_deleted' ORDER BY table_name").splitlines()
    require(flags == [name + '|boolean|NO|false' for name in
                      ('chapter', 'discussion_post', 'lesson', 'notification', 'organization_unit')],
            f'deletion flags must be native non-null booleans with false defaults: {flags}')
    first = 980000000000145000

    def remove_item(number):
        query = sqlc_query('content', 'DeleteDraftContentItem').removesuffix(';')
        query = query.replace('$1', SCHOOL_ID).replace('$2', str(first + number))
        return f"WITH removed AS ({query}) SELECT 'item:{number}|' || count(*) FROM removed;"

    def remove_category(number):
        query = sqlc_query('content', 'DeleteContentCategory').removesuffix(';')
        query = query.replace('$1', SCHOOL_ID).replace('$2', str(first + number))
        return f"WITH removed AS ({query}) SELECT 'category:{number}|' || count(*) FROM removed;"

    def change_status(previous, following):
        return (sqlc_query('identity', 'UpdateAccountStatus')
                .replace('sqlc.arg(tenant_id)', SCHOOL_ID).replace('sqlc.arg(id)', str(first + 20))
                .replace('sqlc.arg(expected_status)', str(previous)).replace('sqlc.arg(next_status)', str(following)))

    phone_lookup = (sqlc_query('identity', 'GetAccountByPhoneHash').removesuffix(';')
                    .replace('$1', SCHOOL_ID).replace('$2', "decode(repeat('45',32),'hex')"))
    output = sql(f"""
BEGIN;
SET LOCAL app.tenant_id='{SCHOOL_ID}';
INSERT INTO account(id,tenant_id,phone_enc,phone_hash,name,base_identity,status)
VALUES ({first+20},{SCHOOL_ID},decode('45','hex'),decode(repeat('45',32),'hex'),'retirement original',2,4);
DO $$ BEGIN
    BEGIN
        INSERT INTO account(id,tenant_id,phone_enc,phone_hash,name,base_identity,status)
        VALUES ({first+21},{SCHOOL_ID},decode('45','hex'),decode(repeat('45',32),'hex'),'retirement duplicate',2,2);
        RAISE EXCEPTION 'archived account released its phone';
    EXCEPTION WHEN unique_violation THEN NULL; END;
END $$;
{change_status(1, 2)}
SELECT 'account:stale|' || status FROM account WHERE id={first+20};
{change_status(4, 5)}
{change_status(5, 2)}
SELECT 'account:cancel|' || status FROM account WHERE id={first+20};
SELECT 'account:hidden|' || count(*) FROM ({phone_lookup}) visible;
INSERT INTO account(id,tenant_id,phone_enc,phone_hash,name,base_identity,status)
VALUES ({first+21},{SCHOOL_ID},decode('45','hex'),decode(repeat('45',32),'hex'),'retirement replacement',2,2);
SELECT 'account:replacement|' || (id={first+21}) FROM ({phone_lookup}) visible;
INSERT INTO content_category(id,tenant_id,parent_id,name) VALUES
({first+10},{SCHOOL_ID},NULL,'retirement parent'),
({first+11},{SCHOOL_ID},{first+10},'retirement child');
INSERT INTO content_item(id,tenant_id,code,version,type,title,category_id,difficulty,author_id,author_type,visibility,status,version_hash)
SELECT {first}+n,{SCHOOL_ID},'ci-retirement-'||n,'1',3,'retirement content',
       CASE WHEN n=1 THEN {first+10} END,2,{first+21},1,1,CASE WHEN n=3 THEN 2 ELSE 1 END,decode(repeat('45',32),'hex')
FROM generate_series(1,3) n;
INSERT INTO content_usage_ref(tenant_id,item_id,source_scope,source_ref)
VALUES ({SCHOOL_ID},{first+2},'ci.retirement','ci:retirement:retained');
{remove_item(2)}
{remove_item(3)}
UPDATE content_item SET status=3 WHERE id={first+3};
{remove_item(3)}
{remove_category(10)}
{remove_item(1)}
INSERT INTO content_item(id,tenant_id,code,version,type,title,category_id,difficulty,author_id,author_type,visibility,status,version_hash)
VALUES ({first+1},{SCHOOL_ID},'ci-retirement-1','1',3,'recreated draft',{first+10},2,{first+21},1,1,1,decode(repeat('45',32),'hex'));
SELECT 'item:recreated|' || count(*) FROM content_item WHERE tenant_id={SCHOOL_ID} AND code='ci-retirement-1' AND version='1';
{remove_category(11)}
{remove_category(10)}
{remove_item(1)}
{remove_category(10)}
SELECT 'category:gone|' || count(*) FROM content_category WHERE id IN ({first+10},{first+11});
SELECT 'item:retained|' || count(*) FROM content_item WHERE id IN ({first+2},{first+3});
ROLLBACK;
""", application=True).splitlines()
    expected = {'account:stale|4', 'account:cancel|5', 'account:hidden|0', 'account:replacement|true',
                'item:1|1', 'item:2|0', 'item:3|0', 'item:recreated|1', 'item:retained|2',
                'category:10|0', 'category:10|1', 'category:11|1', 'category:gone|0'}
    require(expected <= set(output), f'retirement lifecycle, exact draft removal and reference protection: {output}')
    print(f'{mode}: status-owned account cancellation, boolean deletion, draft identity reuse and empty category removal passed', flush=True)


def verify_platform_statistics_storage(sql, mode):
    columns = sql("SELECT column_name || '|' || data_type || '|' || is_nullable "
                  "FROM information_schema.columns WHERE table_schema='public' "
                  "AND table_name='platform_statistics' ORDER BY ordinal_position")
    expected_columns = [
        "tenant_id|bigint|YES", "stat_date|date|NO", "tenant_count|bigint|YES",
        "account_count|bigint|NO", "active_account_count|bigint|NO",
        "course_count|bigint|NO", "active_course_count|bigint|NO",
        "experiment_count|bigint|NO", "active_instance_count|bigint|NO",
        "contest_count|bigint|NO", "active_contest_count|bigint|NO",
        "active_sandbox_count|bigint|NO", "learning_duration_sec|bigint|NO",
    ]
    require(columns.splitlines() == expected_columns,
            f"{mode}: historical trend metrics must be fixed nonnegative bigint facts: {columns}")
    checks = sql("SELECT count(*) FROM pg_constraint WHERE conrelid='platform_statistics'::regclass "
                 "AND contype='c' AND conname IN ('chk_platform_statistics_scope', "
                 "'chk_platform_statistics_nonnegative')")
    require(checks == "2", f"{mode}: trend scope and value constraints are missing: {checks}")
    probe = sql(f"""
BEGIN;
INSERT INTO platform_statistics (stat_date, tenant_count, account_count, active_account_count,
    course_count, active_course_count, experiment_count, active_instance_count, contest_count,
    active_contest_count, active_sandbox_count, learning_duration_sec)
VALUES ('1999-01-01', 5, 4, 3, 2, 1, 6, 2, 3, 1, 2, 3600);
INSERT INTO platform_statistics (tenant_id, stat_date, account_count, active_account_count,
    course_count, active_course_count, experiment_count, active_instance_count, contest_count,
    active_contest_count, active_sandbox_count, learning_duration_sec)
VALUES ({SCHOOL_ID}, '1999-01-02', 4, 3, 2, 1, 6, 2, 3, 1, 2, 3600);
DO $$ BEGIN
    BEGIN
        INSERT INTO platform_statistics (stat_date, tenant_count, account_count, active_account_count,
            course_count, active_course_count, experiment_count, active_instance_count, contest_count,
            active_contest_count, active_sandbox_count, learning_duration_sec)
        VALUES ('1999-01-03', 5, -1, 0, 0, 0, 0, 0, 0, 0, 0, 0);
        RAISE EXCEPTION 'negative trend metric was accepted';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
    BEGIN
        INSERT INTO platform_statistics (tenant_id, stat_date, tenant_count, account_count, active_account_count,
            course_count, active_course_count, experiment_count, active_instance_count, contest_count,
            active_contest_count, active_sandbox_count, learning_duration_sec)
        VALUES ({SCHOOL_ID}, '1999-01-04', 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0);
        RAISE EXCEPTION 'tenant trend accepted a platform-only metric';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
    BEGIN
        INSERT INTO platform_statistics (stat_date, tenant_count, account_count, active_account_count,
            course_count, active_course_count, experiment_count, active_instance_count, contest_count,
            active_contest_count, active_sandbox_count, learning_duration_sec)
        VALUES ('1999-01-05', NULL, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0);
        RAISE EXCEPTION 'platform trend omitted its tenant count';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
END $$;
SELECT count(*) FROM platform_statistics WHERE stat_date IN ('1999-01-01','1999-01-02');
ROLLBACK;
""")
    require("2" in probe.splitlines(),
            f"{mode}: platform and school trend rows must save valid metrics and reject missing/negative/wrong-scope values: {probe}")
    print(f"{mode}: fixed historical trend metrics, integer types, scope and nonnegative constraints passed", flush=True)


def verify_alert_condition_storage(sql, mode):
    columns = sql(
        "SELECT column_name || '|' || data_type || '|' || is_nullable FROM information_schema.columns "
        "WHERE table_schema='public' AND table_name='alert_rule' "
        "AND column_name IN ('condition','operator','threshold','duration_seconds') ORDER BY column_name")
    require(columns.splitlines() == [
        "duration_seconds|integer|NO", "operator|character varying|NO", "threshold|double precision|NO",
    ], f"{mode}: fixed alert conditions must use required native columns: {columns}")
    for column, invalid in (
        ("operator", "'eq'"), ("threshold", "'NaN'::float8"),
        ("threshold", "'Infinity'::float8"), ("threshold", "'-Infinity'::float8"),
        ("duration_seconds", "-1"), ("metric", "'unregistered.metric'"),
    ):
        probe = sql(f"""
BEGIN;
INSERT INTO alert_rule (id, tenant_id, name, metric, operator, threshold, duration_seconds, level)
VALUES (980000000000009904, NULL, 'native-condition-probe', 'sandbox.active_count', 'gte', 0, 0, 1);
DO $$ BEGIN
    BEGIN
        UPDATE alert_rule SET {column}={invalid} WHERE id=980000000000009904;
        RAISE EXCEPTION 'invalid alert condition was accepted';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
END $$;
ROLLBACK;
""")
        require("DO" in probe.splitlines(), f"{mode}: invalid alert {column} was accepted")
    print(f"{mode}: native alert condition types, zero values, finite thresholds and closed operator/metric constraints passed", flush=True)


def verify_native_grading_fields(sql, mode):
    columns = sql("SELECT table_name || '.' || column_name || '|' || data_type || '|' || is_nullable "
                  "FROM information_schema.columns WHERE table_schema='public' AND "
                  "((table_name='grade_level_config' AND column_name IN ('warning_rules','fail_count','min_gpa')) "
                  "OR (table_name='academic_warning' AND column_name IN ('detail','failed_count','gpa')) "
                  "OR (table_name='assignment' AND column_name IN ('late_penalty','late_penalty_kind','late_penalty_value'))) "
                  "ORDER BY table_name,column_name")
    require(columns.splitlines() == [
        "academic_warning.failed_count|integer|YES", "academic_warning.gpa|numeric|NO",
        "assignment.late_penalty_kind|smallint|YES", "assignment.late_penalty_value|numeric|YES",
        "grade_level_config.fail_count|integer|NO", "grade_level_config.min_gpa|numeric|NO",
    ], f"{mode}: grading scalars must use native columns with explicit nullability: {columns}")
    config = sql(f"SELECT id FROM grade_level_config WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    require("0|1.23456789" in sql(f"BEGIN; UPDATE grade_level_config SET fail_count=0,min_gpa=1.23456789 WHERE id={config}; "
                                 f"SELECT fail_count,min_gpa FROM grade_level_config WHERE id={config}; ROLLBACK").splitlines(),
            "native warning thresholds lost zero or decimal precision")
    for column, value in (("fail_count", "-1"), ("min_gpa", "-0.001"),
                          ("min_gpa", "4.001"), ("min_gpa", "'NaN'::numeric"),
                          ("min_gpa", "'Infinity'::numeric"), ("min_gpa", "'-Infinity'::numeric")):
        sql(f"BEGIN; UPDATE grade_level_config SET {column}={value} WHERE id={config}", error="check constraint")
    student, semester = sql(f"SELECT student_id,semester_id FROM academic_warning WHERE tenant_id={SCHOOL_ID} LIMIT 1").split('|')
    for typ, count, gpa in ((1, "NULL", "2"), (1, "0", "2"), (1, "-1", "2"),
                            (2, "1", "2"), (2, "NULL", "4.1"), (2, "NULL", "'NaN'::numeric")):
        sql(f"BEGIN; DELETE FROM academic_warning WHERE tenant_id={SCHOOL_ID} AND student_id={student} AND semester_id={semester}; "
            "INSERT INTO academic_warning(tenant_id,student_id,semester_id,type,failed_count,gpa,status,notify_trace_id) "
            f"VALUES({SCHOOL_ID},{student},{semester},{typ},{count},{gpa},1,'native-grade-check')", error="check constraint")
    assignment = sql(f"SELECT id FROM assignment WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    for policy, kind, value in ((2, "NULL", "NULL"), (2, "1", "NULL"), (2, "NULL", "0"),
                                (2, "3", "1"), (2, "1", "-1"), (2, "1", "2147483648"),
                                (2, "2", "100.1"), (2, "2", "'NaN'::numeric"),
                                (2, "1", "'Infinity'::numeric"), (1, "1", "0"), (3, "2", "0")):
        sql("BEGIN; INSERT INTO assignment(id,tenant_id,course_id,title,due_at,max_attempts,late_policy,late_penalty_kind,late_penalty_value,status) "
            f"SELECT 980000000000009905,tenant_id,course_id,'native-penalty-check',due_at,1,{policy},{kind},{value},1 "
            f"FROM assignment WHERE id={assignment}", error="chk_assignment_late_penalty")
    for kind, value in ((1, "0"), (1, "12.125"), (2, "0"), (2, "12.5")):
        output = sql("BEGIN; INSERT INTO assignment(id,tenant_id,course_id,title,due_at,max_attempts,late_policy,late_penalty_kind,late_penalty_value,status) "
                     f"SELECT 980000000000009905,tenant_id,course_id,'native-penalty-check',due_at,1,2,{kind},{value},1 "
                     f"FROM assignment WHERE id={assignment}; SELECT late_penalty_value FROM assignment WHERE id=980000000000009905; ROLLBACK")
        require(value in output.splitlines(), "native penalty changed explicit zero or fractional values")
    print(f"{mode}: native warning thresholds/facts and late penalties, exact decimals, zero values and invalid type/scope combinations passed", flush=True)


def verify_tenant_modules_storage(sql, mode):
    require(sql("SELECT column_name || '|' || data_type || '|' || is_nullable FROM information_schema.columns "
                "WHERE table_schema='public' AND table_name='tenant' AND column_name IN ('feature_flags','enabled_modules')") ==
            'enabled_modules|ARRAY|NO', 'tenant module authorization must use a native non-null array')
    require(sql(f"SELECT enabled_modules::text FROM tenant WHERE id={SCHOOL_ID}") == '{teaching,experiment,contest}',
            'tenant module seed does not match product authorization')
    for invalid in ("NULL", "ARRAY[]::text[]", "ARRAY['unknown']", "ARRAY['teaching','teaching']",
                    "ARRAY['grade','teaching']", "ARRAY['teaching',NULL]", "ARRAY[['teaching','grade']]",
                    "'[0:0]={teaching}'::text[]"):
        sql(f"BEGIN; UPDATE tenant SET enabled_modules={invalid} WHERE id={SCHOOL_ID}", error='constraint')
    require('teaching,experiment,contest,sim,grade' in sql(
        "BEGIN; INSERT INTO tenant(id,code,name,type,status,deploy_mode) "
        "VALUES(980000000000009906,'module-default-check','module-default-check',3,1,1); "
        "SELECT array_to_string(enabled_modules,',') FROM tenant WHERE id=980000000000009906; ROLLBACK").splitlines(),
        'new tenant did not enable all registered modules by default')
    print(f"{mode}: native tenant module array, default authorization and closed canonical set constraints passed", flush=True)


def verify_sim_package_native_fields(sql, mode):
    require(sql("SELECT column_name || '|' || data_type || '|' || is_nullable FROM information_schema.columns "
                "WHERE table_schema='public' AND table_name='sim_package' "
                "AND column_name IN ('scale_limit','code_trace','backend_config','max_nodes','max_tick','max_events') ORDER BY column_name").splitlines() ==
            ['max_events|integer|NO', 'max_nodes|integer|NO', 'max_tick|integer|NO'],
            'simulation must store native limits without an unused code trace summary')
    package = sql("SELECT id FROM sim_package ORDER BY id LIMIT 1")
    for column, invalid in (('max_nodes', 0), ('max_nodes', 10001), ('max_tick', 0),
                             ('max_tick', 100001), ('max_events', 0), ('max_events', 100001)):
        sql(f"BEGIN; UPDATE sim_package SET {column}={invalid} WHERE id={package}", error='check constraint')
    require(sql(f"SELECT count(*) FROM sim_package WHERE id={package} AND max_nodes>0 AND max_tick>0 AND max_events>0") == '1',
            'simulation limits were not initialized from the actual package manifest')
    print(f"{mode}: native simulation limits, invalid ranges and removal of unused code trace storage passed", flush=True)


def verify_course_schedule_storage(sql, mode):
    course = sql(f"SELECT id FROM course WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    require(bool(course), 'course schedule acceptance requires a real seeded course')
    require(sql("SELECT data_type || '|' || COALESCE(numeric_precision::text,'unbounded') "
                "FROM information_schema.columns WHERE table_schema='public' AND table_name='course' AND column_name='credits'") ==
            'numeric|unbounded', 'course credits must preserve decimals without a fixed scale')
    for invalid in ('-1', '100', "'NaN'::numeric", "'Infinity'::numeric", "'-Infinity'::numeric", 'NULL'):
        sql(f"BEGIN; UPDATE course SET credits={invalid} WHERE id={course}", error='constraint')
    require('0|1.23456789' in sql(
        f"BEGIN; UPDATE course SET credits=0 WHERE id={course}; "
        f"SELECT credits::text || '|' || 1.23456789::numeric::text FROM course WHERE id={course}; ROLLBACK").splitlines(),
        'zero academic credits were rejected or rounded')
    require('1.23456789' in sql(
        f"BEGIN; UPDATE course SET credits=1.23456789 WHERE id={course}; "
        f"SELECT credits::text FROM course WHERE id={course}; ROLLBACK").splitlines(),
        'academic credits lost precision in the native column')
    valid = [{'weekday': 2, 'period': '13:30–15:05', 'room': '实验室 A302'},
             {'weekday': 5, 'period': '第 3–4 节'}]
    encoded = json.dumps(valid, ensure_ascii=False).replace("'", "''")
    require('t' in sql(
        f"BEGIN; UPDATE course SET schedule='{encoded}'::jsonb WHERE id={course}; "
        f"SELECT schedule='{encoded}'::jsonb FROM course WHERE id={course}; ROLLBACK").splitlines(),
        'multiple ordered schedule slots failed to round trip')
    invalid_schedules = [None, {}, {'items': valid}, [None], [1], [[]], [{}],
                         [{'weekday': 1}], [{'period': '第 1 节'}],
                         [{'weekday': None, 'period': '第 1 节'}],
                         [{'weekday': '1', 'period': '第 1 节'}],
                         [{'weekday': 0, 'period': '第 1 节'}],
                         [{'weekday': 8, 'period': '第 1 节'}],
                         [{'weekday': 1.5, 'period': '第 1 节'}],
                         [{'weekday': 1, 'period': None}],
                         [{'weekday': 1, 'period': 1}],
                         [{'weekday': 1, 'period': ' '}],
                         [{'weekday': 1, 'period': '时' * 65}],
                         [{'weekday': 1, 'period': '第 1 节', 'room': None}],
                         [{'weekday': 1, 'period': '第 1 节', 'room': 1}],
                         [{'weekday': 1, 'period': '第 1 节', 'room': '室' * 129}],
                         [{'weekday': 1, 'period': '第 1 节', 'unused': True}]]
    for invalid in invalid_schedules:
        encoded = json.dumps(invalid, ensure_ascii=False).replace("'", "''")
        sql(f"BEGIN; UPDATE course SET schedule='{encoded}'::jsonb WHERE id={course}", error='check constraint')
    sql(f"BEGIN; UPDATE course SET schedule=NULL WHERE id={course}", error='not-null constraint')
    print(f"{mode}: typed course schedules, rejected malformed slots, zero credits and exact decimal storage passed", flush=True)


def verify_database_model(sql, mode):
    inventory = sql("SELECT count(DISTINCT c.table_name),count(*) FROM information_schema.columns c "
                    "JOIN information_schema.tables t USING (table_catalog,table_schema,table_name) "
                    "WHERE c.table_schema='public' AND t.table_type='BASE TABLE' AND c.table_name<>'schema_migrations'")
    print(f"{mode}: database tables and columns: {inventory}", flush=True)
    verify_platform_statistics_storage(sql, mode)
    verify_alert_condition_storage(sql, mode)
    verify_native_grading_fields(sql, mode)
    verify_tenant_modules_storage(sql, mode)
    verify_sim_package_native_fields(sql, mode)
    verify_course_schedule_storage(sql, mode)
    verify_retirement_storage(sql, mode)
    verify_content_identity_storage(sql, mode)
    verify_contest_fact_storage(sql, mode)
    retired_metadata = "('platform_admin','created_at'),('platform_admin','updated_at'),('account','updated_at'),('account','activated_at'),('experiment_group','created_at'),('group_member','created_at'),('tenant_application','created_at'),('tenant_application','updated_at'),('team','created_at'),('team_member','joined_at'),('vuln_source','created_at'),('vuln_source','updated_at'),('sim_package_review','created_at'),('sim_package_review','updated_at'),('transfer_task','updated_at'),('experiment_instance','score')"
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                f"AND (table_name,column_name) IN ({retired_metadata})") == "0",
            "identity and group storage must contain useful business facts rather than generic write metadata")
    application_times = sql("SELECT column_name, data_type, is_nullable FROM information_schema.columns "
                            "WHERE table_schema='public' AND table_name='tenant_application' "
                            "AND column_name IN ('submitted_at','reviewed_at') ORDER BY column_name")
    require(application_times.splitlines() == ["reviewed_at|timestamp with time zone|YES",
                                               "submitted_at|timestamp with time zone|NO"],
            "school application timestamps must represent submission and an optional review")
    verify_sandbox_preparation_storage(sql, mode)
    verify_business_composition_references(sql, mode)
    verify_judge_composition_references(sql, mode)
    verify_transaction_outbox_storage(sql, mode)
    verify_sandbox_composition_storage(sql, mode)
    verify_sandbox_identity_and_delivery(sql, mode)
    verify_contest_ladder_storage(sql, mode)
    verify_contest_ladder_plan(sql, mode)
    verify_sms_code_storage(sql, mode)
    verify_activation_code_storage(sql, mode)
    verify_execution_storage(sql, mode)
    verify_teaching_dispatch_storage(sql, mode)
    verify_submission_projection(sql, mode)
    verify_content_reference_and_report_storage(sql, mode)
    duplicate_student_year = sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                                 "AND table_name='account' AND column_name='enrollment_year'")
    require(duplicate_student_year == "0", "student enrollment year must have one authority in organization_unit, not an account copy")
    duplicate_battle_entry_active = sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                                        "AND table_name='battle_entry' AND column_name='is_active'")
    require(duplicate_battle_entry_active == "0", "battle entry activation must derive from its highest version, not a stored flag")
    duplicate_sandbox_keep_alive = sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                                       "AND table_name='sandbox' AND column_name='keep_alive'")
    require(duplicate_sandbox_keep_alive == "0", "sandbox keep-alive enablement must derive from its optional deadline")
    duplicate_contest_safety_pause = sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                                         "AND table_name='contest' AND column_name='safety_paused'")
    require(duplicate_contest_safety_pause == "0", "contest pause state must derive from its nullable pause start")
    force_gaps = sql("SELECT COALESCE(string_agg(c.relname, ',' ORDER BY c.relname), '') "
                     "FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace "
                     "WHERE n.nspname='public' AND c.relkind='r' AND c.relrowsecurity AND NOT c.relforcerowsecurity")
    require(force_gaps == "", f"every RLS-protected table must force row security for its owner: {force_gaps}")
    # tenant_application is a global workflow table and is inaccessible to chaimir_app by grants.
    rls_gaps = sql("SELECT COALESCE(string_agg(c.relname, ',' ORDER BY c.relname), '') "
                   "FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace "
                   "JOIN pg_attribute a ON a.attrelid=c.oid AND a.attname='tenant_id' AND NOT a.attisdropped "
                   "WHERE n.nspname='public' AND c.relkind='r' AND c.relname<>'tenant_application' "
                   "AND (NOT c.relrowsecurity OR NOT c.relforcerowsecurity OR NOT EXISTS ("
                   "SELECT 1 FROM pg_policies p WHERE p.schemaname=n.nspname AND p.tablename=c.relname "
                   "AND (p.qual ILIKE '%tenant_id%' OR p.with_check ILIKE '%tenant_id%'))) ")
    require(rls_gaps == "", f"tenant-scoped tables must force row security with a tenant policy: {rls_gaps}")
    rls_write_gaps = sql("SELECT COALESCE(string_agg(tablename || '.' || policyname, ',' ORDER BY tablename, policyname), '') "
                         "FROM pg_policies WHERE schemaname='public' AND cmd IN ('ALL','INSERT','UPDATE') "
                         "AND with_check IS NULL")
    require(rls_write_gaps == "", f"every writable row-security policy must state its write tenant check: {rls_write_gaps}")
    floating_columns = sql("SELECT COALESCE(string_agg(table_name || '.' || column_name, ',' ORDER BY table_name, column_name), '') "
                            "FROM information_schema.columns c WHERE table_schema='public' AND data_type IN ('real','double precision') AND EXISTS (SELECT 1 FROM information_schema.tables t WHERE t.table_schema=c.table_schema AND t.table_name=c.table_name AND t.table_type='BASE TABLE') AND (table_name,column_name) NOT IN (('alert_rule','threshold'),('battle_rating','score'),('battle_match','rating_a_before'),('battle_match','rating_b_before'),('battle_match','rating_delta'),('battle_match','k_factor'))")
    require(floating_columns == "", f"exact decimal business facts must not use binary floating-point columns: {floating_columns}")
    numeric_score_columns = sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND udt_name='numeric' "
                                "AND (table_name,column_name) IN (('course_experiment_source','max_score'),"
                                "('course_experiment_score','score'),('course_experiment_score','max_score'),"
                                "('contest_safety_incident','paused_seconds'))")
    require(numeric_score_columns == "4", f"score and elapsed-time columns must use PostgreSQL numeric: {numeric_score_columns}")
    pause_precision = sql("SELECT numeric_precision::text || '|' || numeric_scale::text FROM information_schema.columns "
                          "WHERE table_schema='public' AND table_name='contest_safety_incident' AND column_name='paused_seconds'")
    require(pause_precision == "20|9", f"safety pause duration must preserve nanosecond-scale seconds: {pause_precision}")
    score_round_trip = sql(f"""
BEGIN;
INSERT INTO course_experiment_source (tenant_id, experiment_id, course_id, title, max_score, available, source_revision)
VALUES ({SCHOOL_ID}, 980000000000009904, NULL, 'numeric precision probe', '1.23456789012345678901', false, 1);
INSERT INTO course_experiment_score (tenant_id, experiment_id, instance_id, student_id, score, max_score, score_revision, pending)
SELECT {SCHOOL_ID}, 980000000000009904, 980000000000009905, id, '0.12345678901234567890', '1.23456789012345678901', 1, false
FROM account WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1;
SELECT score::text || '|' || max_score::text FROM course_experiment_score
WHERE tenant_id={SCHOOL_ID} AND instance_id=980000000000009905;
ROLLBACK;
""")
    require("0.12345678901234567890|1.23456789012345678901" in score_round_trip.splitlines(),
            f"course experiment scores must persist exact decimal values without binary rounding: {score_round_trip!r}")
    contest_id = sql(f"SELECT id FROM contest WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    actor_id = sql(f"SELECT id FROM account WHERE tenant_id={SCHOOL_ID} AND is_school_admin ORDER BY id LIMIT 1")
    require(contest_id.isdecimal() and actor_id.isdecimal(), "contest pause precision probe requires seeded contest and school administrator")
    pause_round_trip = sql(f"""
BEGIN;
INSERT INTO contest_safety_incident (tenant_id, event_id, contest_id, sandbox_id, source_ref, scope_ref,
    occurred_at, resolved_at, resolution, resolved_by, paused_seconds)
VALUES ({SCHOOL_ID}, 'acceptance-numeric-pause', {contest_id}, 1, 'numeric-source', 'numeric-scope',
    now(), now(), 2, {actor_id}, '0.123456789');
SELECT paused_seconds::text FROM contest_safety_incident WHERE tenant_id={SCHOOL_ID} AND event_id='acceptance-numeric-pause';
ROLLBACK;
""")
    require("0.123456789" in pause_round_trip.splitlines(),
            f"contest pause duration must persist nanosecond precision: {pause_round_trip!r}")
    alert_scope_schema = sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND "
                             "((table_name='alert_rule' AND column_name='rule_tenant_key' AND is_generated='ALWAYS') OR "
                             "(table_name IN ('alert_evaluation','alert_event') AND column_name='rule_tenant_key' "
                             "AND is_nullable='NO'))")
    alert_redundant_scope = sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                                "AND table_name='alert_rule' AND column_name='scope'")
    alert_scope_constraints = sql("SELECT count(*) FROM pg_constraint WHERE contype='f' AND "
                                  "conrelid IN ('alert_evaluation'::regclass,'alert_event'::regclass) "
                                  "AND confrelid='alert_rule'::regclass")
    require(alert_scope_schema == "3" and alert_scope_constraints == "2" and alert_redundant_scope == "0",
            "alert ownership must derive from tenant_id while evaluation and delivery bind the explicit owner key")
    school_rule_id = sql(f"SELECT id FROM alert_rule WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    require(school_rule_id.isdecimal(), "the tenant-scoped alert rule seed is required")
    alert_scope_probe = sql(f"""
BEGIN;
INSERT INTO alert_rule (id, tenant_id, name, metric, operator, threshold, duration_seconds, level)
VALUES (980000000000009901, NULL, 'global-scope-probe', 'sandbox.active_count', 'gt', 0, 0, 1);
INSERT INTO alert_evaluation (rule_id, tenant_id, rule_tenant_key, revision, observed_at)
VALUES (980000000000009901, {SCHOOL_ID}, 0, 1, now());
INSERT INTO alert_event (id, rule_id, rule_tenant_key, tenant_id, level, message, status)
VALUES (980000000000009902, 980000000000009901, 0, {SCHOOL_ID}, 1, 'global rule per-school event', 1);
DO $$ BEGIN
    BEGIN
        INSERT INTO alert_evaluation (rule_id, tenant_id, rule_tenant_key, revision, observed_at)
        VALUES (980000000000009901, 979999999999999998, 0, 1, now());
        RAISE EXCEPTION 'alert evaluation accepted an unknown tenant';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
    BEGIN
        INSERT INTO alert_event (id, rule_id, rule_tenant_key, tenant_id, level, message, status)
        VALUES (980000000000009903, {school_rule_id}, 0, {SCHOOL_ID}, 1, 'cross-tenant rule reference', 1);
        RAISE EXCEPTION 'school event accepted a mismatched rule owner';
    EXCEPTION WHEN check_violation OR foreign_key_violation THEN NULL;
    END;
END $$;
ROLLBACK;
""")
    require("DO" in alert_scope_probe.splitlines(),
            "a platform alert rule must evaluate per school while cross-tenant rule references are rejected")
    foreign_keys = json.loads(sql("SELECT COALESCE(json_agg(json_build_object('child',child.relname,'parent',parent.relname,"
                                  "'constraint',fk.conname,'child_columns',keys.child_columns,'parent_columns',keys.parent_columns)), '[]') "
                                  "FROM pg_constraint fk JOIN pg_class child ON child.oid=fk.conrelid "
                                  "JOIN pg_class parent ON parent.oid=fk.confrelid JOIN pg_namespace ns ON ns.oid=child.relnamespace "
                                  "CROSS JOIN LATERAL (SELECT array_agg(ca.attname::text ORDER BY k.ordinality) child_columns, "
                                  "array_agg(pa.attname::text ORDER BY k.ordinality) parent_columns "
                                  "FROM unnest(fk.conkey,fk.confkey) WITH ORDINALITY k(child_attnum,parent_attnum,ordinality) "
                                  "JOIN pg_attribute ca ON ca.attrelid=child.oid AND ca.attnum=k.child_attnum "
                                  "JOIN pg_attribute pa ON pa.attrelid=parent.oid AND pa.attnum=k.parent_attnum) keys "
                                  "WHERE ns.nspname='public' AND fk.contype='f' "
                                  "AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid=child.oid AND a.attname='tenant_id' AND NOT a.attisdropped) "
                                  "AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid=parent.oid AND a.attname='tenant_id' AND NOT a.attisdropped)"))
    cross_scope_keys = {
        ("team_member", "account", ("member_tenant_id", "account_id"), ("tenant_id", "id")),
        ("judge_task", "account", ("submitter_tenant_id", "submitter_id"), ("tenant_id", "id")),
        ("solve_submission", "account", ("submitter_tenant_id", "submitter_id"), ("tenant_id", "id")),
        ("alert_evaluation", "alert_rule", ("rule_id", "rule_tenant_key"), ("id", "rule_tenant_key")),
        ("alert_event", "alert_rule", ("rule_id", "rule_tenant_key"), ("id", "rule_tenant_key")),
        ("announcement_read", "system_announcement", ("announcement_id",), ("id",)),
    }
    tenant_foreign_key_gaps = []
    observed_cross_scope = set()
    for key in foreign_keys:
        columns = tuple(key["child_columns"]), tuple(key["parent_columns"])
        identity = key["child"], key["parent"], *columns
        if identity in cross_scope_keys:
            observed_cross_scope.add(identity)
        elif ("tenant_id", "tenant_id") not in zip(*columns):
            tenant_foreign_key_gaps.append(key["child"] + "." + key["constraint"])
    require(not tenant_foreign_key_gaps,
            f"Tenant foreign keys must bind the same tenant or the exact declared cross-scope identity: {tenant_foreign_key_gaps}")
    require(observed_cross_scope == cross_scope_keys, "Declared cross-scope foreign keys are missing or changed")
    tenant_anchor_fks = sql("SELECT child.relname || ':' || ca.attname || '>' || parent.relname || ':' || pa.attname "
                            "FROM pg_constraint fk JOIN pg_class child ON child.oid=fk.conrelid "
                            "JOIN pg_class parent ON parent.oid=fk.confrelid "
                            "JOIN unnest(fk.conkey,fk.confkey) WITH ORDINALITY k(child_attnum,parent_attnum,ordinality) ON true "
                            "JOIN pg_attribute ca ON ca.attrelid=child.oid AND ca.attnum=k.child_attnum "
                            "JOIN pg_attribute pa ON pa.attrelid=parent.oid AND pa.attnum=k.parent_attnum "
                            "WHERE fk.contype='f' AND parent.relname='tenant' AND child.relname IN "
                            "('alert_evaluation','audit_log','grade_level_config','system_announcement') "
                            "ORDER BY child.relname")
    require(tenant_anchor_fks.splitlines() == [
        "alert_evaluation:tenant_id>tenant:id",
        "audit_log:tenant_id>tenant:id",
        "grade_level_config:tenant_id>tenant:id",
        "system_announcement:tenant_id>tenant:id",
    ], f"tenant evaluation, audit, grade configuration and announcement rows must reference their tenant: {tenant_anchor_fks}")
    notification_receiver_fk = sql("SELECT string_agg(ca.attname || '>' || pa.attname, ',' ORDER BY k.ordinality) || ':' || fk.confdeltype::text "
                                   "FROM pg_constraint fk JOIN LATERAL unnest(fk.conkey,fk.confkey) WITH ORDINALITY "
                                   "k(child_attnum,parent_attnum,ordinality) ON true "
                                   "JOIN pg_attribute ca ON ca.attrelid=fk.conrelid AND ca.attnum=k.child_attnum "
                                   "JOIN pg_attribute pa ON pa.attrelid=fk.confrelid AND pa.attnum=k.parent_attnum "
                                   "WHERE fk.contype='f' AND fk.conrelid='notification'::regclass AND fk.confrelid='account'::regclass "
                                   "GROUP BY fk.oid")
    require(notification_receiver_fk == "tenant_id>tenant_id,receiver_id>id:c",
            f"notification ownership must bind the same-tenant receiver and cascade with account deletion: {notification_receiver_fk}")
    tenant_anchor_rejections = sql(f"""
BEGIN;
DO $$ BEGIN
    BEGIN
        INSERT INTO audit_log (id, tenant_id, actor_id, actor_role, action, target_type, detail)
        VALUES (979999999999999997, 979999999999999998, 1, 1, 'acceptance', 'acceptance', '{{}}');
        RAISE EXCEPTION 'audit log accepted an unknown tenant';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
    BEGIN
        INSERT INTO grade_level_config (id, tenant_id, name, fail_count, min_gpa)
        VALUES (979999999999999996, 979999999999999998, 'unknown tenant', 0, 0);
        RAISE EXCEPTION 'grade configuration accepted an unknown tenant';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
    BEGIN
        INSERT INTO system_announcement (id, tenant_id, title, content, publisher_id)
        VALUES (979999999999999995, 979999999999999998, 'unknown tenant', 'probe', 1);
        RAISE EXCEPTION 'school announcement accepted an unknown tenant';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
    BEGIN
        INSERT INTO notification (id, tenant_id, receiver_id, type, title, content, source_ref)
        VALUES (979999999999999994, {SCHOOL_ID}, 979999999999999998, 'acceptance', 'probe', 'probe', 'unknown receiver');
        RAISE EXCEPTION 'notification accepted an unknown receiver';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
END $$;
ROLLBACK;
""")
    require("DO" in tenant_anchor_rejections.splitlines(),
            "tenant anchors and notification receiver ownership must reject missing references")
    if mode == "saas":
        other_tenant = int(sql(f"SELECT id FROM tenant WHERE code = '{ISOLATION_CODE}'"))
        cross_tenant_receiver = sql(f"SELECT id FROM account WHERE tenant_id={other_tenant} ORDER BY id LIMIT 1")
        require(cross_tenant_receiver.isdecimal(), "the SaaS isolation tenant must have an account for receiver-FK testing")
        sql(f"INSERT INTO notification (id, tenant_id, receiver_id, type, title, content, source_ref) "
            f"VALUES (979999999999999993, {SCHOOL_ID}, {cross_tenant_receiver}, 'acceptance', 'probe', 'probe', 'cross-tenant receiver')",
            error="violates foreign key constraint")
    team_member_account_key = sql("SELECT string_agg(ca.attname || '>' || pa.attname, ',' ORDER BY k.ordinality) "
                                  "FROM pg_constraint fk JOIN LATERAL unnest(fk.conkey, fk.confkey) WITH ORDINALITY "
                                  "k(child_attnum,parent_attnum,ordinality) ON true "
                                  "JOIN pg_attribute ca ON ca.attrelid=fk.conrelid AND ca.attnum=k.child_attnum "
                                  "JOIN pg_attribute pa ON pa.attrelid=fk.confrelid AND pa.attnum=k.parent_attnum "
                                  "WHERE fk.contype='f' AND fk.conrelid='team_member'::regclass AND fk.confrelid='account'::regclass")
    require(team_member_account_key == "member_tenant_id>tenant_id,account_id>id",
            f"cross-tenant contest membership must bind the member's declared tenant and account: {team_member_account_key}")
    app_role = sql("SELECT r.rolcanlogin::text || '|' || r.rolsuper::text || '|' || r.rolbypassrls::text || '|' || "
                   "(SELECT count(*)::text FROM pg_auth_members m WHERE m.member=r.oid) || '|' || "
                   "(SELECT count(*)::text FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace "
                   "WHERE n.nspname='public' AND c.relowner=r.oid) "
                   "FROM pg_roles r WHERE r.rolname='chaimir_app'")
    require(app_role == "true|false|false|0|0",
            f"application role must be login-only, non-superuser, non-bypass, ungranted and not a table owner: {app_role}")
    account_id = sql(f"SELECT id FROM account WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    owner_name = sql("SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid='account'::regclass")
    require(re.fullmatch(r"[a-z_][a-z0-9_]*", owner_name) is not None,
            f"unexpected account table owner: {owner_name!r}")
    sql("CREATE ROLE rls_owner_probe NOLOGIN NOBYPASSRLS; "
        "GRANT SELECT, UPDATE ON account TO rls_owner_probe; "
        "ALTER TABLE account OWNER TO rls_owner_probe")
    try:
        own_tenant = sql(f"BEGIN; SET LOCAL ROLE rls_owner_probe; SET LOCAL app.tenant_id='{SCHOOL_ID}'; "
                         f"SELECT count(*) FROM account WHERE tenant_id={SCHOOL_ID}; ROLLBACK").splitlines()
        other_tenant = sql("BEGIN; SET LOCAL ROLE rls_owner_probe; SET LOCAL app.tenant_id='910000000000000099'; "
                           f"SELECT count(*) FROM account WHERE tenant_id={SCHOOL_ID}; ROLLBACK").splitlines()
        own_counts = [line for line in own_tenant if line.isdecimal()]
        other_counts = [line for line in other_tenant if line.isdecimal()]
        require(len(own_counts) == 1 and int(own_counts[0]) > 0 and other_counts == ["0"],
                f"FORCE RLS must filter reads for a non-bypass table owner: own={own_tenant}, other={other_tenant}")
        sql(f"BEGIN; SET LOCAL ROLE rls_owner_probe; SET LOCAL app.tenant_id='{SCHOOL_ID}'; "
            f"UPDATE account SET tenant_id=910000000000000099 WHERE id={account_id};",
            error="row-level security policy")
    finally:
        sql(f"ALTER TABLE account OWNER TO {owner_name}; DROP ROLE rls_owner_probe")
    require(sql("SELECT count(*) FROM information_schema.tables WHERE table_schema='public' "
                "AND table_type='BASE TABLE' AND table_name IN ('department','major','class')") == "0",
            "organization hierarchy must have one canonical table, not three parallel entity tables")
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND "
                "((table_name='organization_unit' AND column_name='parent_kind' AND is_generated='ALWAYS') OR "
                "(table_name='account' AND column_name='org_unit_kind' AND is_generated='ALWAYS'))") == "2" and
            sql("SELECT count(*) FROM pg_constraint WHERE conname IN ('fk_organization_unit_parent','fk_account_org_unit') "
                "AND contype='f'") == "2",
            "organization node and account identity types must be generated and enforced by composite foreign keys")
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND "
                "(table_name,column_name) IN (('notification','read_at'),('course_grade','is_overridden'),"
                "('grade_review','is_locked'),('content_item','usage_count'),('content_usage_ref','item_code'),"
                "('content_usage_ref','item_version'),('content_usage_ref','id'),('content_usage_ref','created_at'),"
                "('activation_code','id'),('activation_code','created_at'),"
                "('runtime','created_at'),('runtime','updated_at'),('runtime_image','created_at'),('tool','created_at'),('tool','updated_at'),('tenant_quota','updated_at'),('solve_submission','source_ref'),('solve_submission','scope_ref'),('battle_match','source_ref'),('battle_match','scope_ref'),('battle_match','score_delta'),('contest_problem','dynamic_score'),('transfer_task','channel'),('transfer_task','artifact_content_type'),('transfer_task','artifact_file_name'),('experiment','template_ref'),('experiment','template_version'),('experiment_instance','source_ref'),('experiment_instance','scope_ref'),('sandbox','namespace'),('sandbox_lifecycle_outbox','source_ref'),('sandbox_lifecycle_outbox','scope_ref'),('sandbox_lifecycle_outbox','created_at'),('sandbox_lifecycle_outbox','updated_at'),('sandbox_composition','status'),('sandbox_composition','created_at'),('sandbox_composition','updated_at'),"
                "('sandbox_composition_prepull','id'),('sandbox_composition_prepull','daemonset_name'),"
                "('sandbox_composition_prepull','image_closure'),('sandbox_composition_prepull','completed_at'),"
                "('sandbox_composition_prepull','created_at'),('sandbox_composition_prepull','updated_at'),"
                "('system_announcement','scope'),('announcement_read','read_at'),('notification_preference','enabled'),"
                "('account','class_id'),('account','department_id'),"
                "('platform_statistics','scope'),('platform_statistics','id'),('platform_statistics','created_at'),"
                "('alert_event','notify_trace_id'),('backup_record','type'),"
                "('sim_share','id'),('sim_share','created_by'),('sim_share','status'),"
                "('sim_share','created_at'),('sim_share','updated_at'),"
                "('sim_session','created_at'),('sim_session','updated_at'),('sim_session','compute'),('judge_result','id'),('checkpoint_result','id'),('experiment_report','id'),('academic_warning','id'),"
                "('contest_access_grant','created_at'),('contest_access_grant','updated_at'),"
                "('notification_preference','id'),('announcement_read','id'),"
                "('course_member','id'),('submission_draft','id'),('lesson_progress','id'),('course_grade','id'),"
                "('sim_action_log','id'),('sim_action_log','created_at'),"
                "('paper_item','id'),('paper_item','created_at'),('paper_item','item_code'),('paper_item','item_version'),"
                "('runtime_image','genesis_baked'),('experiment_report','status'),('judge_task','sandbox_mode'),('submission_judge_outbox','source_owner_id'),('submission_judge_outbox','source_course_id'),('submission_judge_outbox','student_id'),('submission_judge_outbox','item_code'),('submission_judge_outbox','item_version'),('group_member','id'),"
                "('team_member','id'),('battle_rating','id'),('battle_rating','rank'),('battle_rating','solved_count'),('battle_rating','last_solve_at'),('battle_rating','updated_at'),('grade_lock_outbox','id'),"
                "('teaching_grade_event_outbox','id'),('semester','start_date'),('semester','end_date'),"
                "('submission','is_late'),('assignment','updated_at'),('assignment_item','created_at'),"
                "('submission_judge_outbox','id'),('submission_judge_outbox','created_at'),('submission_judge_outbox','updated_at'),('submission_judge_outbox','source_ref'),('submission_judge_outbox','extra_input'),('submission','auto_score'),('submission','final_score'),('submission','status'),('paper','updated_at'),('vuln_problem','created_at'))") == "0",
            "derived values, unused update timestamps, and unused identities must not be stored")
    for table, expected_key in (
        ("checkpoint_result", "PRIMARY KEY (tenant_id, instance_id, checkpoint_id)"),
        ("experiment_report", "PRIMARY KEY (tenant_id, instance_id, student_id)"),
        ("academic_warning", "PRIMARY KEY (tenant_id, student_id, semester_id, type)"),
    ):
        primary_key = sql(f"SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid='{table}'::regclass AND contype='p'")
        require(primary_key == expected_key,
                f"{table} must use its product identity as the primary key: {primary_key}")
    notification_read_type = sql("SELECT data_type || '|' || is_nullable || '|' || COALESCE(column_default, '') "
                                  "FROM information_schema.columns WHERE table_schema='public' "
                                  "AND table_name='notification' AND column_name='is_read'")
    require(notification_read_type == "boolean|NO|false",
            f"notification read state must be a non-null boolean defaulting unread: {notification_read_type}")
    hmac_columns = sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND udt_name='bytea' "
                       "AND (table_name,column_name) IN (('account','phone_hash'),('auth_session','refresh_token_hash'),"
                       "('platform_auth_session','refresh_token_hash'),('sms_code','phone_hash'),('sms_code','code_hash'),"
                       "('activation_code','code_hash'),('tenant_application','contact_phone_hash'),('tenant_application','contact_email_hash'))")
    hmac_constraints = sql("SELECT count(*) FROM pg_constraint WHERE contype='c' AND "
                           "conrelid IN ('account'::regclass,'auth_session'::regclass,'platform_auth_session'::regclass,"
                           "'sms_code'::regclass,'activation_code'::regclass,'tenant_application'::regclass) "
                           "AND pg_get_constraintdef(oid) LIKE '%octet_length%hash%32%'")
    require(hmac_columns == "8" and hmac_constraints == "8",
            f"persisted HMAC digests must use 32-byte BYTEA columns with exact-length checks: columns={hmac_columns}, checks={hmac_constraints}")
    deployment_tenant = sql("SELECT id FROM tenant ORDER BY id LIMIT 1")
    require(deployment_tenant.isdecimal(), "database model verification requires at least one tenant")
    require(sql(f"UPDATE tenant SET deploy_mode = deploy_mode WHERE id = {deployment_tenant}") == "UPDATE 1",
            "tenant deployment mode may be rewritten only to the existing immutable value")
    sql(f"UPDATE tenant SET deploy_mode = CASE WHEN deploy_mode = 1 THEN 2 ELSE 1 END WHERE id = {deployment_tenant}",
        error="tenant deployment mode is immutable")
    require(sql("SELECT count(*) FROM pg_trigger WHERE tgrelid = 'tenant'::regclass "
                "AND tgname = 'tenant_deploy_mode_immutable' AND NOT tgisinternal") == "1",
            "tenant deployment mode changes must be rejected by the authoritative database schema")
    provision_key = sql("SELECT string_agg(a.attname, ',' ORDER BY key.ordinality) "
                        "FROM pg_constraint con "
                        "JOIN LATERAL unnest(con.conkey) WITH ORDINALITY AS key(attnum, ordinality) ON true "
                        "JOIN pg_attribute a ON a.attrelid=con.conrelid AND a.attnum=key.attnum "
                        "WHERE con.conrelid='tenant_provision_outbox'::regclass AND con.contype='p'")
    require(provision_key == "tenant_id" and
            sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                "AND table_name='tenant_provision_outbox' AND column_name IN ('id','deploy_mode','provisioned_at')") == "0" and
            sql("SELECT count(*) FROM pg_constraint WHERE conrelid='tenant_provision_outbox'::regclass "
                "AND contype='u' AND pg_get_constraintdef(oid)='UNIQUE (tenant_id)'") == "0",
            f"single tenant provisioning event must use tenant_id as its only identity and created_at as event time: {provision_key}")
    sso_primary_key = sql("SELECT string_agg(a.attname, ',' ORDER BY key.ordinality) "
                         "FROM pg_constraint con "
                         "JOIN LATERAL unnest(con.conkey) WITH ORDINALITY AS key(attnum, ordinality) ON true "
                         "JOIN pg_attribute a ON a.attrelid=con.conrelid AND a.attnum=key.attnum "
                         "WHERE con.conrelid='sso_config'::regclass AND con.contype='p'")
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' "
                "AND table_name='sso_config' AND column_name='id'") == "0" and
            sso_primary_key == "tenant_id,type" and
            sql("SELECT count(*) FROM pg_constraint WHERE conrelid='sso_config'::regclass "
                "AND contype='u' AND pg_get_constraintdef(oid)='UNIQUE (tenant_id, type)'") == "0",
            f"SSO configuration identity must be its natural tenant/type key without a surrogate id or duplicate unique key: {sso_primary_key}")
    require(sql("SELECT count(*) FROM pg_constraint WHERE conrelid='sso_config'::regclass "
                "AND contype='c' AND pg_get_constraintdef(oid) LIKE '%type%1%2%'") == "1" and
            sql("SELECT count(*) FROM pg_constraint WHERE conrelid='sso_config'::regclass "
                "AND contype='c' AND pg_get_constraintdef(oid) LIKE '%match_field%1%2%'") == "1",
            "SSO protocol and matching modes must reject unsupported enum values at the database boundary")
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND column_name='shared_account_ids' "
                "AND table_name IN ('sandbox','sim_session')") == "0",
            "shared-account arrays must not return to sandbox or simulation session rows")
    application_contact_schema = sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND table_name='tenant_application' "
                                     "AND ((column_name IN ('contact_phone','contact_email')) OR "
                                     "(column_name IN ('contact_phone_enc','contact_phone_hash','contact_email_enc','contact_email_hash'))) ")
    require(application_contact_schema == "4", "applications must store encrypted contact channels and HMAC lookup values only")
    application_indexes = sql("SELECT count(*) FROM pg_indexes WHERE schemaname='public' "
                              "AND ((indexname='uq_tenant_application_pending_phone' AND indexdef LIKE '%contact_phone_hash%') "
                              "OR (indexname='uq_tenant_application_pending_email' AND indexdef LIKE '%contact_email_hash%'))")
    require(application_indexes == "2", "pending application uniqueness must use contact HMAC indexes")
    require(sql("SELECT count(*) FROM information_schema.columns WHERE table_schema='public' AND table_name='semester' "
                "AND column_name='date_range' AND udt_name='daterange'") == "1",
            "semester endpoints must be consolidated into one native date range")
    require(sql("SELECT count(*) FROM pg_constraint WHERE conrelid='semester'::regclass "
                "AND conname='ex_semester_tenant_date_range' AND contype='x'") == "1" and
            sql("SELECT count(*) FROM pg_extension WHERE extname='btree_gist'") == "1",
            "semester overlap must be enforced by a tenant-scoped GiST exclusion constraint")
    adjacent_periods = sql(f"""
BEGIN;
INSERT INTO semester (id, tenant_id, name, date_range) VALUES
 (980000000000000001, {SCHOOL_ID}, 'acceptance-period-a', daterange('2025-01-01'::date, '2025-06-30'::date, '[]')),
 (980000000000000002, {SCHOOL_ID}, 'acceptance-period-b', daterange('2025-07-01'::date, '2025-12-31'::date, '[]'));
SELECT lower(date_range)::text || '|' || (upper(date_range) - 1)::text FROM semester
 WHERE id = 980000000000000001;
ROLLBACK;
""")
    require("2025-01-01|2025-06-30" in adjacent_periods.splitlines(),
            f"inclusive adjacent semester dates must round-trip through canonical daterange values: {adjacent_periods!r}")
    for row_id, name, value in (
        (980000000000000007, "acceptance-empty-range", "'empty'::daterange"),
        (980000000000000008, "acceptance-unbounded-range", "daterange('2030-01-01'::date, NULL, '[)')"),
        (980000000000000009, "acceptance-infinite-range", "daterange('infinity'::date, 'infinity'::date, '[]')"),
    ):
        sql(f"INSERT INTO semester (id, tenant_id, name, date_range) VALUES ({row_id}, {SCHOOL_ID}, '{name}', {value})",
            error="chk_semester_date_range_finite")
    sql(f"""
BEGIN;
INSERT INTO semester (id, tenant_id, name, date_range) VALUES
 (980000000000000003, {SCHOOL_ID}, 'acceptance-overlap-a', daterange('2025-01-01'::date, '2025-06-30'::date, '[]')),
 (980000000000000004, {SCHOOL_ID}, 'acceptance-overlap-b', daterange('2025-06-30'::date, '2025-12-31'::date, '[]'));
""", error="ex_semester_tenant_date_range")
    if mode == "saas":
        other_tenant = int(sql(f"SELECT id FROM tenant WHERE code = '{ISOLATION_CODE}'"))
        cross_tenant_periods = sql(f"""
BEGIN;
INSERT INTO semester (id, tenant_id, name, date_range) VALUES
 (980000000000000005, {SCHOOL_ID}, 'acceptance-cross-tenant-a', daterange('2025-01-01'::date, '2025-12-31'::date, '[]')),
 (980000000000000006, {other_tenant}, 'acceptance-cross-tenant-b', daterange('2025-01-01'::date, '2025-12-31'::date, '[]'));
SELECT count(*) FROM semester WHERE id IN (980000000000000005, 980000000000000006);
ROLLBACK;
""")
        require("2" in cross_tenant_periods.splitlines(),
                "overlapping academic periods in separate tenants must remain independent")
    print(f"{mode}: semester date ranges, inclusive boundaries, tenant-scoped no-overlap and overlap rejection passed", flush=True)
    require(sql("SELECT count(*) FROM pg_constraint WHERE conrelid='tenant_application'::regclass "
                "AND conname='tenant_application_review_state_check' AND contype='c'") == "1",
            "application review-state relationships must be enforced by a database check")
    access_keys = sql("SELECT c.relname || ':' || string_agg(a.attname, ',' ORDER BY key_column.ordinality) "
                      "FROM pg_constraint con JOIN pg_class c ON c.oid=con.conrelid "
                      "JOIN pg_namespace n ON n.oid=c.relnamespace "
                      "JOIN unnest(con.conkey) WITH ORDINALITY key_column(attnum, ordinality) ON true "
                      "JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum=key_column.attnum "
                      "WHERE n.nspname='public' AND con.contype='p' AND c.relname IN "
                      "('sandbox_access_grant','sim_session_access_grant') "
                      "GROUP BY c.relname ORDER BY c.relname")
    require(access_keys.splitlines() == [
        "sandbox_access_grant:tenant_id,sandbox_id,account_id",
        "sim_session_access_grant:tenant_id,session_id,account_id",
    ], f"access relations must use their tenant-scoped natural primary keys: {access_keys}")
    access_foreign_keys = sql("SELECT c.relname || ':' || referenced.relname || ':' || "
                              "string_agg(local_column.attname, ',' ORDER BY local_key.ordinality) || ':' || "
                              "string_agg(referenced_column.attname, ',' ORDER BY local_key.ordinality) "
                              "FROM pg_constraint con JOIN pg_class c ON c.oid=con.conrelid "
                              "JOIN pg_class referenced ON referenced.oid=con.confrelid "
                              "JOIN pg_namespace n ON n.oid=c.relnamespace "
                              "JOIN unnest(con.conkey) WITH ORDINALITY local_key(attnum, ordinality) ON true "
                              "JOIN unnest(con.confkey) WITH ORDINALITY referenced_key(attnum, ordinality) "
                              "ON referenced_key.ordinality=local_key.ordinality "
                              "JOIN pg_attribute local_column ON local_column.attrelid=c.oid AND local_column.attnum=local_key.attnum "
                              "JOIN pg_attribute referenced_column ON referenced_column.attrelid=referenced.oid "
                              "AND referenced_column.attnum=referenced_key.attnum "
                              "WHERE n.nspname='public' AND con.contype='f' AND array_length(con.conkey,1)=2 "
                              "AND c.relname IN ('sandbox_access_grant','sim_session_access_grant') "
                              "GROUP BY c.relname, referenced.relname, con.oid ORDER BY c.relname, referenced.relname")
    require(access_foreign_keys.splitlines() == [
        "sandbox_access_grant:account:tenant_id,account_id:tenant_id,id",
        "sandbox_access_grant:sandbox:tenant_id,sandbox_id:tenant_id,id",
        "sim_session_access_grant:account:tenant_id,account_id:tenant_id,id",
        "sim_session_access_grant:sim_session:tenant_id,session_id:tenant_id,id",
    ], f"access relations must enforce tenant-scoped account and parent references: {access_foreign_keys}")
    access_security = sql("SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace "
                          "WHERE n.nspname='public' AND c.relname IN ('sandbox_access_grant','sim_session_access_grant') "
                          "AND c.relrowsecurity")
    access_policies = sql("SELECT count(*) FROM pg_policies WHERE schemaname='public' "
                          "AND tablename IN ('sandbox_access_grant','sim_session_access_grant')")
    require(access_security == "2" and access_policies == "2",
            "both access relations must enforce tenant RLS")
    for index, expected_columns in (
        ("idx_sandbox_access_grant_account", "(tenant_id, account_id, sandbox_id)"),
        ("idx_sim_session_access_grant_account", "(tenant_id, account_id, session_id)"),
    ):
        definition = sql(f"SELECT indexdef FROM pg_indexes WHERE schemaname='public' AND indexname='{index}'")
        require(expected_columns in definition,
                f"{index} must support reverse account lookup, got {definition!r}")
    primary_keys = sql("SELECT c.relname || ':' || string_agg(a.attname, ',' ORDER BY key_column.ordinality) "
                        "FROM pg_constraint con JOIN pg_class c ON c.oid=con.conrelid "
                        "JOIN pg_namespace n ON n.oid=c.relnamespace "
                        "JOIN unnest(con.conkey) WITH ORDINALITY key_column(attnum, ordinality) ON true "
                        "JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum=key_column.attnum "
                        "WHERE n.nspname='public' AND con.contype='p' AND c.relname IN "
                        "('sim_action_log','paper_item','group_member','team_member','battle_rating',"
                        "'sandbox_access_grant','sim_session_access_grant','sim_share') "
                        "GROUP BY c.relname ORDER BY c.relname")
    require(primary_keys.splitlines() == [
        "battle_rating:tenant_id,contest_id,team_id",
        "group_member:tenant_id,group_id,student_id",
        "paper_item:tenant_id,paper_id,seq",
        "sandbox_access_grant:tenant_id,sandbox_id,account_id",
        "sim_action_log:tenant_id,session_id,seq",
        "sim_session_access_grant:tenant_id,session_id,account_id",
        "sim_share:code",
        "team_member:tenant_id,team_id,member_tenant_id,account_id",
    ], f"relationship tables must use their natural composite primary keys: {primary_keys}")
    judge_outbox_primary_key = sql("SELECT pg_get_constraintdef(oid) FROM pg_constraint "
                                   "WHERE conrelid='submission_judge_outbox'::regclass AND contype='p'")
    require(judge_outbox_primary_key == "PRIMARY KEY (tenant_id, submission_id, assignment_item_seq)",
            f"judge outbox must identify one native submission item: {judge_outbox_primary_key}")
    grade_lock_key = sql("SELECT c.relname || ':' || string_agg(a.attname, ',' ORDER BY key_column.ordinality) "
                         "FROM pg_constraint con JOIN pg_class c ON c.oid=con.conrelid "
                         "JOIN pg_namespace n ON n.oid=c.relnamespace "
                         "JOIN unnest(con.conkey) WITH ORDINALITY key_column(attnum, ordinality) ON true "
                         "JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum=key_column.attnum "
                         "WHERE n.nspname='public' AND con.contype='p' AND c.relname='grade_lock_outbox' "
                         "GROUP BY c.relname")
    require(grade_lock_key == "grade_lock_outbox:revision",
            f"the database-generated causal revision must be the grade outbox identity: {grade_lock_key}")
    grade_lock_identity = sql("SELECT is_identity FROM information_schema.columns "
                              "WHERE table_schema='public' AND table_name='grade_lock_outbox' AND column_name='revision'")
    require(grade_lock_identity == "YES", "grade lock revisions must be assigned by PostgreSQL")
    teaching_grade_event_key = sql("SELECT c.relname || ':' || string_agg(a.attname, ',' ORDER BY key_column.ordinality) "
                                   "FROM pg_constraint con JOIN pg_class c ON c.oid=con.conrelid "
                                   "JOIN pg_namespace n ON n.oid=c.relnamespace "
                                   "JOIN unnest(con.conkey) WITH ORDINALITY key_column(attnum, ordinality) ON true "
                                   "JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum=key_column.attnum "
                                   "WHERE n.nspname='public' AND con.contype='p' AND c.relname='teaching_grade_event_outbox' "
                                   "GROUP BY c.relname")
    require(teaching_grade_event_key == "teaching_grade_event_outbox:revision",
            f"the database-generated teaching event revision must be the outbox identity: {teaching_grade_event_key}")
    teaching_grade_event_identity = sql("SELECT is_identity FROM information_schema.columns "
                                        "WHERE table_schema='public' AND table_name='teaching_grade_event_outbox' AND column_name='revision'")
    require(teaching_grade_event_identity == "YES", "teaching grade event revisions must be assigned by PostgreSQL")
    redundant_tenant_keys = sql("SELECT count(*) FROM pg_constraint con "
                                "JOIN pg_class c ON c.oid=con.conrelid "
                                "JOIN pg_namespace n ON n.oid=c.relnamespace "
                                "WHERE n.nspname='public' AND con.contype='u' "
                                "AND c.relname = ANY(ARRAY['submission_judge_outbox','announcement','checkpoint_result',"
                                "'experiment_report','vuln_source','vuln_problem','cheat_record','solve_submission',"
                                "'battle_match','contest_access_grant']) "
                                "AND (SELECT array_agg(a.attname::text ORDER BY key_column.ordinality) "
                                "FROM unnest(con.conkey) WITH ORDINALITY key_column(attnum, ordinality) "
                                "JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum=key_column.attnum) "
                                "= ARRAY['tenant_id','id']::text[]")
    require(redundant_tenant_keys == "0",
            "globally unique IDs must not carry unused tenant/id unique constraints")
    redundant_prefix_indexes = sql("SELECT count(*) FROM pg_indexes WHERE schemaname='public' "
                                   "AND indexname = ANY(ARRAY['idx_submission_assignment_student',"
                                   "'idx_checkpoint_result_instance','idx_contest_problem_contest','idx_team_contest'])")
    require(redundant_prefix_indexes == "0",
            "standalone indexes duplicated by existing unique-index prefixes must not return")
    student = sql(f"SELECT id FROM account WHERE tenant_id={SCHOOL_ID} AND base_identity=1 ORDER BY id LIMIT 1")
    department = sql(f"SELECT id FROM organization_unit WHERE tenant_id={SCHOOL_ID} AND kind=1 AND is_deleted = false ORDER BY id LIMIT 1")
    major = sql(f"SELECT id FROM organization_unit WHERE tenant_id={SCHOOL_ID} AND kind=2 AND is_deleted = false ORDER BY id LIMIT 1")
    class_unit = sql(f"SELECT id FROM organization_unit WHERE tenant_id={SCHOOL_ID} AND kind=3 AND is_deleted = false ORDER BY id LIMIT 1")
    checks = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
DO $$ BEGIN
    BEGIN
        UPDATE account SET is_school_admin=true WHERE id={student};
        RAISE EXCEPTION 'student received school administration privileges';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
    BEGIN
        UPDATE account SET no=NULL WHERE id={student};
        RAISE EXCEPTION 'incomplete organization details accepted';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
    BEGIN
        UPDATE account SET org_unit_id=9223000000000060000 WHERE id={student};
        RAISE EXCEPTION 'invalid tenant organization accepted';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
    BEGIN
        UPDATE account SET org_unit_id={department} WHERE id={student};
        RAISE EXCEPTION 'student attached to a department instead of a class';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
    BEGIN
        UPDATE organization_unit SET parent_id={class_unit} WHERE id={major};
        RAISE EXCEPTION 'major attached below a class instead of a department';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
END $$;
ROLLBACK;
""")
    require("DO" in checks.splitlines(), "account identity and organization constraints were not exercised")

    sandbox_id = sql(f"SELECT id FROM sandbox WHERE tenant_id={SCHOOL_ID} "
                     "AND id=910000000000001021")
    owner_id = sql(f"SELECT owner_account_id FROM sandbox WHERE tenant_id={SCHOOL_ID} "
                   f"AND id={sandbox_id}")
    session_id = sql(f"SELECT id FROM sim_session WHERE tenant_id={SCHOOL_ID} "
                     f"AND owner_account_id={owner_id} ORDER BY id LIMIT 1")
    other_tenant_account = sql(f"SELECT id FROM account WHERE tenant_id<>{SCHOOL_ID} "
                               "ORDER BY tenant_id,id LIMIT 1")
    require(sql(f"SELECT (SELECT count(*) FROM sandbox_access_grant WHERE tenant_id={SCHOOL_ID} "
                f"AND sandbox_id={sandbox_id} AND account_id<>{owner_id}), "
                f"(SELECT count(*) FROM sim_session_access_grant WHERE tenant_id={SCHOOL_ID} "
                f"AND session_id={session_id} AND account_id<>{owner_id})") == "1|1",
            "acceptance seeds must persist shared access as normalized grant rows")
    if other_tenant_account:
        grant_fk_checks = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
DO $$ BEGIN
    BEGIN
        INSERT INTO sandbox_access_grant (tenant_id, sandbox_id, account_id)
        VALUES ({SCHOOL_ID}, {sandbox_id}, {other_tenant_account});
        RAISE EXCEPTION 'cross-tenant sandbox account grant accepted';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
    BEGIN
        INSERT INTO sim_session_access_grant (tenant_id, session_id, account_id)
        VALUES ({SCHOOL_ID}, {session_id}, {other_tenant_account});
        RAISE EXCEPTION 'cross-tenant simulation account grant accepted';
    EXCEPTION WHEN foreign_key_violation THEN NULL;
    END;
END $$;
ROLLBACK;
""")
        require("DO" in grant_fk_checks.splitlines(),
                "database foreign keys must reject cross-tenant sandbox and simulation grants")
    else:
        require(mode == "school", "SaaS acceptance must seed a second tenant to test cross-tenant foreign keys")
        print(f"{mode}: cross-tenant account fixture is absent; SaaS acceptance exercises the cross-tenant FK rejection", flush=True)

    shared_account_id = sql(f"SELECT account_id FROM sim_session_access_grant WHERE tenant_id={SCHOOL_ID} "
                            f"AND session_id={session_id} AND account_id<>{owner_id} ORDER BY account_id LIMIT 1")
    session_source_ref = sql(f"SELECT source_ref FROM sim_session WHERE tenant_id={SCHOOL_ID} AND id={session_id}")
    revoke_query = sqlc_query("sim", "RevokeSimSharedAccount")
    for name, value in (("tenant_id", str(SCHOOL_ID)),
                        ("source_refs", f"ARRAY['{session_source_ref}']::varchar[]"),
                        ("account_id", str(shared_account_id))):
        revoke_query = revoke_query.replace(f"sqlc.arg({name})", value)
    revoked = sql(f"BEGIN; SET LOCAL app.tenant_id='{SCHOOL_ID}'; {revoke_query}; ROLLBACK",
                  application=True).splitlines()
    require(session_id in revoked and
            sql(f"SELECT count(*) FROM sim_session_access_grant WHERE tenant_id={SCHOOL_ID} "
                f"AND session_id={session_id} AND account_id={shared_account_id}") == "1",
            f"{mode}: shared simulation revocation must return the changed session and roll back atomically")

    items = sql(f"SELECT id FROM content_item WHERE tenant_id={SCHOOL_ID} AND status=2 "
                "ORDER BY id LIMIT 2").splitlines()
    require(len(items) == 2, "published content is required for reference acceptance")

    def replace_refs(item_ids):
        query = sqlc_query("content", "ReplaceContentUsageRefs")
        for name, value in (("tenant_id", SCHOOL_ID), ("source_scope", "'ci.model'"),
                            ("source_ref", "'ci:model:refs'"), ("item_ids", "ARRAY[" + ",".join(item_ids) + "]::bigint[]")):
            query = query.replace(f"sqlc.arg({name})", value)
        return query

    relation = f"tenant_id={SCHOOL_ID} AND source_scope='ci.model' AND source_ref='ci:model:refs'"
    read = sqlc_query("content", "GetContentItemWithBodyByID").removesuffix(";")
    read = read.replace("$1", SCHOOL_ID).replace("$2", items[0])
    batch = sqlc_query("content", "LockPublishedContentItemsForUsage")
    batch = batch.replace("sqlc.arg(tenant_id)", SCHOOL_ID)
    batch = batch.replace("sqlc.arg(codes)", f"ARRAY(SELECT code FROM content_item WHERE id IN ({','.join(items)}) ORDER BY id)")
    batch = batch.replace("sqlc.arg(versions)", f"ARRAY(SELECT version FROM content_item WHERE id IN ({','.join(items)}) ORDER BY id)")
    output = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
{batch}
CREATE TEMP TABLE original_content_count AS SELECT usage_count FROM ({read}) visible;
{replace_refs(items)}
SELECT 'refs:created|' || count(*) FROM content_usage_ref WHERE {relation};
CREATE TEMP TABLE original_content_links AS SELECT item_id, ctid::text AS position FROM content_usage_ref WHERE {relation};
{replace_refs(items)}
SELECT 'refs:retained|' || count(*) FROM content_usage_ref r
JOIN original_content_links old ON old.item_id=r.item_id AND old.position=r.ctid::text WHERE {relation};
SELECT 'refs:count|' || (current.usage_count=original.usage_count+1) FROM ({read}) current, original_content_count original;
{replace_refs(items[:1])}
SELECT 'refs:removed|' || count(*) FROM content_usage_ref WHERE {relation};
{replace_refs([])}
SELECT 'refs:cleared|' || count(*) FROM content_usage_ref WHERE {relation};
SELECT 'refs:restored|' || (current.usage_count=original.usage_count) FROM ({read}) current, original_content_count original;
ROLLBACK;
""").splitlines()
    require({"refs:created|2", "refs:retained|2", "refs:count|true", "refs:removed|1", "refs:cleared|0", "refs:restored|true"} <= set(output),
            "reference replacement must preserve existing rows and derive counts from current relations")

    exact = sqlc_query("judge", "FindExactFingerprints").removesuffix(";")
    exact = exact.replace("$1", SCHOOL_ID).replace("$2", "'ci.model:problem'").replace("$3", "decode(repeat('cd',32),'hex')")
    similar = sqlc_query("judge", "ListFingerprintsForProblem").removesuffix(";")
    similar = similar.replace("$1", SCHOOL_ID).replace("$2", "'ci.model:problem'").replace("$3", "''")
    similar = similar.replace("sqlc.arg(source_refs)", "ARRAY['ci:model:features:1','ci:model:features:3']")
    normal_task = sqlc_query("judge", "GetJudgeTask").removesuffix(";")
    normal_task = normal_task.replace("$1", SCHOOL_ID).replace("$2", "9223000000000070001")
    features = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
INSERT INTO judge_task (id,tenant_id,judger_id,source_ref,source_owner_id,source_course_id,source_scope,
                        submitter_tenant_id,submitter_id,problem_ref,code_storage_key,code_hash,sim_vector,status)
SELECT 9223000000000070000+n,t.tenant_id,t.judger_id,'ci:model:features:'||n,t.source_owner_id,
       t.source_course_id,t.source_scope,t.submitter_tenant_id,t.submitter_id,'ci.model:problem',
       'ci:model:archive:'||n,decode(repeat('cd',32),'hex'),CASE WHEN n=3 THEN NULL ELSE '{{"token":2}}'::jsonb END,1
FROM (SELECT * FROM judge_task WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1) t
CROSS JOIN generate_series(1,3) n;
SELECT 'features:exact|' || count(*) FROM ({exact}) matches;
SELECT 'features:authorized|' || count(*) FROM ({similar}) matches;
SELECT 'features:private|' || (NOT (to_jsonb(visible) ? 'sim_vector')) FROM ({normal_task}) visible;
DO $$ BEGIN
    BEGIN
        UPDATE judge_task SET sim_vector='[]'::jsonb WHERE id=9223000000000070001;
        RAISE EXCEPTION 'invalid code features accepted';
    EXCEPTION WHEN check_violation THEN NULL;
    END;
END $$;
ROLLBACK;
""").splitlines()
    require({"features:exact|2", "features:authorized|1", "features:private|true"} <= set(features),
            "code features must stay out of normal task reads and filter candidates by authorized source")
    verify_import_and_contest_storage(sql, mode)
    verify_contest_access_grants(sql, mode)
    verify_export_queue(sql, mode)
    print(f"{mode}: account constraints, minimal storage, batched content locking and reference counts passed", flush=True)
    print(f"{mode}: task-owned code features, exact matching and authorized similarity candidates passed", flush=True)


def verify_database_query_plans(sql, mode):
    first = 9223000000000100000
    receiver = 9223000000000200000
    unread = sqlc_query("notify", "CountUnreadNotifications").replace("$1", str(receiver))
    inbox = sqlc_query("notify", "ListNotifications").replace("$1", str(receiver))
    for name, value in (("type", "''"), ("page_limit", "50"), ("page_offset", "0")):
        inbox = inbox.replace(f"sqlc.arg({name})", value)
    inbox = inbox.replace("sqlc.narg(is_read)", "NULL")
    task = sql(f"SELECT id FROM judge_task WHERE tenant_id={SCHOOL_ID} ORDER BY id LIMIT 1")
    latest = sqlc_query("judge", "GetJudgeTaskWithResult")
    latest = latest.replace("$1", SCHOOL_ID).replace("$2", task)
    output = sql(f"""
BEGIN;
INSERT INTO account (id, tenant_id, phone_enc, phone_hash, name, base_identity, status)
SELECT {receiver}+n, {SCHOOL_ID}, decode('00', 'hex'),
       decode(md5('ci-plan-'||n)::text || md5('ci-plan-suffix-'||n)::text, 'hex'), 'CI query plan', 1, 2
FROM generate_series(0,999) n;
INSERT INTO notification (id,tenant_id,receiver_id,type,title,content,source_ref,is_read,created_at)
SELECT {first}+n, {SCHOOL_ID}, {receiver}+(n%1000), 'ci.plan', 'query plan', repeat('x',100),
       'ci:plan:'||n, n%10<>0, now()-n*interval '1 second'
FROM generate_series(1,100000) n;
ANALYZE notification;
INSERT INTO judge_result (task_id,tenant_id,version,passed,score,max_score,details,replay_trace,
                          judge_sandbox_id,judged_at,is_rejudge)
SELECT {task},{SCHOOL_ID},100000+n,true,100,100,'[]',
       '{{"actions":[]}}',NULL,now(),true FROM generate_series(1,20000) n;
ANALYZE judge_result;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) {unread}
EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) {inbox}
EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) {latest}
ROLLBACK;
""")
    plans = []
    decoder = json.JSONDecoder()
    rest = output
    while "[\n" in rest:
        plan, end = decoder.raw_decode(rest[rest.index("[\n"):])
        plans.append(plan[0])
        rest = rest[rest.index("[\n") + end:]
    require(len(plans) == 3, "production inbox and latest judge result query plans must be inspected")
    for label, plan, index in zip(("unread", "inbox"), plans[:2], ("idx_notification_unread", "idx_notification_inbox"), strict=True):
        require(index in json.dumps(plan), f"{label}: representative query did not use its intended index")
        print(f"{mode}: 100000 notification rows, {label}, {index}, "
              f"execution={plan['Execution Time']}ms, rows={plan['Plan']['Actual Rows']}", flush=True)
    latest_plan = json.dumps(plans[2])
    require("judge_result_pkey" in latest_plan and '"Scan Direction": "Backward"' in latest_plan,
            "latest result must reuse the composite primary key with a backward scan")
    print(f"{mode}: 20000 judge results, unique index backward scan, execution={plans[2]['Execution Time']}ms", flush=True)


def verify_material_gc(cron, sql, sql_connection, cfg, host_env):
    from hashlib import sha256

    bucket = cfg["OBJECT_STORAGE_BUCKET_ATTACHMENT"]
    prefix = SCHOOL_ID + "/sandbox/public-material/"
    shared = prefix + sha256(b"shared").hexdigest() + "/archive.tar"
    orphan = prefix + sha256(b"orphan").hexdigest() + "/archive.zip"
    staged = orphan.replace("/public-material/", "/public-material-upload/")
    other = orphan.replace(SCHOOL_ID + "/", "77/", 1)
    fixture_digest = "sha256:" + sha256(b"fixture-gc").hexdigest()
    def object_request(key, *options):
        endpoint = cfg['OBJECT_STORAGE_ENDPOINT'] + "/" + bucket + "/" + key
        try:
            return run("curl", "-qsS", "--max-time", "10", "--aws-sigv4",
                       f"aws:amz:{cfg['OBJECT_STORAGE_REGION']}:s3", "--user",
                       f"{cfg['OBJECT_STORAGE_ACCESS_KEY']}:{cfg['OBJECT_STORAGE_SECRET_KEY']}", *options,
                       endpoint, env=host_env)
        except RuntimeError as error:
            health = subprocess.run(["curl", "-qfsS", "--max-time", "2",
                                     cfg['OBJECT_STORAGE_ENDPOINT'] + "/health/ready"],
                                    env=host_env, capture_output=True, timeout=3, encoding="utf-8",
                                    errors="replace")
            raise RuntimeError(f"{error}\nRustFS health probe exit={health.returncode}, "
                               f"body={health.stdout.strip()!r}, error={health.stderr.strip()!r}") from error

    def collect(*flags, error=None):
        run(cron, "-task", "material-gc", "-tenant-id", SCHOOL_ID, *flags, env={**host_env, **cfg}, error=error)

    for key, body in ((shared, "shared"), (orphan, "orphan"), (staged, "orphan"), (other, "orphan")):
        object_request(key, "-f", "-X", "PUT", "--data-binary", body)
    uri = f"s3://{bucket}/{shared}"
    freeze = (f"INSERT INTO sandbox_composition(composition_digest,snapshot) VALUES ('{fixture_digest}', "
              f"jsonb_build_object('spec',jsonb_build_array('{uri}'::text)))")
    sql(f"BEGIN; {freeze}; ROLLBACK")
    sql(f"INSERT INTO content_item(id,tenant_id,code,version,type,title,difficulty,author_id,author_type,visibility,status,version_hash,body) "
        f"SELECT 12001,tenant_id,'gc-draft','1',type,title,difficulty,author_id,author_type,visibility,1,version_hash, "
        f"jsonb_build_object('asset','{uri}'::text) FROM content_item WHERE tenant_id={SCHOOL_ID} LIMIT 1")
    require(sql("SELECT count(*) FROM content_item WHERE id=12001") == '1', 'fixture draft required')
    collect()
    collect('-apply', error='CONNECTION LIMIT 0')
    require(object_request(orphan, '-f') == 'orphan', 'preview or refused apply deleted a candidate')
    dbname = cfg['PG_DATABASE']
    sql(f'ALTER DATABASE {dbname} CONNECTION LIMIT 0', database='postgres')
    try:
        command, env = sql_connection()
        with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                              text=True, env=env) as peer:
            try:
                peer.stdin.write('BEGIN; SELECT 1;\n')
                peer.stdin.flush()
                require(peer.stdout.readline().strip() == 'BEGIN', 'peer transaction failed')
                require(peer.stdout.readline().strip() == '1', 'concurrent connection failed')
                collect('-apply', error='其他连接')
            finally:
                peer.communicate(timeout=10)
        collect('-apply')
        require(object_request(orphan, '-o', os.devnull, '-w', '%{http_code}') == '404', 'unregistered object retained')
        require(object_request(shared, '-f') == 'shared', 'shared owner lost its object')
        sql(freeze)
        sql(sqlc_query("content", "DeleteDraftContentItem").replace("$1", SCHOOL_ID).replace("$2", "12001"))
        require(sql("SELECT count(*) FROM content_item WHERE id=12001") == "0", "unreferenced draft must be physically deleted")
        collect('-apply')
        require(object_request(shared, '-f') == 'shared', 'frozen snapshot lost material after draft deletion')
        sql(f"DELETE FROM sandbox_composition WHERE composition_digest='{fixture_digest}'")
        collect('-apply')
        collect('-apply')
        require(object_request(shared, '-o', os.devnull, '-w', '%{http_code}') == '404', 'last owner removal did not release object')
        require(all(object_request(key, '-f') == 'orphan' for key in (staged, other)), 'stage or other school changed')
        object_request(shared, '-f', '-X', 'PUT', '--data-binary', 'shared')
        sql(freeze)
        collect('-apply')
        require(object_request(shared, '-f') == 'shared', 'same digest could not be adopted again')
    finally:
        sql(f'ALTER DATABASE {dbname} CONNECTION LIMIT -1', database='postgres')
    print(f"{cfg['DEPLOY_MODE']}: public material maintenance, sharing, last owner, isolation and retry passed", flush=True)



def start_clamav(args, clean, host_env):
    docker_host = "npipe:////./pipe/dockerDesktopLinuxEngine" if os.name == "nt" else "unix:///var/run/docker.sock"
    docker = ("docker", "--host", docker_host)
    image = args.clamav_image
    port = unused_port()
    created = run(*docker, "create", "--pull=never", "--cap-drop=ALL", "--security-opt=no-new-privileges",
                  "--memory=2g", "--cpus=1", "--volume", "/var/lib/clamav",
                  "-p", f"127.0.0.1:{port}:3310", image, env=host_env, timeout=300)
    clean.callback(run, *docker, "rm", "--force", "--volumes", created, env=host_env, timeout=300)
    evidence = args.evidence_dir / "clamav.log"

    def logs():
        def collect(label, command):
            try:
                result = subprocess.run(command, env=host_env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                        text=True, encoding="utf-8", errors="replace", timeout=15)
            except (OSError, subprocess.SubprocessError) as error:
                return f"[{label} unavailable: {error}]"
            return result.stdout if result.returncode == 0 else f"[{label} exit {result.returncode}] {result.stdout}"

        return collect("docker logs", [*docker, "logs", created]) + "\n" + collect(
            "clamd log", [*docker, "exec", created, "cat", "/var/log/clamav/clamd.log"])

    clean.callback(lambda: evidence.write_text(logs(), encoding="utf-8"))
    run(*docker, "start", created, env=host_env, timeout=300)
    print(f"ClamAV dependency {image}, container {created}; waiting for the native clamd PING", flush=True)
    started = time.monotonic()
    startup_timeout = 600
    deadline = started + startup_timeout
    next_container_check = started
    last_container_check_error = ""
    while time.monotonic() < deadline:
        try:
            with socket.create_connection(("127.0.0.1", port), timeout=2) as connection:
                connection.sendall(b"zPING\0")
                if connection.recv(1024) == b"PONG\0":
                    break
        except (ConnectionError, OSError):
            pass
        now = time.monotonic()
        if now >= next_container_check:
            try:
                running = run(*docker, "inspect", "--format", "{{.State.Running}}", created,
                              env=host_env, timeout=10)
            except (RuntimeError, subprocess.SubprocessError) as error:
                last_container_check_error = str(error)
            else:
                if running != "true":
                    raise RuntimeError("ClamAV exited during startup: " + logs()[-2000:])
                last_container_check_error = ""
            next_container_check = now + 10
        time.sleep(0.2)
    else:
        detail = logs()[-2000:]
        if last_container_check_error:
            detail += f"\nLast Docker container-state check failed: {last_container_check_error}"
        raise RuntimeError(f"ClamAV did not accept native PING within {startup_timeout}s: " + detail)
    print(f"ClamAV native PING ready after {time.monotonic() - started:.1f}s", flush=True)
    return f"127.0.0.1:{port}"


def verify_clamav_protocol(address):
    target = urlsplit("tcp://" + address)
    require(target.hostname and target.port and not target.path, "ClamAV address must be host:port")
    endpoint = (target.hostname, target.port)
    with socket.create_connection(endpoint, timeout=10) as connection:
        connection.sendall(b"zPING\0")
        require(connection.recv(1024) == b"PONG\0", "ClamAV native PING failed")
    eicar = b"X5O!P%@AP[4\\PZX54(P^)7CC)7}$EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*"
    for data, verdict in ((b"database-import-fixture\n", b" OK\0"), (eicar, b" FOUND\0")):
        with socket.create_connection(endpoint, timeout=10) as connection:
            connection.sendall(b"zINSTREAM\0" + struct.pack("!I", len(data)) + data + b"\0\0\0\0")
            require(connection.recv(4096).endswith(verdict), "ClamAV native clean/infected verdict failed")
    print("ClamAV native PING, clean and EICAR rejection passed; upload scanning remains required", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("migrate", type=lambda p: Path(p).resolve(strict=True), help="locally built migrate binary")
    parser.add_argument("--cron", type=lambda p: Path(p).resolve(strict=True), help="also exercise public material maintenance")
    parser.add_argument("--backup-cron", type=lambda p: Path(p).resolve(strict=True),
                        help="run the current Linux cron binary in PostgreSQL 19 and verify database/object restore")
    server = parser.add_mutually_exclusive_group()
    server.add_argument("--server", type=lambda p: Path(p).resolve(strict=True), help="native backend for M7/M8 business events, M6 scores and real M10 recovery")
    server.add_argument("--server-image", help="local backend candidate image for the same business acceptance (never pulled implicitly)")
    parser.add_argument("--evidence-dir", type=lambda p: Path(p).resolve(), help="business evidence directory; defaults to migrate's directory")
    parser.add_argument("--nats-image", help="local NATS candidate image for business acceptance (never pulled implicitly)")
    parser.add_argument("--redis-image", help="local Redis candidate image for business acceptance (never pulled implicitly)")
    scanner = parser.add_mutually_exclusive_group()
    scanner.add_argument("--clamav-image", help="local ClamAV image for real import/export file scanning (never pulled implicitly)")
    scanner.add_argument("--clamav-address", help="existing native clamd host:port; verify PING and clean/EICAR without managing its lifecycle")
    parser.add_argument("--business-scope", choices=("all", "grade-projection", "experiment-release", "experiment-contest"), default="all",
                        help="run all business acceptance or one focused workflow")
    parser.add_argument("--browser", type=lambda p: Path(p).resolve(strict=True), help="Chrome executable for real business UI acceptance")
    parser.add_argument("--frontend-image", help="local frontend image for --browser")
    parser.add_argument("--release-workspace-image", help="preloaded workspace digest for the live experiment-release browser")
    parser.add_argument("--release-editor-image", help="preloaded code-server digest for the live experiment-release browser")
    parser.add_argument("--release-gas-image", help="preloaded Gas profiler digest for the live experiment-release browser")
    parser.add_argument("--release-runtime-image", help="preloaded Foundry image by digest for experiment-release on Kubernetes")
    parser.add_argument("--kube-context", help="also exercise real sandbox revocation in this isolated Kubernetes context")
    parser.add_argument("--kubeconfig", type=lambda p: Path(p).resolve(strict=True),
                        help="acceptance setup kubeconfig; the backend receives only a derived temporary restricted identity")
    parser.add_argument("--deploy-mode", choices=("school", "saas"), action="append",
                        help="verify only this mode; default verifies both school and SaaS")
    parser.add_argument("--config-only", action="store_true", help="verify rendered Job configuration without starting any dependency")
    parser.add_argument("--openssl", default="openssl", help="OpenSSL executable (default: openssl on PATH)")
    parser.add_argument("--rustfs-bin", type=lambda p: Path(p).resolve(strict=True),
                        help="native RustFS binary, otherwise use the pinned upstream image via local Linux Docker")
    args = parser.parse_args()
    if (args.server or args.server_image) and (not args.nats_image or not args.redis_image):
        parser.error("business acceptance requires --nats-image and --redis-image")
    linked = args.business_scope == "experiment-contest"
    if linked and not (args.browser and args.kube_context):
        parser.error("experiment-contest requires --browser and --kube-context")
    if (args.server or args.server_image) and (args.business_scope == "all" or linked) and not (args.clamav_image or args.clamav_address):
        parser.error("full business acceptance requires --clamav-image or --clamav-address")
    if args.business_scope != "all" and not (args.server or args.server_image):
        parser.error("--business-scope requires --server or --server-image")
    if args.business_scope == "grade-projection" and args.browser:
        parser.error("grade projection does not use a browser")
    if args.browser and (not (args.server or args.server_image) or not args.frontend_image):
        parser.error("--browser requires --server or --server-image and --frontend-image")
    if bool(args.kube_context) != bool(args.kubeconfig):
        parser.error("--kube-context and --kubeconfig must be provided together")
    for name, image in (("runtime", "evm-foundry"), ("workspace", "workspace"), ("gas", "gas-profiler")):
        ref = getattr(args, f"release_{name}_image")
        required = args.business_scope == "experiment-release" and args.kube_context and (name == "runtime" or args.browser)
        if required and not re.fullmatch(rf"[^@\s]+/{image}@sha256:[0-9a-f]{{64}}", ref or ""):
            parser.error(f"experiment-release requires --release-{name}-image with a pinned {image} digest")
        if not required and ref:
            scope = "experiment-release on Kubernetes" + (" with --browser" if name != "runtime" else "")
            parser.error(f"--release-{name}-image requires {scope}")
    if args.release_editor_image and (not args.release_workspace_image or not re.fullmatch(
            r"[^@\s]+/code-server@sha256:[0-9a-f]{64}", args.release_editor_image)):
        parser.error("--release-editor-image requires a pinned code-server digest and --release-workspace-image")
    if args.kube_context and args.business_scope == "grade-projection":
        parser.error("grade projection does not use Kubernetes")
    if args.kube_context and not args.server:
        parser.error("real Kubernetes acceptance requires --server so the process uses the scoped kubeconfig on the host")
    args.evidence_dir = args.evidence_dir or args.migrate.parent
    args.evidence_dir.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="chaimir-bootstrap-") as temp, ExitStack() as clean:
        tmp = Path(temp)
        host_env = {k: v for k, v in os.environ.items() if k.upper() in
                    {"PATH", "PATHEXT", "SYSTEMROOT", "WINDIR", "SYSTEMDRIVE", "TEMP", "TMP"}}
        host_env.update(HOME=temp, USERPROFILE=temp)
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.load_cert_chain(*fixture_tls(args.openssl, tmp, host_env))
        verify_job_config(args.migrate, host_env, tls)
        if args.config_only:
            return
        config = ROOT / "deploy/config/chaimir.env"
        cfg = dict(line.split("=", 1) for line in config.read_text(encoding="utf-8-sig").splitlines()
                   if line.strip() and not line.startswith("#"))
        for key in ("OBJECT_STORAGE_ACCESS_KEY", "OBJECT_STORAGE_SECRET_KEY", "APP_HMAC_KEY"):
            cfg[key] = secrets.token_hex(16)
        for key in ("PG_PRIV_PASSWORD", "PG_PASSWORD"):
            cfg[key] = "Fixture!@:/?#%&'\"\\" + secrets.token_hex(16)
        cfg.update(PG_HOST="127.0.0.1", PG_PRIV_USER="fixture", APP_ENV="test",
                   OBJECT_STORAGE_PING_TIMEOUT_SECONDS="30",
                   BOOTSTRAP_SCHOOL_TENANT_CODE=SCHOOL_CODE, BOOTSTRAP_ADMIN_NAME="bootstrap",
                   BOOTSTRAP_ADMIN_PHONE="13800000001", BOOTSTRAP_ADMIN_PASSWORD="Sq!7" + secrets.token_hex(16),
                   BOOTSTRAP_PLATFORM_ADMIN_USERNAME="bootstrap", BOOTSTRAP_PLATFORM_ADMIN_PASSWORD="Sq!7" + secrets.token_hex(16),
                   APP_ENCRYPTION_KEY=base64.b64encode(secrets.token_bytes(32)).decode("ascii"))
        psql, cfg["PG_PORT"], postgres_image = start_postgres(args, clean, tmp, host_env, cfg["PG_PRIV_PASSWORD"])
        cfg["OBJECT_STORAGE_ENDPOINT"] = start_rustfs(args, clean, tmp, host_env, cfg)
        if (args.server or args.server_image) and (args.business_scope == "all" or linked):
            scanner_address = args.clamav_address or start_clamav(args, clean, host_env)
            verify_clamav_protocol(scanner_address)
            (args.evidence_dir / "clamav-dependency.json").write_text(json.dumps({
                "address": scanner_address, "image": args.clamav_image,
                "lifecycle_owned": not bool(args.clamav_address),
                "native_ping": "PASS", "clean_stream": "PASS", "eicar_rejection": "PASS",
            }, indent=2) + "\n", encoding="utf-8")
            cfg.update(UPLOAD_VIRUS_SCAN_REQUIRED="true", UPLOAD_VIRUS_SCAN_NETWORK="tcp",
                       UPLOAD_VIRUS_SCAN_ADDRESS=scanner_address)
        for mode in args.deploy_mode or ("school", "saas"):
            verify_database(args, host_env, cfg, psql, postgres_image, mode)


if __name__ == "__main__":
    main()
