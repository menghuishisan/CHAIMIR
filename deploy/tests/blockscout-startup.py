"""Check native Blockscout release initialization under a large nofile limit."""

import argparse
import json
import os
from pathlib import Path
import secrets
import subprocess

import yaml


ROOT = Path(__file__).resolve().parents[2]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True, help="Built Blockscout image reference")
    args = parser.parse_args()
    manifest = yaml.safe_load((ROOT / "images/tool/blockscout/manifest.yaml").read_text(encoding="utf-8"))
    config = {entry["name"]: entry["value"] for entry in manifest["tool"]["resource_spec"]["components"][0]["env"]}
    config.update({
        "DATABASE_URL": "postgresql://postgres:probe@127.0.0.1:5432/probe?sslmode=require",
        "SECRET_KEY_BASE": secrets.token_hex(64),
    })
    prefix = "chaimir-blockscout-startup-" + secrets.token_hex(6)

    def docker(*command, env=None, timeout=40):
        return subprocess.run(["docker", *command], capture_output=True, text=True, encoding="utf-8",
            errors="replace", timeout=timeout, env={**os.environ, **(env or {})})

    def inspect(name):
        result = docker("inspect", name)
        if result.returncode:
            raise RuntimeError(result.stderr[-1800:])
        return json.loads(result.stdout)[0]

    code = '''
    :disabled = Application.fetch_env!(:tzdata, :autoupdate)
    {:ok, _} = Application.ensure_all_started(:tzdata)
    {:ok, local_time} = DateTime.now("Asia/Shanghai", Tzdata.TimeZoneDatabase)
    28800 = local_time.utc_offset
    65536 = :erlang.system_info(:port_limit)
    IO.puts("CHAIMIR_STARTUP=" <> Jason.encode!(%{
      port_limit: :erlang.system_info(:port_limit),
      schedulers_online: :erlang.system_info(:schedulers_online),
      beam_memory_bytes: :erlang.memory(:total),
      bundled_timezone: true
    }))
    '''
    results = []
    for name, bounded in ((prefix + "-bounded", True), (prefix + "-negative", False)):
        variables = config if bounded else {**config, "ERL_FLAGS": ""}
        command = ["run", "--name", name, "--label", "chaimir.io/purpose=architecture-validation",
            "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges=true",
            "--cpus", "2", "--memory", "256m", "--memory-swap", "256m",
            "--ulimit", "nofile=1073741816:1073741816",
            "--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777,size=32m", "--entrypoint", "/app/bin/blockscout"]
        for key in variables:
            command.extend(["--env", key])
        try:
            process = docker(*command, args.image, "eval", code, env=variables)
            info = inspect(name)
            if bounded:
                if process.returncode:
                    raise RuntimeError("Bounded native release failed: " + (process.stdout + process.stderr)[-2500:])
                line = next((line for line in process.stdout.splitlines() if line.startswith("CHAIMIR_STARTUP=")), None)
                if line is None:
                    raise RuntimeError("Native release did not return startup evidence")
                evidence = json.loads(line.split("=", 1)[1])
                if not 0 < evidence["schedulers_online"] <= 2 or evidence["beam_memory_bytes"] >= 256 * 1024 ** 2:
                    raise RuntimeError("Native release exceeded declared diagnostic resources")
                if info["Config"]["User"] != "1000:1000" or not info["HostConfig"]["ReadonlyRootfs"]:
                    raise RuntimeError("Native release did not run with the declared identity and read-only root")
                results.append({"case": "bounded", "image_id": info["Image"], **evidence})
            else:
                if process.returncode != 137 or not info["State"]["OOMKilled"]:
                    raise RuntimeError("Unbounded port-table counterexample did not trigger the expected cgroup OOM")
                results.append({"case": "unbounded", "expected_cgroup_oom": True})
        finally:
            cleanup = docker("rm", "--force", "--volumes", name)
            if cleanup.returncode:
                raise RuntimeError("Owned startup container cleanup failed: " + cleanup.stderr[-1200:])
    print(json.dumps({"result": "PASS", "nofile": 1073741816, "memory_limit_bytes": 256 * 1024 ** 2,
        "cases": results, "isolated_containers_removed": True}, ensure_ascii=False))


if __name__ == "__main__":
    main()
