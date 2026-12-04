"""Exercise the real migrate command against disposable PostgreSQL and S3."""

import argparse
import base64
import json
import os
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
from urllib.parse import quote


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


def run(*command, env, error=None, timeout=90):
    result = subprocess.run(command, env=env, capture_output=True, timeout=timeout,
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
                require(bash, "school overlay rendering requires Bash on PATH")
                command = [bash, (ROOT / "deploy/scripts/render-school.sh").as_posix(), profile.as_posix()]
            render = subprocess.check_output(command, env=host_env, encoding="utf-8")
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
                  PG_SSLMODE="require", PG_APP_MIN_CONNS="1", PG_APP_MAX_CONNS="2")
        print(f"PASS {overlay} initialization Job projection and command guards")


def start_postgres(args, clean, tmp, host_env, password):
    def pg(tool):
        return args.pg_bin / (tool + (".exe" if os.name == "nt" else ""))

    data = tmp / "pg"
    pwfile = tmp / "password"
    pwfile.write_text(password, encoding="ascii")
    run(pg("initdb"), "-D", data, "-U", "fixture", "--pwfile", pwfile,
        "--auth=scram-sha-256", "-E", "UTF8", "--locale=C", env=host_env)
    pwfile.unlink()
    fixture_tls(args.openssl, data, host_env)
    port = str(unused_port())
    def stop():
        if (data / "postmaster.pid").is_file():
            run(pg("pg_ctl"), "-D", data, "-m", "fast", "-w", "stop", env=host_env)

    clean.callback(stop)
    options = f"-h 127.0.0.1 -p {port} -c ssl=on"
    if os.name != "nt":
        options += " -c unix_socket_directories="  # Do not create a socket in the host cluster's directory.
    # On Windows, the detached server can inherit pg_ctl's stdout pipe.
    with (tmp / "pg_ctl.log").open("wb") as log:
        result = subprocess.run([pg("pg_ctl"), "-D", data, "-l", tmp / "pg.log", "-o", options, "-w", "start"],
                                env=host_env, stdout=log, stderr=log, timeout=65)
    if result.returncode != 0:
        details = (tmp / "pg.log").read_text(encoding="utf-8", errors="replace")
        raise RuntimeError(f"PostgreSQL did not start\n{details[-3000:]}")
    return pg("psql"), port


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
        docker = ("docker", "--host", "unix:///var/run/docker.sock")
        dockerfile = ROOT / "images/infra/rustfs/Dockerfile"
        image, = [line.split()[1] for line in dockerfile.read_text().splitlines() if line.startswith("FROM ")]
        require("@sha256:" in image, "RustFS upstream image is not pinned by digest")
        flags = [arg for key in env if key.startswith("RUSTFS_") for arg in ("--env", key)]
        container = run(*docker, "create", "-p", "127.0.0.1::9000", "--env", "RUSTFS_VOLUMES=/data",
                        "--env", "RUSTFS_ADDRESS=:9000", *flags, image, env=env)
        clean.callback(run, *docker, "rm", "--force", "--volumes", container, env=env)
        run(*docker, "start", container, env=env)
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
    VALUES (1, seeded.tenant_id, seeded.account_id, 1, 'ci-original-credential', 1, now() + interval '1 hour');
    BEGIN
        INSERT INTO auth_session (id, tenant_id, account_id, login_id, refresh_token_hash, status, expire_at)
        VALUES (2, seeded.tenant_id, seeded.account_id, 2, 'ci-duplicate-credential', 1, now() + interval '1 hour');
        RAISE EXCEPTION 'a second active credential should fail';
    EXCEPTION WHEN unique_violation THEN NULL;
    END;
END $$;
SAVEPOINT rotation;
UPDATE auth_session SET status = 2 WHERE id = 1;
INSERT INTO auth_session (id, tenant_id, account_id, login_id, refresh_token_hash, status, expire_at)
SELECT 2, tenant_id, account_id, login_id, 'ci-rotated-credential', 1, expire_at FROM auth_session WHERE id = 1;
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


def verify_sandbox_creation_identity(sql):
    sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
DO $$
DECLARE
    seeded sandbox%ROWTYPE;
    profile text;
    fixture_key text;
    next_id bigint := 1;
BEGIN
    SELECT * INTO STRICT seeded FROM sandbox WHERE namespace = 'chaimir-acceptance-sandbox-a';
    FOREACH profile IN ARRAY ARRAY['contest-battle', 'experiment', 'contest-solve',
                                   'vulnerability-prevalidate', 'judge-private'] LOOP
        fixture_key := CASE WHEN profile = 'contest-battle' THEN 'contest:2026:battle:17'
                            ELSE 'ci-create-' || profile END;
        INSERT INTO sandbox (id, tenant_id, namespace, source_ref, scope_ref, composition_digest,
                             composition_snapshot, access_profile, owner_account_id, phase, status,
                             code_storage_key, expire_at)
        VALUES (next_id, seeded.tenant_id, 'ci-create-' || next_id, fixture_key, fixture_key,
                seeded.composition_digest, seeded.composition_snapshot, profile,
                seeded.owner_account_id, 1, 1, '', now() + interval '1 hour');
        BEGIN
            INSERT INTO sandbox (id, tenant_id, namespace, source_ref, scope_ref, composition_digest,
                                 composition_snapshot, access_profile, owner_account_id, phase, status,
                                 code_storage_key, expire_at)
            SELECT next_id + 1, tenant_id, 'ci-create-' || (next_id + 1), source_ref, scope_ref,
                   composition_digest, composition_snapshot, access_profile, owner_account_id,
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
            INSERT INTO sandbox (id, tenant_id, namespace, source_ref, scope_ref, composition_digest,
                                 composition_snapshot, access_profile, owner_account_id, phase, status,
                                 code_storage_key, expire_at)
            SELECT next_id + 1, tenant_id, 'ci-create-' || (next_id + 1), source_ref, scope_ref,
                   composition_digest, composition_snapshot, access_profile, owner_account_id,
                   1, 1, code_storage_key, expire_at FROM sandbox WHERE id = next_id;
        END IF;
        INSERT INTO sandbox (id, tenant_id, namespace, source_ref, scope_ref, composition_digest,
                             composition_snapshot, access_profile, owner_account_id, phase, status,
                             code_storage_key, expire_at)
        SELECT next_id + attempt, tenant_id, 'ci-create-' || (next_id + attempt), source_ref,
               scope_ref || ':component', composition_digest, composition_snapshot, access_profile,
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


def verify_content_version_storage(sql):
    create = sqlc_query("content", "CreateContentItem")
    update = sqlc_query("content", "UpdateDraftContentItem")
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
        3, 'Draft', NULL, 2, '{{}}', '{{}}', %s, 1, 2, 1, 'draft', '{{"answer":1}}', '{{answer}}')$q$,
        owner_id) INTO item_row;
    IF item_row.id IS DISTINCT FROM 1 THEN RAISE EXCEPTION 'content version was not created'; END IF;
    EXECUTE $q$EXECUTE update_content({SCHOOL_ID}, 1, 'Revised', NULL, 2, '{{}}', '{{}}',
        3, 'revised', '{{"answer":2}}', '{{answer}}')$q$ INTO item_row;
    EXECUTE 'EXECUTE visible_content({SCHOOL_ID}, 1)' INTO item_row;
    IF item_row.title IS DISTINCT FROM 'Revised' OR item_row.version_hash IS DISTINCT FROM 'revised'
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
INSERT INTO sandbox (id, tenant_id, namespace, source_ref, scope_ref, composition_digest,
                     composition_snapshot, access_profile, owner_account_id, phase, status,
                     code_storage_key, code_hash, init_code_ref, expire_at, created_at)
