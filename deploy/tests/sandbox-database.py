"""Verify a disposable sandbox PostgreSQL image using its native TLS and storage."""

import argparse
import json
import os
import secrets
import subprocess
import time
from contextlib import ExitStack


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True, help="Built sandbox PostgreSQL image reference")
    args = parser.parse_args()
    prefix = "chaimir-database-acceptance-" + secrets.token_hex(6)
    password = secrets.token_hex(24) + ":@/?#%+&=! 中文 " + chr(34) + chr(92)

    def docker(*command, env=None, timeout=90):
        result = subprocess.run(
            ["docker", *command], capture_output=True, text=True, encoding="utf-8",
            errors="replace", timeout=timeout, env={**os.environ, **(env or {})},
        )
        if result.returncode:
            raise RuntimeError(f"docker {command[0]} failed: {result.stderr[-1800:]}")
        return (result.stdout + (result.stderr if command[0] == "logs" else "")).strip()

    def require(condition, message):
        if not condition:
            raise RuntimeError(message)

    def query(container, sql):
        return docker(
            "exec", "--env", "PGPASSWORD", container, "psql", "-XAtq",
            "host=database dbname=acceptance_index user=acceptance_indexer "
            "sslmode=verify-full sslrootcert=/runtime-state/postgres/tls/server.crt",
            "-v", "ON_ERROR_STOP=1", "-c", sql, env={"PGPASSWORD": password},
        )

    def ready(container):
        deadline = time.monotonic() + 90
        while time.monotonic() < deadline:
            if docker("inspect", "--format", "{{.State.Status}}", container) != "running":
                raise RuntimeError("PostgreSQL exited: " + docker("logs", container)[-1800:])
            try:
                if query(container, "SELECT 1") == "1":
                    return
            except RuntimeError:
                pass
            time.sleep(0.5)
        raise RuntimeError("PostgreSQL readiness timed out")

    certificate_script = '''
set -eu
openssl req -x509 -nodes -newkey rsa:2048 -days 1 -subj /CN=database \
  -addext subjectAltName=DNS:database -keyout /tmp/key -out /tmp/cert 2>/dev/null
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out /tmp/other 2>/dev/null
openssl x509 -in /tmp/cert -signkey /tmp/key -not_before 20200101000000Z -not_after 20210101000000Z -out /tmp/expired 2>/dev/null
for file in cert key other expired; do
  printf '%s\n' "-----CHAIMIR-CERTIFICATE-BOUNDARY-----"
  cat /tmp/$file
done
'''
    material = docker(
        "run", "--rm", "--network", "none", "--read-only", "--cap-drop", "ALL",
        "--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777,size=16m",
        "--entrypoint", "sh", args.image, "-c", certificate_script,
    ).split("-----CHAIMIR-CERTIFICATE-BOUNDARY-----\n")[1:]
    require(len(material) == 4, "Native OpenSSL did not produce TLS fixtures")
    cert, key, other_key, expired = material
    environment = {
        "POSTGRES_DB": "acceptance_index",
        "POSTGRES_USER": "acceptance_indexer",
        "POSTGRES_PASSWORD": password,
        "POSTGRES_INITDB_ARGS": "--auth-local=scram-sha-256 --auth-host=scram-sha-256 -E UTF8 --locale=C",
        "PGDATA": "/runtime-state/postgres/data",
        "POSTGRES_TLS_CERTIFICATE": cert,
        "POSTGRES_TLS_PRIVATE_KEY": key,
    }
    negative = {
        "missing-certificate": {"POSTGRES_TLS_CERTIFICATE": ""},
        "missing-key": {"POSTGRES_TLS_PRIVATE_KEY": ""},
        "malformed-certificate": {"POSTGRES_TLS_CERTIFICATE": "invalid"},
        "mismatched-key": {"POSTGRES_TLS_PRIVATE_KEY": other_key},
        "expired-certificate": {"POSTGRES_TLS_CERTIFICATE": expired},
    }
    with ExitStack() as cleanup:
        volume = docker("volume", "create", "--label", "chaimir.io/purpose=acceptance", prefix)
        cleanup.callback(docker, "volume", "rm", volume)
        network = docker("network", "create", "--internal", "--label", "chaimir.io/purpose=acceptance", prefix)
        cleanup.callback(docker, "network", "rm", network)

        def start(name, env, persistent=False):
            container = prefix + "-" + name
            command = [
                "run", "--detach", "--name", container,
                "--label", "chaimir.io/purpose=acceptance",
                "--network", network, "--network-alias", "database",
                "--user", "1000:1000", "--read-only", "--cap-drop", "ALL",
                "--security-opt", "no-new-privileges=true", "--memory", "512m", "--cpus", "1",
                "--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777,size=32m",
                "--tmpfs", "/var/run/postgresql:rw,nosuid,nodev,uid=1000,gid=1000,mode=0755,size=16m",
                # Docker inherits the upstream VOLUME; Kubernetes ignores it. Keep it read-only here.
                "--tmpfs", "/var/lib/postgresql:ro,nosuid,nodev,size=1m",
            ]
            if persistent:
                command.extend(["--mount", f"type=volume,source={volume},target=/runtime-state"])
            else:
                command.extend(["--tmpfs", "/runtime-state:rw,nosuid,nodev,uid=1000,gid=1000,mode=0750,size=64m"])
            for name in env:
                command.extend(["--env", name])
            docker(*command, args.image, "-c", "max_connections=50", env=env)
            cleanup.callback(docker, "rm", "--force", "--volumes", container)
            return container

        for name, overrides in negative.items():
            container = start(name, {**environment, **overrides})
            require(docker("wait", container, timeout=25) != "0", f"{name}: invalid TLS accepted")
            logs = docker("logs", container)
            expected = {
                "missing-certificate": "TLS certificate is required",
                "missing-key": "TLS private key is required",
                "malformed-certificate": "certificate",
                "mismatched-key": "do not match",
                "expired-certificate": "certificate has expired",
            }[name]
            require(expected in logs, f"{name}: failure was not the expected TLS rejection")
            require("initdb" not in logs, f"{name}: initialized data before rejecting TLS")
        database = start("initial", environment, persistent=True)
        ready(database)
        require(query(database, "SELECT current_user, current_database(), ssl FROM pg_stat_ssl WHERE pid=pg_backend_pid()") ==
                "acceptance_indexer|acceptance_index|t", "Native TLS or database parameters not honored")
        require(query(database, "SELECT current_setting('server_version_num')::int >= 190000") == "t", "Expected PostgreSQL 19 or later")
        query(database, "CREATE EXTENSION pg_trgm; CREATE EXTENSION btree_gist; "
              "CREATE TABLE acceptance_marker(id integer PRIMARY KEY, value text NOT NULL); "
              "INSERT INTO acceptance_marker VALUES(1, 'preserved')")
        require(docker("exec", database, "id", "-u") == "1000", "Unexpected execution UID")
        require(docker("exec", database, "sh", "-c",
                       "if tr '\\000' '\\n' </proc/1/environ | grep -q '^POSTGRES_TLS_'; then exit 1; fi") == "",
                "TLS material left in the PostgreSQL handoff environment")
        docker("restart", database)
        ready(database)
        require(query(database, "SELECT value FROM acceptance_marker WHERE id=1") == "preserved", "Restart lost data")
        docker("stop", database)
        replacement = start("replacement", environment, persistent=True)
        ready(replacement)
        require(query(replacement, "SELECT value FROM acceptance_marker WHERE id=1") == "preserved", "Container replacement lost data")
        image = json.loads(docker("inspect", replacement))[0]["Image"]
    print(json.dumps({
        "result": "PASS", "image_id": image, "readonly": True, "uid": 1000,
        "native_verify_full_tls": True, "reserved_unicode_password": True,
        "invalid_tls_rejected": list(negative), "indexing_extensions": ["pg_trgm", "btree_gist"],
        "persistent_restart_and_replacement": True, "isolated_resources_removed": True,
    }, ensure_ascii=False))


if __name__ == "__main__":
    main()
