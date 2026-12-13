"""Verify Kubo's native HTTP capabilities and persistence in an internal network."""

import argparse
import json
import secrets
import subprocess
import time
from contextlib import ExitStack


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True, help="Built Kubo image reference")
    parser.add_argument("--client-image", required=True, help="Built workspace image with curl")
    args = parser.parse_args()
    prefix = "chaimir-ipfs-acceptance-" + secrets.token_hex(6)
    content = ("Chaimir Kubo 内容寻址验证\n" + secrets.token_hex(64) + "\n").encode()

    def docker(*command, data=None):
        result = subprocess.run(["docker", *command], input=data, capture_output=True, timeout=90)
        if result.returncode:
            raise RuntimeError(f"docker {command[0]}: " + result.stderr.decode(errors="replace")[-1800:])
        return result.stdout

    def inspect(container):
        return json.loads(docker("inspect", container))[0]

    def require(condition, message):
        if not condition:
            raise RuntimeError(message)

    with ExitStack() as cleanup:
        network = docker("network", "create", "--internal", "--label",
            "chaimir.io/purpose=architecture-validation", prefix).decode().strip()
        cleanup.callback(docker, "network", "rm", network)
        volume = docker("volume", "create", "--label", "chaimir.io/purpose=architecture-validation", prefix).decode().strip()
        cleanup.callback(docker, "volume", "rm", volume)
        client = prefix + "-client"
        storage = prefix + "-storage"
        common = ["--network", network, "--user", "1000:1000", "--read-only", "--cap-drop", "ALL",
            "--security-opt", "no-new-privileges=true", "--label", "chaimir.io/purpose=architecture-validation",
            "--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777,size=32m"]
        docker("run", "--detach", "--name", client, *common, "--memory", "128m", "--cpus", "0.5",
            "--entrypoint", "sh", args.client_image, "-c", "exec sleep 3600")
        cleanup.callback(docker, "rm", "--force", client)

        def start():
            docker("run", "--detach", "--name", storage, "--network-alias", "storage", *common,
                "--memory", "512m", "--cpus", "1", "--volume", volume + ":/runtime-state", args.image)

        def remove_storage():
            if subprocess.run(["docker", "inspect", storage], capture_output=True).returncode == 0:
                docker("rm", "--force", storage)

        cleanup.callback(remove_storage)
        start()

        def http(path, *, method="POST", data=None, options=()):
            return docker("exec", "--interactive", client, "curl", "--silent", "--show-error", "--fail",
                "--max-time", "10", "--request", method, *options, "http://storage:" + path, data=data)

        def ready():
            deadline = time.monotonic() + 90
            while time.monotonic() < deadline:
                require(inspect(storage)["State"]["Running"], "Kubo exited before native API readiness")
                try:
                    return json.loads(http("5001/api/v0/id"))["ID"]
                except RuntimeError:
                    time.sleep(0.5)
            raise RuntimeError("Kubo native API readiness timed out")

        identity = ready()
        version = json.loads(http("5001/api/v0/version"))["Version"]
        config = json.loads(docker("exec", storage, "ipfs", "config", "show"))
        require(config["AutoConf"]["Enabled"] is False and not config["Bootstrap"], "Public discovery remains enabled")
        require(not config["Discovery"]["MDNS"]["Enabled"], "mDNS remains enabled")
        require(not config["Routing"]["DelegatedRouters"] and not config["Ipns"]["DelegatedPublishers"],
            "Delegated public endpoints remain configured")
        add_options = ("--form", "file=@-;filename=content.txt;type=text/plain")
        first = json.loads(http("5001/api/v0/add?pin=true&cid-version=1", data=content, options=add_options))
        cid = first["Hash"]
        duplicate = json.loads(http("5001/api/v0/add?pin=true&cid-version=1", data=content, options=add_options))
        require(cid == duplicate["Hash"], "Identical content produced different CIDs")

        def verify_content():
            require(http("5001/api/v0/cat?arg=" + cid) == content, "Native API content differs")
            require(http("8080/ipfs/" + cid, method="GET") == content, "Gateway content differs")
            pins = json.loads(http("5001/api/v0/pin/ls?arg=" + cid))["Keys"]
            require(pins[cid]["Type"] == "recursive", "Content is not durably pinned")

        verify_content()
        origin_status = docker("exec", client, "curl", "--silent", "--show-error", "--max-time", "10",
            "--output", "/dev/null", "--write-out", "%{http_code}", "--request", "POST",
            "--header", "Origin: https://untrusted.invalid", "http://storage:5001/api/v0/id").decode()
        require(origin_status == "403", "Native API accepted an untrusted Origin")
        docker("restart", "--timeout", "20", storage)
        require(ready() == identity, "Restart changed node identity")
        verify_content()
        docker("rm", "--force", storage)
        start()
        require(ready() == identity, "Container replacement changed node identity")
        verify_content()
        info = inspect(storage)
        require(info["Config"]["User"] == "1000:1000" and info["HostConfig"]["ReadonlyRootfs"],
            "Kubo identity or read-only root differs from its contract")
        require(info["Config"]["Cmd"] == ["daemon"], "Daemon implicitly migrates historical repositories")
        client_info = inspect(client)
        require(not any(mount["Type"] == "volume" for mount in client_info["Mounts"]), "Client received node state")
        result = {"result": "PASS", "image_id": info["Image"], "version": version, "content_cid": cid,
            "native_http_add_deduplicate_cat_pin_and_gateway": True, "untrusted_origin_rejected": True,
            "restart_and_replacement_preserve_identity_content_and_pin": True,
            "public_discovery_disabled": True, "nonroot_readonly_private_state": True}
    result["owned_containers_network_and_volume_removed"] = True
    print(json.dumps(result, ensure_ascii=False))


if __name__ == "__main__":
    main()