SELECT {first_id} + fixture.n, seeded.tenant_id, 'ci-saved-workspace-' || fixture.n,
       fixture.source_ref, fixture.scope_ref, seeded.composition_digest,
       jsonb_build_object('spec', jsonb_build_object('id', fixture.component_id)),
       fixture.access, seeded.owner_account_id, 1, 5, fixture.archive_key, fixture.archive_hash,
       fixture.init_ref, now() + interval '1 hour', now() + fixture.created_offset * interval '1 second'
FROM sandbox seeded CROSS JOIN (VALUES
    (0, 'ci-exp', 'ci-exp:a', 'entry', 'experiment', 'ci/archive-a', 'hash-a', NULL, 0),
    (1, 'ci-exp', 'ci-exp:a', 'later', 'experiment', 'ci/archive-later', 'hash-later', NULL, 1),
    (2, 'ci-exp', 'ci-exp:b', 'entry', 'experiment', '', NULL, 'ci/archive-a', 2),
    (3, 'ci-exp', 'ci-exp:b', 'entry', 'experiment', 'ci/not-saved', NULL, 'ci/archive-a', 3),
    (4, 'ci-exp', 'ci-exp', 'entry', 'contest-solve', 'ci/solve-saved', 'hash-solve', NULL, 4),
    (5, 'ci-exp', 'ci-exp', 'entry', 'contest-solve', '', NULL, 'ci/solve-saved', 5),
    (6, 'ci-other', 'ci-other:a', 'entry', 'experiment', 'ci/other-source', 'hash-other', NULL, 6),
    (7, 'ci-exp', 'ci-exp:b', 'recent', 'experiment', 'ci/archive-newer', 'hash-newer', NULL, 8),
    (8, 'ci-exp', 'ci-exp:a', 'recent', 'experiment', 'ci/archive-older', 'hash-older', NULL, 7),
    (9, 'ci-exp', 'ci-exp:a', 'tied', 'experiment', 'ci/archive-lower-id', 'hash-low', NULL, 9),
    (10, 'ci-exp', 'ci-exp:b', 'tied', 'experiment', 'ci/archive-higher-id', 'hash-high', NULL, 9)
) AS fixture(n, source_ref, scope_ref, component_id, access, archive_key, archive_hash, init_ref, created_offset)
WHERE seeded.namespace = 'chaimir-acceptance-sandbox-a';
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
      FROM experiment_instance i
      JOIN experiment e ON (e.tenant_id, e.id) = (i.tenant_id, i.experiment_id)
     CROSS JOIN LATERAL jsonb_array_elements(i.sandbox_refs) bound(ref)
      JOIN sandbox b ON b.tenant_id = i.tenant_id AND b.id::text = bound.ref->>'sandbox_id'
        AND (b.source_ref, b.scope_ref) = (i.source_ref, i.scope_ref)
     CROSS JOIN LATERAL jsonb_array_elements(e.components->'envs') env(spec)
     WHERE b.namespace = 'chaimir-acceptance-sandbox-a'
       AND env.spec->>'id' = bound.ref->>'component_id'
       AND env.spec->'composition_snapshot' = b.composition_snapshot;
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
INSERT INTO sandbox (id, tenant_id, namespace, source_ref, scope_ref, composition_digest,
                     composition_snapshot, access_profile, owner_account_id, phase, status,
                     code_storage_key, last_active_at, expire_at)
SELECT fixture.id, s.tenant_id, 'ci-idle-lock-' || fixture.id, 'ci-idle-lock-' || fixture.id,
       'ci-idle-lock-' || fixture.id, s.composition_digest, s.composition_snapshot,
       s.access_profile, s.owner_account_id, 4, 2, '', now() - interval '1 day', now() + interval '1 hour'
FROM sandbox s CROSS JOIN (VALUES ({first_id}), ({second_id})) AS fixture(id)
WHERE s.namespace = 'chaimir-acceptance-sandbox-a';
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
    finally:
        sql(f"DELETE FROM sandbox WHERE id IN ({ids})")


