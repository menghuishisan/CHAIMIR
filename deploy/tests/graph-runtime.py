"""Deploy a real subgraph, index chain events, and verify TLS and recovery."""

import argparse
import hashlib
import http.client
import json
from pathlib import Path
import re
import secrets
import subprocess
import time
from contextlib import ExitStack
from urllib.error import URLError
from urllib.request import Request, urlopen

import yaml


REPO = Path(__file__).resolve().parents[2]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for component in ("graph", "database", "ipfs", "chain", "observer"):
        parser.add_argument("--" + component + "-image", required=True)
    parser.add_argument("--subgraph-build", type=Path,
        default=Path(__file__).resolve().parent / "fixtures/graph-subgraph/build")
    parser.add_argument("--evidence-dir", type=Path, required=True)
    args = parser.parse_args()
    build = args.subgraph_build.resolve()
    document = yaml.safe_load((build / "subgraph.yaml").read_text(encoding="utf-8"))
    args.evidence_dir.mkdir(parents=True, exist_ok=True)
    prefix = "chaimir-graph-acceptance-" + secrets.token_hex(6)
    password = secrets.token_hex(20) + ':@/?#%+&=! 中文 "\\'
    poi_token = secrets.token_hex(32)
    deployment_key = secrets.token_hex(32)
    containers = {}
    result = {"result": "RUNNING"}

    def redact(value):
        for secret in (password, poi_token, deployment_key):
            value = value.replace(secret, "[redacted]")
        return re.sub(r"postgres(?:ql)?://[^\s@]+@", "postgresql://[redacted]@", value)

    def docker(*command, data=None):
        try:
            completed = subprocess.run(["docker", *command], input=data, capture_output=True,
                text=True, encoding="utf-8", errors="replace", timeout=120)
        except subprocess.TimeoutExpired:
            raise RuntimeError("docker " + command[0] + " timed out") from None
        if completed.returncode:
            raise RuntimeError("docker " + command[0] + ": " + redact(completed.stderr[-2000:]))
        return completed.stdout + (completed.stderr if command[0] == "logs" else "")

    def require(condition, message):
        if not condition:
            raise RuntimeError(message)

    def inspect(name):
        return json.loads(docker("inspect", containers[name]))[0]

    def request(url, value=None, *, content_type="application/json"):
        body = value if isinstance(value, bytes) else json.dumps(value).encode() if value is not None else None
        with urlopen(Request(url, data=body, headers={"Content-Type": content_type}), timeout=15) as response:
            return json.load(response)

    def wait(check, label, seconds=180, running=()):
        deadline = time.monotonic() + seconds
        last_error = None
        while time.monotonic() < deadline:
            for name in running:
                require(inspect(name)["State"]["Running"], name + " exited before " + label)
            try:
                value = check()
                if value:
                    return value
            except (URLError, TimeoutError, ConnectionError, http.client.RemoteDisconnected) as error:
                last_error = error
            time.sleep(0.5)
        raise RuntimeError(label + " timed out: " + redact(str(last_error)))

    def native_spec(image):
        manifest = yaml.safe_load((REPO / "images/infra" / image / "manifest.yaml").read_text(encoding="utf-8"))
        spec = manifest["infra"]["resource_spec"]["components"][0]
        return spec, {entry["name"]: entry["value"] for entry in spec.get("env", [])}

    images = {name: json.loads(docker("image", "inspect", getattr(args, name + "_image")))[0]["Id"]
        for name in ("graph", "database", "ipfs", "chain", "observer")}
    result["images"] = images
    try:
        with ExitStack() as cleanup:
            network = docker("network", "create", "--internal", "--label",
                "chaimir.io/purpose=architecture-validation", prefix).strip()
            cleanup.callback(docker, "network", "rm", network)
            external = docker("network", "create", "--label", "chaimir.io/purpose=architecture-validation",
                prefix + "-observer").strip()
            cleanup.callback(docker, "network", "rm", external)
            volumes = {}
            for name in ("database", "ipfs", "chain"):
                volumes[name] = docker("volume", "create", "--label", "chaimir.io/purpose=architecture-validation",
                    prefix + "-" + name).strip()
                cleanup.callback(docker, "volume", "rm", volumes[name])

            def capture(name, container):
                try:
                    logs = docker("logs", "--tail", "1500", container)
                    (args.evidence_dir / (name + ".log")).write_text(redact(logs), encoding="utf-8")
                except RuntimeError:
                    # A replaced disposable container may already be gone; its
                    # pre-removal capture was written by the caller.
                    return

            def start(name, env=None, extra=(), command=(), net=None):
                container = prefix + "-" + name
                flags = ["run", "--detach", "--pull", "never", "--name", container,
                    "--label", "chaimir.io/purpose=architecture-validation", "--network", net or network,
                    "--network-alias", name, "--user", "1000:1000", "--read-only", "--cap-drop", "ALL",
                    "--security-opt", "no-new-privileges=true", "--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777,size=128m"]
                for key, value in (env or {}).items():
                    flags += ["--env", key + "=" + value]
                docker(*flags, *extra, images[name], *command)
                if name not in containers:
                    containers[name] = container
                    cleanup.callback(docker, "rm", "--force", container)
                    cleanup.callback(capture, name, container)
                return container

            material = docker("run", "--rm", "--pull", "never", "--network", "none", "--read-only",
                "--tmpfs", "/tmp:rw,mode=1777,size=16m", "--entrypoint", "sh", images["database"], "-c",
                "openssl req -x509 -nodes -newkey rsa:2048 -days 1 -subj /CN=database "
                "-addext subjectAltName=DNS:database -keyout /tmp/key -out /tmp/cert 2>/dev/null && cat /tmp/cert /tmp/key")
            certificate, key = material.split("-----BEGIN PRIVATE KEY-----")
            database_spec, database_env = native_spec("postgres-graph")
            database_env.update({"POSTGRES_PASSWORD": password, "POSTGRES_TLS_CERTIFICATE": certificate,
                "POSTGRES_TLS_PRIVATE_KEY": "-----BEGIN PRIVATE KEY-----" + key})
            database_flags = ("--memory", "1g", "--cpus", "1", "--volume", volumes["database"] + ":/runtime-state",
                "--tmpfs", "/var/run/postgresql:rw,uid=1000,gid=1000,mode=0755,size=16m")
            database = start("database", database_env, database_flags, tuple(database_spec.get("args", [])))

            def sql(query, sslmode="require", *, check=True):
                try:
                    completed = subprocess.run(["docker", "exec", "--env", "PGPASSWORD=" + password,
                        "--env", "PGSSLMODE=" + sslmode, database, "psql", "-h", "127.0.0.1", "-U",
                        database_env["POSTGRES_USER"], "-d", database_env["POSTGRES_DB"], "-XAtq", "-v",
                        "ON_ERROR_STOP=1", "-c", query], capture_output=True, text=True, encoding="utf-8", timeout=30)
                except subprocess.TimeoutExpired:
                    raise RuntimeError("PostgreSQL command timed out") from None
                if completed.returncode:
                    if not check:
                        return False
                    raise RuntimeError("PostgreSQL: " + redact(completed.stderr[-1500:]))
                return completed.stdout.strip()

            wait(lambda: sql("SELECT 1", check=False) == "1", "database readiness", running=("database",))
            chain = start("chain", {"CHAIMIR_RUNTIME_RPC_PORT": "8545", "CHAIMIR_CHAIN_STATE_DIR": "/runtime-state",
                "CHAIMIR_CHAIN_RPC_URL": "http://127.0.0.1:8545", "CHAIMIR_EVM_DEPLOYER_PRIVATE_KEY": deployment_key},
                ("--memory", "1g", "--cpus", "1", "--volume", volumes["chain"] + ":/runtime-state"))
            ipfs = start("ipfs", extra=("--memory", "512m", "--cpus", "1", "--volume", volumes["ipfs"] + ":/runtime-state"))
            _, graph_env = native_spec("thegraph-node")
            graph_env.update({"CHAIMIR_GRAPH_RPC_URL": "http://chain:8545",
                "CHAIMIR_GRAPH_POSTGRES_ADDRESS": "database:5432", "CHAIMIR_GRAPH_IPFS_ADDRESS": "http://ipfs:5001",
                "POSTGRES_PASSWORD": password, "GRAPH_POI_ACCESS_TOKEN": poi_token})
            graph = start("graph", graph_env, ("--memory", "2g", "--cpus", "2"))

            envoy = {"static_resources": {"listeners": [], "clusters": []}}
            published = []
            for host, port in (("ipfs", 5001), ("graph", 8000), ("graph", 8020), ("graph", 8030), ("chain", 8545)):
                name = host + str(port)
                published += ["--publish", "127.0.0.1::" + str(port)]
                envoy["static_resources"]["listeners"].append({"name": name,
                    "address": {"socket_address": {"address": "0.0.0.0", "port_value": port}},
                    "filter_chains": [{"filters": [{"name": "envoy.filters.network.tcp_proxy", "typed_config": {
                        "@type": "type.googleapis.com/envoy.extensions.filters.network.tcp_proxy.v3.TcpProxy",
                        "stat_prefix": name, "cluster": name}}]}]})
                envoy["static_resources"]["clusters"].append({"name": name, "type": "STRICT_DNS", "connect_timeout": "2s",
                    "load_assignment": {"cluster_name": name, "endpoints": [{"lb_endpoints": [{"endpoint": {
                        "address": {"socket_address": {"address": host, "port_value": port}}}}]}]}})
            observer = start("observer", extra=(*published, "--memory", "128m", "--cpus", "0.5",
                "--entrypoint", "/usr/local/bin/envoy"), command=("--config-yaml", json.dumps(envoy),
                "--concurrency", "1", "--disable-hot-restart", "--log-level", "warning"), net=external)
            docker("network", "connect", network, observer)
            endpoints = {port: "http://" + docker("port", observer, str(port) + "/tcp").strip()
                for port in (5001, 8000, 8020, 8030, 8545)}

            def rpc(port, method, params):
                item = request(endpoints[port], {"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
                require("error" not in item and "result" in item, "Native RPC rejected " + method + ": " + str(item))
                return item["result"]

            def action(name, value):
                return json.loads(docker("exec", "--interactive", chain, "/usr/local/bin/chaimir-geth-adapter",
                    name, data=json.dumps(value)))

            wait(lambda: rpc(8545, "eth_chainId", []), "chain readiness", running=("chain",))
            indexing = endpoints[8030] + "/graphql"
            wait(lambda: request(indexing, {"query": "{ indexingStatuses { subgraph } }"}).get("data"),
                "Graph native index API readiness", seconds=240, running=("graph", "database", "ipfs"))
            print("Native Graph, TLS database, Kubo and chain are ready", flush=True)
            topic = rpc(8545, "web3_sha3", ["0x" + b"Ping(uint256)".hex()])
            runtime = "6000356000527f" + topic[2:] + "60206000a100"
            size = format(len(bytes.fromhex(runtime)), "02x")
            deployed = action("deploy", {"bytecode": "0x60" + size + "600c60003960" + size + "6000f3" + runtime})
            contract = deployed["contract_address"]
            document["dataSources"][0]["source"]["address"] = contract

            def upload(content, filename):
                boundary = "chaimir" + secrets.token_hex(16)
                body = ("--" + boundary + '\r\nContent-Disposition: form-data; name="file"; filename="' + filename
                    + '"\r\nContent-Type: application/octet-stream\r\n\r\n').encode() + content + ("\r\n--" + boundary + "--\r\n").encode()
                added = request(endpoints[5001] + "/api/v0/add?pin=true", body,
                    content_type="multipart/form-data; boundary=" + boundary)
                return {"/": "/ipfs/" + added["Hash"]}

            def upload_file(relative):
                path = (build / relative.replace("\\", "/")).resolve()
                require(path.is_relative_to(build), "Compiled subgraph references a file outside its build directory")
                return upload(path.read_bytes(), path.name)

            schema = document["schema"]
            schema["file"] = upload_file(schema["file"])
            mapping = document["dataSources"][0]["mapping"]
            for abi in mapping["abis"]:
                abi["file"] = upload_file(abi["file"])
            wasm = (build / mapping["file"].replace("\\", "/")).resolve()
            require(wasm.is_relative_to(build), "Mapping is outside its build directory")
            result["mapping_sha256"] = hashlib.sha256(wasm.read_bytes()).hexdigest()
            mapping["file"] = upload_file(mapping["file"])
            cid = upload(yaml.safe_dump(document, sort_keys=False).encode(), "subgraph.yaml")["/"].removeprefix("/ipfs/")
            rpc(8020, "subgraph_create", {"name": "school/probe"})
            rpc(8020, "subgraph_deploy", {"name": "school/probe", "ipfs_hash": cid})
            graphql = endpoints[8000] + "/subgraphs/name/school/probe"

            def rows():
                response = request(graphql, {"query": "{ pingEvents(orderBy: blockNumber) { value blockNumber transactionHash } }"})
                return (response.get("data") or {}).get("pingEvents", [])

            first = action("tx", {"to": contract, "data": "0x" + format(7, "064x")})
            wait(lambda: rows() and rows()[0]["value"] == "7", "first real event indexing", running=("graph",))
            large_value = (1 << 200) + 9007199254740993
            large_event = action("tx", {"to": contract, "data": "0x" + format(large_value, "064x")})
            wait(lambda: len(rows()) == 2 and rows()[1]["value"] == str(large_value),
                "large integer indexing precision", running=("graph",))
            identity = request(endpoints[5001] + "/api/v0/id", {})["ID"]
            docker("restart", "--timeout", "20", ipfs)
            wait(lambda: request(endpoints[5001] + "/api/v0/id", {})["ID"] == identity, "Kubo restart")
            docker("restart", "--timeout", "20", graph)
            wait(lambda: len(rows()) == 2 and rows()[1]["value"] == str(large_value),
                "Graph restart and numeric precision recovery", running=("graph",))
            second = action("tx", {"to": contract, "data": "0x" + format(42, "064x")})
            wait(lambda: len(rows()) == 3 and rows()[2]["value"] == "42", "new event after recovery", running=("graph",))
            status = request(indexing, {"query": "{ indexingStatuses { subgraph health fatalError { message } chains { network latestBlock { number } } } }"})
            require(status["data"]["indexingStatuses"][0]["health"] == "healthy", "Subgraph is not healthy")
            tls = sql("SELECT count(*) > 0 AND bool_and(ssl) FROM pg_stat_ssl JOIN pg_stat_activity USING(pid) "
                "WHERE datname='graph' AND client_addr IS NOT NULL AND pid <> pg_backend_pid()")
            require(tls == "t", "A Graph database connection is missing TLS")
            security = {}
            for name in ("graph", "ipfs", "database", "chain"):
                info = inspect(name)
                require(info["Config"]["User"] == "1000:1000" and info["HostConfig"]["ReadonlyRootfs"],
                    name + " differs from its identity or read-only contract")
                security[name] = {"user": info["Config"]["User"], "readonly": info["HostConfig"]["ReadonlyRootfs"]}
            require(not any(mount["Type"] == "volume" for mount in inspect("graph")["Mounts"]), "Graph has an unused local state volume")
            result.update({"native_subgraph_deployment": True, "subgraph_cid": cid,
                "transaction_hashes": [first["tx_hash"], large_event["tx_hash"], second["tx_hash"]],
                "graphql_values": [row["value"] for row in rows()], "large_integer_exact_across_restart": str(large_value),
                "native_indexing_status": status, "postgres_tls_reserved_unicode_password": True,
                "ipfs_restart_preserves_identity": True, "graph_restart_preserves_index_and_new_events": True,
                "nonroot_readonly": security, "graph_has_no_local_state_volume": True})
            print("Actual events and a 200-bit integer indexed across restarts; all Graph database connections use TLS", flush=True)

            # This disposable counterexample bypasses only the provider entrypoint to offer plaintext PostgreSQL.
            capture("database-tls", database)
            docker("rm", "--force", database)
            start("database", database_env, (*database_flags, "--entrypoint", "postgres"),
                ("-D", database_env["PGDATA"], "-c", "listen_addresses=*", "-c", "ssl=off"))
            wait(lambda: sql("SELECT 1", sslmode="disable", check=False) == "1", "plaintext counterexample readiness", running=("database",))
            docker("restart", "--timeout", "20", graph)

            def refused_tls():
                logs = docker("logs", "--since", "1m", graph).lower()
                return any(message in logs for message in ("error performing tls handshake",
                    "server does not support tls", "server does not support ssl"))

            wait(refused_tls, "Graph plaintext database refusal", seconds=45)
            try:
                unexpected = request(indexing, {"query": "{ indexingStatuses { subgraph } }"})
            except (URLError, TimeoutError, ConnectionError, http.client.RemoteDisconnected):
                unexpected = None
            require(not unexpected or not unexpected.get("data"), "Graph became ready against a plaintext database")
            require(sql("SELECT count(*) FROM pg_stat_activity WHERE datname='graph' AND client_addr IS NOT NULL "
                "AND pid <> pg_backend_pid()", sslmode="disable") == "0", "Graph authenticated over plaintext")
            result["plaintext_database_authentication_proven_and_graph_tls_refusal"] = True
            result["result"] = "PASS"
        result["owned_containers_networks_and_volumes_removed"] = True
    except Exception as error:
        result.update({"result": "FAIL", "error": redact(str(error))})
        raise
    finally:
        (args.evidence_dir / "result.json").write_text(json.dumps(result, ensure_ascii=False, indent=2), encoding="utf-8")
    print(json.dumps(result, ensure_ascii=False), flush=True)


if __name__ == "__main__":
    main()
