"""Materialize the three locked source trees for a Harbor candidate build."""

import json
import re
import subprocess
import tempfile
from pathlib import Path


DEPLOY = Path(__file__).resolve().parents[1]
CHART = DEPLOY / "charts/harbor"
SOURCES = {
    "harbor": "harbor",
    "distribution": "harbor/src/distribution",
    "harbor-scanner-trivy": "harbor-scanner-trivy",
}


def prepare(name, pin, destination):
    if any(not re.fullmatch("[0-9a-f]{40}", pin[key]) for key in ("commit", "tree")):
        raise ValueError(f"Invalid source pin for {name}")
    destination.mkdir()
    with tempfile.TemporaryDirectory(dir=destination.parent, prefix=".git-") as metadata:
        git = ["git", "-c", "core.autocrlf=false", "-c", "core.eol=lf",
               f"--git-dir={metadata}", f"--work-tree={destination}"]

        def run(*args):
            return subprocess.check_output([*git, *args], cwd=destination, timeout=300).strip().decode()

        run("init", "--quiet")
        run("fetch", "--quiet", "--no-tags", "--depth=1", f"https://github.com/goharbor/{name}.git", pin["commit"])
        run("read-tree", pin["commit"])
        run("apply", "--cached", "--whitespace=error", str(CHART / f"{name}.patch"))
        if run("write-tree") != pin["tree"]:
            raise ValueError(f"Patched source tree differs from lock for {name}")
        run("checkout-index", "--all")
    print(f"{name} tree={pin['tree']}")


def main():
    pins = json.loads((CHART / "bootstrap.lock.json").read_bytes())["candidate_sources"]
    if pins.keys() != SOURCES.keys():
        raise ValueError("Unexpected Harbor candidate source set")
    base = DEPLOY.parent / ".tmp/harbor-bootstrap"
    if base.resolve() != base:
        raise ValueError("Harbor build directory must be inside the checkout")
    base.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=base, prefix="sources-") as temp:
        stage = Path(temp)
        for name, path in SOURCES.items():
            prepare(name, pins[name], stage / path)
        for script in (stage / "harbor/make/photon").rglob("*.sh"):
            if b"\r\n" in script.read_bytes():
                raise ValueError(f"Unexpected CRLF in {script}")


if __name__ == "__main__":
    main()