def verify_sandbox_start_recovery(sql, maintenance_role):
    first_id = 9223000000000004000

    def scan(name):
        return (sqlc_query("sandbox", name).removesuffix(";")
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
INSERT INTO sandbox (id, tenant_id, namespace, source_ref, scope_ref, composition_digest,
                     composition_snapshot, access_profile, owner_account_id, phase, status,
                     code_storage_key, last_active_at, updated_at, expire_at, keep_alive_until,
                     snapshot_ref, snapshot_expire_at)
SELECT {first_id} + n, s.tenant_id, 'ci-start-recovery-' || n, 'ci-start-recovery-' || n,
       'ci-start-recovery-' || n, s.composition_digest, s.composition_snapshot,
       'experiment', s.owner_account_id, CASE WHEN n = 3 THEN 2 ELSE 1 END,
       CASE WHEN n = 3 THEN 7 WHEN n IN (4, 5, 6, 8) THEN 3 WHEN n IN (9, 10) THEN 5 ELSE 1 END,
       '', now() - interval '15 minutes', now() - interval '15 minutes',
       CASE WHEN n IN (1, 5) THEN now() WHEN n IN (7, 8) THEN now() + interval '100 milliseconds'
            ELSE now() + interval '1 hour' END,
       CASE WHEN n IN (2, 6) THEN now() END,
       CASE WHEN n IN (9, 10) THEN 'ci-retained-snapshot' END,
       CASE WHEN n = 9 THEN now() + interval '1 hour' WHEN n = 10 THEN now() END
FROM sandbox s CROSS JOIN generate_series(0, 10) AS n WHERE s.namespace = 'chaimir-acceptance-sandbox-a';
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
    foreign_tenant = first_id + 200
    count_query = sqlc_query("notify", "CountUnreadNotifications").removesuffix(";")

    def count(label, account=receiver):
        query = count_query.replace("$1", str(account))
        return f"SELECT 'inbox:{label}|' || count FROM ({query}) AS unread;"

    output = sql(f"""
BEGIN;
INSERT INTO notification (id, tenant_id, receiver_id, type, title, content, created_at)
VALUES ({first_id},     {SCHOOL_ID}, {receiver},     'ci', 'read one', 'body', now()),
       ({first_id + 1}, {SCHOOL_ID}, {receiver},     'ci', 'delete',   'body', now()),
       ({first_id + 2}, {SCHOOL_ID}, {receiver},     'ci', 'expire',   'body', now() - interval '2 days'),
       ({first_id + 3}, {SCHOOL_ID}, {receiver},     'ci', 'read all', 'body', now()),
       ({first_id + 4}, {SCHOOL_ID}, {receiver + 1}, 'ci', 'peer',     'body', now()),
       ({first_id + 5}, {foreign_tenant}, {receiver}, 'ci', 'foreign', 'body', now());
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
PREPARE inbox_read_one AS {sqlc_query("notify", "MarkNotificationRead")}
PREPARE inbox_delete AS {sqlc_query("notify", "DeleteNotification")}
PREPARE inbox_read_all AS {sqlc_query("notify", "MarkAllNotificationsRead")}
{count("initial")}
EXECUTE inbox_read_one({first_id + 4}, {receiver});
EXECUTE inbox_delete({first_id + 5}, {receiver});
EXECUTE inbox_read_one({first_id}, {receiver});
SELECT 'inbox:read-row|' || count(*) FROM notification
WHERE id = {first_id} AND is_read AND read_at IS NOT NULL AND deleted_at IS NULL;
{count("read-one")}
EXECUTE inbox_delete({first_id + 1}, {receiver});
SELECT 'inbox:deleted-row|' || count(*) FROM notification
WHERE id = {first_id + 1} AND deleted_at IS NOT NULL;
{count("deleted")}
RESET ROLE;
SET LOCAL app.tenant_id = '';
{maintenance_role}
PREPARE inbox_expire AS {sqlc_query("notify", "DeleteExpiredNotifications")}
EXECUTE inbox_expire(now() - interval '1 day');
SELECT 'inbox:expired-row|' || count(*) FROM notification
WHERE id = {first_id + 2} AND deleted_at IS NOT NULL;
SELECT 'inbox:recent-live|' || count(*) FROM notification
WHERE id BETWEEN {first_id} AND {first_id + 5} AND deleted_at IS NULL;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
{count("expired")}
EXECUTE inbox_read_all({receiver});
SELECT 'inbox:read-all-row|' || count(*) FROM notification
WHERE id = {first_id + 3} AND is_read AND read_at IS NOT NULL AND deleted_at IS NULL;
{count("read-all")}
{count("peer", receiver + 1)}
SET LOCAL app.tenant_id = '{foreign_tenant}';
{count("foreign")}
ROLLBACK;
""").splitlines()
    observed = [line for line in output if line.startswith("inbox:")]
    require(observed == [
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
INSERT INTO system_announcement (id, tenant_id, title, content, scope, target_roles, publisher_id, expire_at)
VALUES ({first_id}, {SCHOOL_ID}, 'CI targeted', 'body', 3, ARRAY[3]::smallint[], {publisher}, NULL),
       ({first_id + 1}, {SCHOOL_ID}, 'CI expired', 'body', 3, ARRAY[3]::smallint[], {publisher}, now() - interval '1 second'),
       ({first_id + 2}, 9223000000000000201, 'CI foreign', 'body', 3, ARRAY[3]::smallint[], {publisher}, NULL);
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
                    .replace("$1", str(first_id + 10)).replace("$2", SCHOOL_ID)
                    .replace("$3", str(announcement)).replace("$4", str(account)))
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
        f"SELECT id, contest_id, problem_id, team_id, judge_task_ref FROM solve_submission "
        f"WHERE tenant_id = {SCHOOL_ID}"
    ).split("|"))
    latest, latest_task = history + 1, task + 1
    sql(f"""
BEGIN;
INSERT INTO tenant (id, code, name, type, status, deploy_mode)
SELECT {member_tenant}, 'ci-contest-member', 'CI contest member', type, status, deploy_mode
FROM tenant WHERE id = {SCHOOL_ID};
INSERT INTO account (id, tenant_id, phone_enc, phone_hash, name, base_identity, status)
VALUES ({member}, {member_tenant}, decode('00', 'hex'), 'ci-contest-member', 'CI member', 1, 2),
       ({nonmember}, {member_tenant}, decode('00', 'hex'), 'ci-contest-nonmember', 'CI nonmember', 1, 2);
INSERT INTO team_member (id, tenant_id, team_id, account_id, member_tenant_id)
VALUES ({member}, {SCHOOL_ID}, {team}, {member}, {member_tenant});
INSERT INTO judge_task (id, tenant_id, judger_id, source_ref, source_owner_id, source_course_id,
                        source_scope, submitter_tenant_id, submitter_id, problem_ref, sandbox_mode, status)
SELECT {latest_task}, tenant_id, judger_id, 'contest:ci:solve:latest', source_owner_id, source_course_id,
       source_scope, {member_tenant}, {member}, problem_ref, sandbox_mode, 1
FROM judge_task WHERE id = {task};
INSERT INTO solve_submission (id, tenant_id, contest_id, problem_id, team_id, submitter_tenant_id,
                              submitter_id, source_ref, scope_ref, judge_task_ref, submitted_at)
SELECT {latest}, tenant_id, contest_id, problem_id, team_id, {member_tenant}, {member},
       'contest:ci:solve:latest', 'contest:ci:solve:latest', '{latest_task}', submitted_at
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


def verify_checkpoint_binding_order(sql):
    fixture = sql(f"SET app.tenant_id = '{SCHOOL_ID}'; "
                  "SELECT instance_id, quote_literal(checkpoint_id), max(id) OVER () "
                  "FROM checkpoint_result ORDER BY id LIMIT 1", application=True)
    instance, checkpoint, highest = fixture.splitlines()[-1].split("|")
    old, new = int(highest) + 1, int(highest) + 2
    query = sqlc_query("experiment", "UpsertCheckpointResult")
    rows = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
PREPARE bind_checkpoint AS {query}
EXECUTE bind_checkpoint({new}, {SCHOOL_ID}, {instance}, {checkpoint}, '2', false, '0', NULL, '{{"step": 2}}');
EXECUTE bind_checkpoint({old}, {SCHOOL_ID}, {instance}, {checkpoint}, '1', false, '0', NULL, '{{"step": 1}}');
EXECUTE bind_checkpoint({new}, {SCHOOL_ID}, {instance}, {checkpoint}, '2', true, '5', 'result', '{{"step": 2}}');
SELECT id, judge_task_ref, passed, score, detail_ref, binding_output->>'step' FROM checkpoint_result
WHERE tenant_id = {SCHOOL_ID} AND instance_id = {instance} AND checkpoint_id = {checkpoint};
ROLLBACK;
""", application=True).splitlines()
    current_prefix = f"{new}|{SCHOOL_ID}|{instance}|"
    stale_prefix = f"{old}|{SCHOOL_ID}|{instance}|"
    require(sum(row.startswith(current_prefix) for row in rows) == 2,
            "checkpoint must accept the newer binding and its result")
    require(not any(row.startswith(stale_prefix) for row in rows),
            "checkpoint must return no binding for the older submission")
    require(f"{new}|2|t|5.00|result|2" in rows,
            "current checkpoint must retain the newer task and binding output when its result arrives")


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
INSERT INTO experiment_instance (id, tenant_id, experiment_id, owner_account_id, source_ref, scope_ref,
                                 status, started_at, last_active_at, sandbox_refs, sim_session_refs)
SELECT {first_id} + n, {SCHOOL_ID}, {experiment_id}, {owner_id},
       'expiry-source-' || n, 'expiry-scope-' || n,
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
SELECT 'state', id - {first_id}, status, scope_ref, last_active_at = now() FROM experiment_instance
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
        f"state|{n}|{status}|expiry-scope-{n}|{'t' if status == 6 else 'f'}" for n, status in enumerate(states)
    ], "expiry must preserve new, bound and running instances and retain the same scope")
    for marker, n in (("entry-active", 5), ("entry-terminal", 2), ("entry-error", 2)):
        require(rows[rows.index(marker) + 1].split("|", 2)[:2] == [str(first_id + n), SCHOOL_ID],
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
EXECUTE create_draft({draft}, {SCHOOL_ID}, NULL, {author}, NULL, NULL, 'draft', '', {empty_components}, 1, NULL, false, 1);
EXECUTE save_draft({SCHOOL_ID}, {draft}, NULL, NULL, NULL, 'ci-saved-draft', '', {empty_components}, 1, NULL, false, 2);
EXECUTE save_draft({SCHOOL_ID}, {original}, NULL, NULL, NULL, 'ci-edited-published', '', {empty_components}, 1, NULL, false, 2);
EXECUTE unpublish_experiment({SCHOOL_ID}, {original});
SELECT 'unpublished', status FROM experiment WHERE id = {original};
EXECUTE save_draft({SCHOOL_ID}, {original}, NULL, NULL, NULL, 'ci-edited-unpublished', '', {empty_components}, 1, NULL, false, 2);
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


def verify_runtime_attestation_cycle(sql, migrate, cfg):
    code = "evm-foundry"
    prefix = cfg["IMAGE_REGISTRY"].rstrip("/") + f"/runtime/{code}@sha256:"
    proofs = json.loads(cfg["PLATFORM_IMAGE_ATTESTATIONS_JSON"])
    remaining = [proof for proof in proofs if not proof["image_url"].startswith(prefix)]
    require(len(remaining) < len(proofs), "fixture runtime needs an image attestation")
    query = f"""
SELECT json_build_array(r.id::text, r.status, r.selftest_status, r.adapter_spec, i.id::text, i.image_url)
  FROM runtime r LEFT JOIN runtime_image i ON i.runtime_id = r.id
 WHERE r.code = '{code}'
"""
    runtime_id, status, selftest, adapter, image_id, url = json.loads(sql(query))
    require((status, selftest) == (2, 1) and image_id and url.startswith(prefix)
            and adapter["runtime_container"]["image_url"] == url, "initial runtime must await selftest")
    require(sql(f"SELECT version FROM runtime_image WHERE id = {int(image_id)}") == "sha256-" + url[len(prefix):][:16],
            "the catalog display version must come from the first 16 digits of the locked digest")
    # Model the result of a successful selftest in the disposable database.
    sql(f"UPDATE runtime SET status = 1, selftest_status = 2 WHERE code = '{code}'")
    migrate("migrate-and-seed", PLATFORM_IMAGE_ATTESTATIONS_JSON=json.dumps(remaining, separators=(",", ":")))
    revoked_id, status, selftest, disabled, revoked_image, revoked_url = json.loads(sql(query))
    require(revoked_id == runtime_id and (status, selftest) == (2, 1) and disabled.get("disabled_reason")
            and "runtime_container" not in disabled and revoked_image is None and revoked_url is None,
            "revoking runtime proof must revoke the executable catalog entry and previous selftest")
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
    require(json.loads(sql(query)) == [runtime_id, 2, 1, adapter, image_id, url],
            "restored proof must restore catalog identity and require a new selftest")


def verify_database(args, host_env, cfg, psql, mode):
    cfg = {**cfg, "PG_DATABASE": f"bootstrap_{mode}", "DEPLOY_MODE": mode,
           "SCHOOL_TENANT_ID": SCHOOL_ID if mode == "school" else ""}
    for key in ("CODE", "ATTACHMENT", "REPORT", "BACKUP"):
        cfg[f"OBJECT_STORAGE_BUCKET_{key}"] += f"-{mode}"

    def sql_connection(*, database=None, application=False):
        username = cfg["PG_USER" if application else "PG_PRIV_USER"]
        password = cfg["PG_PASSWORD" if application else "PG_PRIV_PASSWORD"]
        command = (psql, "-XAtw", "-h", cfg["PG_HOST"], "-p", cfg["PG_PORT"], "-U", username,
                   "-d", database or cfg["PG_DATABASE"], "-v", "ON_ERROR_STOP=1")
        env = {**host_env, "PGPASSWORD": password, "PGSSLMODE": cfg["PG_SSLMODE"], "PGCLIENTENCODING": "UTF8"}
        return command, env

    def sql(query, *, database=None, application=False, error=None):
        command, env = sql_connection(database=database, application=application)
        return run(*command, "-c", query, env=env, error=error)

    def migrate(command, error=None, **overrides):
        run(args.migrate, command, env={**host_env, **cfg, **overrides}, error=error)

    sql(f"CREATE DATABASE {cfg['PG_DATABASE']}", database="postgres")
    require(sql("SELECT ssl FROM pg_stat_ssl WHERE pid = pg_backend_pid()") == "t", "PostgreSQL must use TLS")
    migrate("migrate-and-seed")
    if mode == "school":
        require(sql("SELECT id, code, deploy_mode FROM tenant") == f"{SCHOOL_ID}|{SCHOOL_CODE}|2", "school tenant")
        require(sql("SELECT tenant_id, name, must_change_pwd FROM account") == f"{SCHOOL_ID}|bootstrap|t", "school admin")
        require(sql("SELECT role FROM account_role ORDER BY role") == "2\n3", "school admin roles")
        require(sql("SELECT tenant_id FROM tenant_provision_outbox") == SCHOOL_ID, "school provisioning event")
        require(sql("SELECT tenant_id, action FROM audit_log") == f"{SCHOOL_ID}|tenant.bootstrap", "school bootstrap audit")
        require(sql("SELECT count(*) FROM platform_admin") == "0", "school mode must not bootstrap a platform admin")
        snapshot = ("SELECT id, password_hash FROM account WHERE name = 'bootstrap'; "
                    "SELECT id FROM tenant_provision_outbox; SELECT id FROM audit_log WHERE action = 'tenant.bootstrap'")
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

    verify_runtime_attestation_cycle(sql, migrate, cfg)

    identity_role = "SET LOCAL ROLE chaimir_maintenance_identity; "
    for table in ("account", "account_role", "activation_code", "audit_log", "auth_session"):
        expected_insert = "f" if table == "auth_session" else "t"
        rights = sql(identity_role + f"SELECT has_table_privilege('{table}', 'SELECT'), "
                     f"has_table_privilege('{table}', 'INSERT'), "
                     f"has_any_column_privilege('{table}', 'UPDATE,REFERENCES'), "
                     f"has_table_privilege('{table}', 'DELETE,TRUNCATE,TRIGGER')")
        require(rights.splitlines()[-1] == f"t|{expected_insert}|f|f",
                f"{mode}: unexpected identity platform access to {table}")
    sql(identity_role + "UPDATE audit_log SET action = 'ci-rewrite' WHERE false",
        error="permission denied for table audit_log")
    sql(identity_role + "UPDATE auth_session SET status = 2 WHERE false",
        error="permission denied for table auth_session")
    provision = sql("BEGIN; " + identity_role + """
WITH candidate AS (SELECT id FROM tenant_provision_outbox WHERE status = 1 LIMIT 1 FOR UPDATE SKIP LOCKED),
claimed AS (UPDATE tenant_provision_outbox o SET status = 2, lease_token = 'ci-provision',
            lease_until = now() + interval '1 minute' FROM candidate c WHERE o.id = c.id RETURNING o.tenant_id)
SELECT coalesce(string_agg(tenant_id::text, ','), '-') FROM claimed;
ROLLBACK;
""")
    require((SCHOOL_ID if mode == "school" else "-") in provision.splitlines(),
            f"{mode}: identity maintenance must be able to lock and update the provisioning outbox")

    sandbox_role = "SET LOCAL ROLE chaimir_maintenance_sandbox; "
    for table, operations in (
        ("runtime", "t|t|t|f"), ("tool", "t|t|t|f"), ("sandbox_composition", "t|t|t|f"),
        ("runtime_image", "t|t|t|t"), ("sandbox_composition_prepull", "t|t|t|t"),
        ("sandbox", "t|f|t|f"), ("sandbox_recycle_outbox", "t|f|t|f"),
        ("tenant_quota", "t|f|f|f"), ("audit_log", "f|t|f|f"),
    ):
        rights = sql(sandbox_role + f"SELECT has_any_column_privilege('{table}', 'SELECT'), "
                     f"has_any_column_privilege('{table}', 'INSERT'), "
                     f"has_any_column_privilege('{table}', 'UPDATE'), "
                     f"has_table_privilege('{table}', 'DELETE')")
        require(rights.splitlines()[-1] == operations, f"{mode}: unexpected sandbox maintenance access to {table}")
    sql(sandbox_role + "SELECT id FROM sandbox_event", error="permission denied for table sandbox_event")
    catalog = sql("BEGIN; " + sandbox_role + """
WITH locked AS (SELECT id FROM runtime ORDER BY id LIMIT 1 FOR UPDATE)
SELECT 'runtime-locked' FROM locked;
INSERT INTO audit_log (id, tenant_id, actor_id, actor_role, action, target_type, detail)
VALUES (1, 0, 0, 1, 'ci.sandbox.catalog', 'runtime', '{}');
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
INSERT INTO sim_package (id, code, version, name, category, bundle_key, bundle_hash,
                         entry, backend_adapter, author_type, author_id, status)
VALUES (1, 'teacher_1__ci', '1.0.0', 'CI fixture', 'other', 'fixture', 'fixture', 'index.js', 'fixture', 2, 1, 2);
INSERT INTO sim_package_review (id, package_id, submitter_id, result) VALUES (1, 1, 1, 1);
WITH candidate AS (
    SELECT r.id FROM sim_package_review r JOIN sim_package p ON p.id = r.package_id
    WHERE r.id = 1 AND r.result = 1 AND p.status = 2 FOR UPDATE OF r SKIP LOCKED
)
UPDATE sim_package_review r SET preview_lease_token = 'ci-preview', preview_attempt_count = r.preview_attempt_count + 1
FROM candidate c WHERE r.id = c.id RETURNING r.preview_lease_token;
SELECT id FROM sim_package WHERE id = 1 FOR UPDATE;
UPDATE sim_package_review SET result = 2 WHERE id = 1 AND result = 1 RETURNING result;
UPDATE sim_package SET status = 3 WHERE id = 1 AND status = 2 RETURNING status;
INSERT INTO audit_log (id, tenant_id, actor_id, actor_role, action, target_type, detail)
VALUES (1, 0, 1, 1, 'sim.package.approve', 'sim_package', '{}');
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
INSERT INTO system_announcement (id, title, content, scope, publisher_id)
VALUES (1, 'CI notice', 'CI content', 1, 1) RETURNING scope;
INSERT INTO audit_log (id, tenant_id, actor_id, actor_role, action, target_type, target_id, detail)
VALUES (1, NULL, 1, 1, 'notify.announcement.publish', 'system_announcement', 1, '{}');
SELECT a.title, r.id IS NOT NULL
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
        ("course_grade_export_request", "t|f|t|t"),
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
                  "WITH claimed AS (UPDATE submission_judge_outbox SET status = 2 WHERE false RETURNING id) "
                  "SELECT count(*) FROM claimed; "
                  "WITH claimed AS (UPDATE teaching_grade_event_outbox SET status = 2 WHERE false RETURNING id) "
                  "SELECT count(*) FROM claimed; "
                  "WITH deferred AS (UPDATE course_grade_export_request SET next_check_at = now() "
                  "WHERE false RETURNING transfer_task_id), removed AS (DELETE FROM course_grade_export_request "
                  "WHERE false RETURNING transfer_task_id) "
                  "SELECT (SELECT count(*) FROM deferred), (SELECT count(*) FROM removed)")
    require(allowed.splitlines()[-9:] == ["chaimir_maintenance_teaching|f"] + ["0"] * 7 + ["0|0"],
            f"{mode}: M6 maintenance must retain source locks and queue access, without audit inserts")
    contest_role = "SET LOCAL ROLE chaimir_maintenance_contest; "
    verify_maintenance_rights(sql, contest_role, mode, "contest", (
        ("team", "t|f|f|f"), ("team_member", "t|f|f|f"), ("solve_submission", "t|f|f|f"),
        ("contest_access_grant", "t|f|f|f"), ("ladder_rank", "t|f|f|f"), ("cheat_record", "t|f|f|f"),
        ("contest", "t|f|t|f"), ("battle_match", "t|f|t|f"),
        ("vuln_source", "t|t|t|f"), ("audit_log", "f|t|f|f"),
    ))
    allowed = sql(contest_role + "SELECT current_user, has_table_privilege('audit_log', 'INSERT'); "
                  "SELECT count(*) FROM team_member tm JOIN team t ON t.tenant_id = tm.tenant_id AND t.id = tm.team_id "
                  "JOIN contest c ON c.tenant_id = t.tenant_id AND c.id = t.contest_id "
                  "LEFT JOIN ladder_rank l ON l.tenant_id = t.tenant_id AND l.contest_id = t.contest_id AND l.team_id = t.id "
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
        ("audit_export_request", "t|t|t|t"), ("alert_rule", "t|t|t|f"),
        ("platform_statistics", "t|t|t|f"), ("alert_event", "t|f|t|f"),
        ("backup_record", "t|t|f|f"), ("transfer_task", "t|t|f|f"), ("audit_log", "f|t|f|f"),
    ))
    verify_maintenance_rights(sql, "SET LOCAL ROLE chaimir_maintenance_transfer; ", mode, "transfer", (
        ("transfer_task", "t|f|t|f"),
    ))
    # Platform exports create all three records under M9, then transfer owns the state transition.
    allowed = sql("""
BEGIN;
SET LOCAL ROLE chaimir_maintenance_admin;
INSERT INTO transfer_task (id, account_id, channel, subject, status, max_attempts)
VALUES (1, 1, 'export', 'admin.audit_export', 'pending', 2) RETURNING tenant_id IS NULL;
INSERT INTO audit_export_request (transfer_task_id, tenant_id, account_id, query_snapshot)
VALUES (1, 0, 1, '{}');
INSERT INTO audit_log (id, actor_id, actor_role, action, target_type, detail)
VALUES (1, 1, 1, 'admin.audit.export', 'audit_log', '{"transfer_task_id":1}');
UPDATE audit_export_request SET next_check_at = now() WHERE transfer_task_id = 1 RETURNING tenant_id;
DELETE FROM audit_export_request WHERE transfer_task_id = 1;
SELECT count(*) FROM (SELECT id FROM alert_event WHERE false FOR UPDATE SKIP LOCKED) AS due;
WITH claimed AS (UPDATE alert_event SET notify_lease_token = 1 WHERE false RETURNING id)
SELECT count(*) FROM claimed;
SELECT (SELECT count(*) FROM alert_rule), (SELECT count(*) FROM platform_statistics), (SELECT count(*) FROM backup_record);
SET LOCAL ROLE chaimir_maintenance_transfer;
UPDATE transfer_task SET status = 'running', lease_token = 'probe', lease_until = now() + interval '1 minute'
WHERE id = 1 AND tenant_id IS NULL AND status = 'pending' RETURNING status;
ROLLBACK;
""")
    require(allowed.splitlines() == ["BEGIN", "SET", "t", "INSERT 0 1", "INSERT 0 1", "INSERT 0 1",
                                    "0", "UPDATE 1", "DELETE 1", "0", "0", "0|0|0", "SET", "running",
                                    "UPDATE 1", "ROLLBACK"],
            f"{mode}: platform export creation or transfer state transition lost database privileges")
    admin_writes = sql("BEGIN; " + admin_role + """
INSERT INTO alert_rule (id, scope, name, metric, level) VALUES (1, 1, 'CI rule', 'transfer_failed', 1);
UPDATE alert_rule SET revision = revision + 1 WHERE id = 1 RETURNING revision;
INSERT INTO platform_statistics (id, scope, stat_date, metrics) VALUES (1, 1, current_date, '{}');
INSERT INTO platform_statistics (id, scope, stat_date, metrics) VALUES (2, 1, current_date, '{"ci":1}')
ON CONFLICT (scope, stat_date) WHERE tenant_id IS NULL DO UPDATE SET metrics = EXCLUDED.metrics
RETURNING metrics->>'ci';
INSERT INTO backup_record (id, type, storage_ref, status, started_at, finished_at)
VALUES (1, 1, '', 2, now(), now()) RETURNING status;
ROLLBACK;
""")
    require(admin_writes.splitlines()[-9:] == ["INSERT 0 1", "2", "UPDATE 1", "INSERT 0 1", "1",
                                                    "INSERT 0 1", "2", "INSERT 0 1", "ROLLBACK"],
            f"{mode}: M9 must retain rule revision, statistics upsert and backup append")
    require(sql("SELECT (SELECT count(*) FROM transfer_task WHERE id = 1), "
                "(SELECT count(*) FROM audit_export_request WHERE transfer_task_id = 1), "
                "(SELECT count(*) FROM audit_log WHERE id = 1)") == "0|0|0",
            f"{mode}: rolling back a platform export must not leave task, request or audit rows")
    require(sql("SELECT has_table_privilege('alert_evaluation', 'SELECT'), "
                "has_table_privilege('alert_evaluation', 'INSERT'), "
                "has_table_privilege('alert_evaluation', 'UPDATE')", application=True) == "t|t|t",
            f"{mode}: alert evaluation must remain writable in school RLS transactions")
    for module, tables in (
        ("identity", ("department", "major", "class", "account_profile", "sms_code", "sso_config",
                      "import_preview", "import_batch")),
        ("judge", ("judge_result", "submission_fingerprint")),
        ("sim", ("sim_session", "sim_action_log")),
        ("experiment", ("experiment", "experiment_group", "group_member", "checkpoint_result", "experiment_report")),
        ("grade", ("grade_level_config", "semester", "grade_review", "student_semester_grade", "grade_appeal",
                   "grade_update_cursor", "transcript_record")),
        ("notify", ("notification_template", "notification_preference")),
        ("teaching", ("course_member", "submission", "submission_draft", "lesson_progress", "discussion_post",
                      "announcement", "course_review", "grade_weight", "course_grade", "course_experiment_source",
                      "course_experiment_score")),
        ("contest", ("contest_problem", "battle_entry", "contest_ladder_snapshot", "vuln_problem")),
        ("admin", ("alert_evaluation",)),
        ("transfer", ("audit_export_request", "audit_log")),
    ):
        role_sql = f"SET LOCAL ROLE chaimir_maintenance_{module}; "
        for table in tables:
            sql(role_sql + f"SELECT 1 FROM {table} LIMIT 1", error=f"permission denied for table {table}")
            rights = sql(role_sql + f"SELECT has_any_column_privilege('{table}', 'SELECT,INSERT,UPDATE,REFERENCES'), "
                         f"has_table_privilege('{table}', 'DELETE,TRUNCATE,TRIGGER')")
            require(rights.splitlines()[-1] == "f|f", f"{mode}: {module} maintenance has privileges on non-maintenance {table}")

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
        require(sql("SELECT code, deploy_mode FROM tenant ORDER BY code") == expected, "acceptance tenant modes")
        require(sql(f"SET app.tenant_id = '{SCHOOL_ID}'; SELECT count(*) FROM course", application=True)
                .splitlines()[-1] == "1", "primary tenant course visibility")
        require(sql(identity_role + "SELECT s.tenant_id FROM auth_session s JOIN account a "
                    "ON a.id = s.account_id AND a.tenant_id = s.tenant_id "
                    "JOIN tenant t ON t.id = a.tenant_id WHERE s.device_info = 'acceptance-seed-revoked'")
                .splitlines()[-1] == SCHOOL_ID, "identity role must locate the seeded tenant credential")
        frozen = sql(f"""SET app.tenant_id = '{SCHOOL_ID}';
SELECT count(*) FROM solve_submission sub
  JOIN contest_problem p ON (p.tenant_id, p.contest_id, p.id) = (sub.tenant_id, sub.contest_id, sub.problem_id)
  JOIN sandbox b ON b.tenant_id = sub.tenant_id AND b.id::text = sub.sandbox_ref
  JOIN judge_task t ON t.tenant_id = sub.tenant_id AND t.id::text = sub.judge_task_ref
  JOIN judger j ON j.id = t.judger_id
 WHERE b.composition_digest = p.composition_digest AND b.composition_snapshot = p.composition_snapshot
   AND p.composition_digest = p.composition_snapshot->>'composition_digest'
   AND t.input_snapshot->>'exec_target' <> ''
   AND t.input_snapshot->>'exec_target' = j.resource_spec->>'exec_target'
   AND t.input_snapshot->'execution_sidecars' = j.resource_spec->'execution_sidecars'
   AND jsonb_array_length(t.input_snapshot->'execution_sidecars') > 0
   AND t.input_snapshot->'composition_snapshot' = j.resource_spec->'composition_snapshot'
""", application=True)
        require(frozen.splitlines()[-1] == "1", "seeded submission must preserve its problem snapshot and catalog execution target")
        inserted = sql("BEGIN; " + identity_role + f"""
INSERT INTO activation_code (id, tenant_id, account_id, code_hash, status, expire_at)
SELECT 1, tenant_id, account_id, 'ci-platform-activation', 1, now() + interval '1 hour'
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
WHERE namespace = 'chaimir-acceptance-sandbox-a' AND tenant_id = {SCHOOL_ID};
INSERT INTO sandbox_recycle_outbox (id, tenant_id, sandbox_id, source_ref, scope_ref, reason, trace_id, recycled_at)
SELECT 1, tenant_id, id, source_ref, scope_ref, 'ci', 'ci-sandbox', now()
FROM sandbox WHERE namespace = 'chaimir-acceptance-sandbox-a' AND tenant_id = {SCHOOL_ID};
RESET ROLE;
{sandbox_role}
{sqlc_query('sandbox', 'MarkIdleSandboxes')}
SELECT tenant_id, status FROM sandbox
WHERE namespace = 'chaimir-acceptance-sandbox-a' AND tenant_id = {SCHOOL_ID};
WITH candidate AS (SELECT id FROM sandbox_recycle_outbox WHERE id = 1 AND status = 1 FOR UPDATE SKIP LOCKED)
UPDATE sandbox_recycle_outbox o SET status = 2, lease_token = 'ci-sandbox', lease_until = now() + interval '1 minute'
FROM candidate c WHERE o.id = c.id RETURNING o.id, o.status;
UPDATE sandbox_recycle_outbox SET status = 3, lease_token = '', lease_until = NULL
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
SELECT 1, tenant_id, id, 'judge.failed', '{}', 1 FROM failed RETURNING tenant_id, status;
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
        experiment_instance = "(SELECT aggregate_id FROM experiment_event_outbox WHERE trace_id = 'trace-acceptance-experiment-score')"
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
    SELECT id FROM experiment_event_outbox WHERE trace_id = 'trace-acceptance-experiment-score' AND status = 1
    FOR UPDATE SKIP LOCKED
)
UPDATE experiment_event_outbox o SET status = 2, retry_count = retry_count + 1,
    lease_token = 'ci-experiment', lease_until = now() + interval '1 minute'
FROM due WHERE o.id = due.id RETURNING o.tenant_id, o.status, o.retry_count;
UPDATE experiment_event_outbox SET status = 3, lease_token = '', lease_until = NULL
WHERE trace_id = 'trace-acceptance-experiment-score' AND status = 2 AND lease_token = 'stale-token'
    AND lease_until > clock_timestamp();
UPDATE experiment_event_outbox SET status = 4, last_error = 'ci publication failed', lease_token = '', lease_until = NULL
WHERE trace_id = 'trace-acceptance-experiment-score' AND status = 2 AND lease_token = 'ci-experiment'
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
WITH due AS (SELECT id FROM grade_lock_outbox WHERE status = 1 FOR UPDATE SKIP LOCKED)
UPDATE grade_lock_outbox o SET status = 2, retry_count = retry_count + 1,
    lease_token = 'ci-grade-lock', lease_until = now() + interval '1 minute'
FROM due WHERE o.id = due.id RETURNING o.tenant_id, o.status, o.retry_count;
UPDATE grade_lock_outbox SET status = 3, lease_token = '', lease_until = NULL
WHERE status = 2 AND lease_token = 'ci-grade-lock' AND lease_until > clock_timestamp()
RETURNING tenant_id, status;
WITH due AS (SELECT id FROM academic_warning WHERE notify_status = 1 FOR UPDATE SKIP LOCKED)
UPDATE academic_warning w SET notify_status = 2, notify_attempts = notify_attempts + 1,
    notify_lease_token = 'ci-grade-warning', notify_lease_until = now() + interval '1 minute'
FROM due WHERE w.id = due.id RETURNING w.tenant_id, w.notify_status, w.notify_attempts;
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
        teaching_export = sql(f"""
BEGIN;
SET LOCAL app.tenant_id = '{SCHOOL_ID}';
SET LOCAL ROLE chaimir_app;
INSERT INTO course_grade_export_request (transfer_task_id, tenant_id, account_id, course_id)
SELECT 1, tenant_id, teacher_id, id FROM course WHERE deleted_at IS NULL ORDER BY id LIMIT 1;
RESET ROLE;
{teaching_role}
SELECT c.tenant_id FROM course c JOIN course_grade_export_request r ON r.course_id = c.id
WHERE r.transfer_task_id = 1 FOR SHARE OF c;
SELECT tenant_id FROM lesson WHERE deleted_at IS NULL ORDER BY id LIMIT 1 FOR UPDATE;
UPDATE course_grade_export_request SET next_check_at = now() + interval '1 minute'
WHERE transfer_task_id = 1 RETURNING next_check_at > now();
DELETE FROM course_grade_export_request WHERE transfer_task_id = 1;
ROLLBACK;
""")
        require(teaching_export.splitlines()[-6:] == [SCHOOL_ID, SCHOOL_ID, "t", "UPDATE 1", "DELETE 1", "ROLLBACK"],
                "teaching maintenance must lock sources and defer and remove a school-created export request")
        if mode == "saas":
            isolation = int(sql(f"SELECT id FROM tenant WHERE code = '{ISOLATION_CODE}'"))
            require(sql(f"SET app.tenant_id = '{isolation}'; SELECT count(*) FROM course; SELECT count(*) FROM account",
                        application=True).splitlines()[-2:] == ["0", "2"], "SaaS isolation tenant RLS")
            require(sql("SELECT status, coalesce(tenant_id, 0) FROM tenant_application ORDER BY status")
                    == f"1|0\n2|{SCHOOL_ID}\n3|0", "SaaS application fixtures and approved tenant link")
        else:
            isolation = 1
            require(sql("SELECT count(*) FROM tenant_application") == "0", "school must not seed platform applications")

        require(sql(sim_role + f"SELECT tenant_id, status, expire_at > now() FROM sim_share WHERE code = '{share_code}'")
                .splitlines()[-1] == f"{SCHOOL_ID}|1|t", "M4 maintenance must resolve the seeded share")
        sql(sim_role + f"UPDATE sim_share SET status = 2 WHERE code = '{share_code}'",
            error="permission denied for table sim_share")
        require(sql(sim_role + "SELECT has_any_column_privilege('sim_share', 'INSERT,UPDATE,REFERENCES'), "
                "has_table_privilege('sim_share', 'DELETE,TRUNCATE,TRIGGER')").splitlines()[-1] == "f|f",
                "M4 maintenance must not own share mutations")
        require(sql(f"SET app.tenant_id = '{isolation}'; SELECT count(*) FROM sim_share WHERE code = '{share_code}'",
                    application=True).splitlines()[-1] == "0", "share must not be readable from another tenant")

        row = sql(f"""
SET app.tenant_id = '{SCHOOL_ID}';
SELECT json_build_array(i.id::text, i.source_ref, i.scope_ref, b.id::text, s.id::text,
                        a.id::text, sh.id::text, judges.refs, r.content_ref)
  FROM experiment_instance i
  JOIN experiment e ON (e.tenant_id, e.id) = (i.tenant_id, i.experiment_id)
 CROSS JOIN LATERAL jsonb_array_elements(i.sandbox_refs) sb(ref)
  JOIN sandbox b ON b.tenant_id = i.tenant_id AND to_jsonb(b.id::text) = sb.ref->'sandbox_id'
    AND (b.owner_account_id, b.source_ref, b.scope_ref) = (i.owner_account_id, i.source_ref, i.scope_ref)
 CROSS JOIN LATERAL jsonb_array_elements(i.sim_session_refs) f(ref)
  JOIN sim_session s ON s.tenant_id = i.tenant_id AND s.id::text = f.ref->>'session_id'
    AND jsonb_typeof(f.ref->'session_id') = 'string' AND s.owner_account_id = i.owner_account_id
    AND (s.source_ref, s.scope_ref) = (i.source_ref, i.scope_ref)
  JOIN sim_package p ON p.id = s.package_id AND p.code = f.ref->>'package_code'
    AND p.version = f.ref->>'version' AND p.author_type = 1 AND s.compute = 1
  JOIN sim_action_log a ON (a.tenant_id, a.session_id) = (s.tenant_id, s.id) AND a.event_type = 'advance'
  JOIN sim_share sh ON (sh.tenant_id, sh.session_id) = (s.tenant_id, s.id)
    AND sh.created_by = s.owner_account_id AND sh.code = '{share_code}' AND sh.expire_at > now()
  JOIN experiment_report r ON (r.tenant_id, r.instance_id) = (i.tenant_id, i.id)
    AND r.student_id = i.owner_account_id
 CROSS JOIN LATERAL (
    SELECT json_agg(json_build_array(c.id::text, t.id::text, t.source_ref, j.id::text, c.detail_ref)
                    ORDER BY c.checkpoint_id) AS refs
      FROM jsonb_array_elements(e.components->'checkpoints') cp(config)
      JOIN checkpoint_result c ON c.tenant_id = i.tenant_id AND c.instance_id = i.id
        AND c.checkpoint_id = cp.config->>'id'
      JOIN judge_task t ON t.tenant_id = c.tenant_id AND t.id::text = c.judge_task_ref
        AND t.source_ref = replace(i.source_ref, ':instance:', ':judge:') || '-' || c.id || '-' || c.checkpoint_id
        AND t.source_scope = 'experiment' AND t.source_owner_id = i.owner_account_id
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
    # The first seed attempt must still observe revocation of the old result.
    migrate("seed-acceptance", error="运行时 evm-foundry 尚未通过平台自检")
    require(sql("UPDATE runtime SET status = 1, selftest_status = 2 "
                "WHERE code = 'evm-foundry' AND status = 2 AND selftest_status = 1 RETURNING code").splitlines()[0]
            == "evm-foundry", "the restored fixture runtime must be awaiting its new selftest")
    migrate("migrate-and-seed")
    migrate("seed-acceptance", error="冻结验收判题执行规格 testcase-evm")
    require(sql("SELECT count(*) FROM account WHERE tenant_id = " + SCHOOL_ID + " AND name <> 'bootstrap'") == "0",
            "pending catalog must not create acceptance accounts")
    # Model M3 completion only in this disposable database, after compilation.
    require(sql("UPDATE judger SET status=1, selftest_status=2 WHERE code IN ('testcase-evm','onchain-assert') "
                "AND resource_spec->'composition_snapshot'->>'composition_digest' <> ''").endswith("UPDATE 2"),
            "both judgers must have a compiled execution snapshot")
    sql("UPDATE judger SET name='previous name' WHERE code='onchain-assert'; "
        "UPDATE judger SET executor_ref='previous-executor' WHERE code='testcase-evm'")
    migrate("migrate-and-seed")
    require(sql("SELECT code, status, selftest_status FROM judger WHERE code IN ('onchain-assert','testcase-evm') "
                "ORDER BY code").splitlines() == ["onchain-assert|1|2", "testcase-evm|2|1"],
            "sync must revoke changed execution identity and preserve cosmetic changes")
    migrate("seed-acceptance", error="冻结验收判题执行规格 testcase-evm")
    sql("UPDATE judger SET status=1, selftest_status=2 WHERE code='testcase-evm'")
    migrate("seed-acceptance")
    verify_session_schema(sql)
    verify_sandbox_creation_identity(sql)
    verify_saved_workspace_history(sql)
    verify_sandbox_start_recovery(sql, sandbox_role)
    verify_sandbox_idle_lock_skip(sql, sql_connection(), sandbox_role)
    seeded = verify_seed()
    verify_content_version_storage(sql)
    verify_inbox_unread(sql, notify_role)
    verify_submission_read(sql)
    verify_announcement_visibility(sql)
    verify_checkpoint_binding_order(sql)
    verify_experiment_creation_expiry(sql, experiment_role)
    verify_published_experiment_definition(sql)
    grades = f"""
SET app.tenant_id = '{SCHOOL_ID}';
SELECT grades_locked, grade_lock_revision FROM course;
SELECT id, auto_total, updated_at FROM course_grade;
SELECT id, weight, updated_at FROM grade_weight;
"""
    before_grades = sql(grades, application=True)
    rows = before_grades.removeprefix("SET").strip().splitlines()
    require(len(rows) == 3 and rows[0].startswith("t|") and int(rows[0].split("|")[1]) > 0
            and "|40.00|" in rows[1] and "|100.00|" in rows[2],
            "seed must establish the locked course grade and its weight")
    sql(f"SET app.tenant_id = '{SCHOOL_ID}'; UPDATE course_grade SET auto_total = 99",
        application=True, error="course grades are locked")
    migrate("seed-acceptance")
    require(verify_seed() == seeded, f"{mode}: rerun changed acceptance record IDs or report")
    require(sql(grades, application=True) == before_grades, f"{mode}: rerun changed lock revision, grades or weights")
    require(sql(snapshot) == before, f"{mode}: acceptance seed changed bootstrap state")
    verify_contest_submission_reads(sql)
    print(f"{mode}: empty database, bootstrap rerun, acceptance relationships and report passed", flush=True)
    if args.cron:
        verify_material_gc(args.cron, sql, sql_connection, cfg, host_env)


def verify_material_gc(cron, sql, sql_connection, cfg, host_env):
    from hashlib import sha256

    bucket = cfg["OBJECT_STORAGE_BUCKET_ATTACHMENT"]
    prefix = SCHOOL_ID + "/sandbox/public-material/"
    shared = prefix + sha256(b"shared").hexdigest() + "/archive.tar"
    orphan = prefix + sha256(b"orphan").hexdigest() + "/archive.zip"
    staged = orphan.replace("/public-material/", "/public-material-upload/")
    other = orphan.replace(SCHOOL_ID + "/", "77/", 1)
    def object_request(key, *options):
        return run("curl", "-qsS", "--max-time", "10", "--aws-sigv4", f"aws:amz:{cfg['OBJECT_STORAGE_REGION']}:s3",
                   "--user", f"{cfg['OBJECT_STORAGE_ACCESS_KEY']}:{cfg['OBJECT_STORAGE_SECRET_KEY']}", *options,
                   cfg['OBJECT_STORAGE_ENDPOINT'] + "/" + bucket + "/" + key, env=host_env)

    def collect(*flags, error=None):
        run(cron, "-task", "material-gc", "-tenant-id", SCHOOL_ID, *flags, env={**host_env, **cfg}, error=error)

    for key, body in ((shared, "shared"), (orphan, "orphan"), (staged, "orphan"), (other, "orphan")):
        object_request(key, "-f", "-X", "PUT", "--data-binary", body)
    uri = f"s3://{bucket}/{shared}"
    freeze = ("INSERT INTO sandbox_composition(composition_digest,snapshot) VALUES ('fixture-gc', "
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
        sql("UPDATE content_item SET deleted_at=now() WHERE id=12001")
        collect('-apply')
        require(object_request(shared, '-f') == 'shared', 'frozen snapshot lost material after draft deletion')
        sql("DELETE FROM sandbox_composition WHERE composition_digest='fixture-gc'")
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



def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("migrate", type=lambda p: Path(p).resolve(strict=True), help="locally built migrate binary")
    parser.add_argument("--cron", type=lambda p: Path(p).resolve(strict=True), help="also exercise public material maintenance")
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--config-only", action="store_true", help="verify rendered Job configuration without starting any dependency")
    mode.add_argument("--pg-bin", type=Path, help="directory containing initdb, pg_ctl and psql")
    parser.add_argument("--openssl", default="openssl", help="OpenSSL executable (default: openssl on PATH)")
    parser.add_argument("--rustfs-bin", type=lambda p: Path(p).resolve(strict=True),
                        help="native RustFS binary, otherwise use the pinned upstream image via local Linux Docker")
    args = parser.parse_args()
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
        args.pg_bin = args.pg_bin.resolve(strict=True)
        config = ROOT / "deploy/config/chaimir.env"
        cfg = dict(line.split("=", 1) for line in config.read_text(encoding="utf-8-sig").splitlines()
                   if line.strip() and not line.startswith("#"))
        for key in ("OBJECT_STORAGE_ACCESS_KEY", "OBJECT_STORAGE_SECRET_KEY", "APP_HMAC_KEY"):
            cfg[key] = secrets.token_hex(16)
        for key in ("PG_PRIV_PASSWORD", "PG_PASSWORD"):
            cfg[key] = "Fixture!@:/?#%&'\"\\" + secrets.token_hex(16)
        cfg.update(PG_HOST="127.0.0.1", PG_PRIV_USER="fixture", APP_ENV="test",
                   BOOTSTRAP_SCHOOL_TENANT_CODE=SCHOOL_CODE, BOOTSTRAP_ADMIN_NAME="bootstrap",
                   BOOTSTRAP_ADMIN_PHONE="13800000001", BOOTSTRAP_ADMIN_PASSWORD="Sq!7" + secrets.token_hex(16),
                   BOOTSTRAP_PLATFORM_ADMIN_USERNAME="bootstrap", BOOTSTRAP_PLATFORM_ADMIN_PASSWORD="Sq!7" + secrets.token_hex(16),
                   APP_ENCRYPTION_KEY=base64.b64encode(secrets.token_bytes(32)).decode("ascii"))
        psql, cfg["PG_PORT"] = start_postgres(args, clean, tmp, host_env, cfg["PG_PRIV_PASSWORD"])
        cfg["OBJECT_STORAGE_ENDPOINT"] = start_rustfs(args, clean, tmp, host_env, cfg)
        for mode in ("school", "saas"):
            verify_database(args, host_env, cfg, psql, mode)


if __name__ == "__main__":
    main()
