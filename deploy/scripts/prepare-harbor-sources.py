"""Materialize the three locked source trees and build the Harbor bootstrap OCI layouts."""

import argparse
import json
import os
import re
import subprocess
import tempfile
import time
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
        timestamp = run("show", "-s", "--format=%ct", pin["commit"])
    print(f"{name} tree={pin['tree']}", flush=True)
    return timestamp


def compile_binaries(stage, lock, trivy_version):
    harbor = stage / 'harbor'
    photon = harbor / 'make/photon'
    build = lock['build']
    version = 'v' + lock['chart']['application_version']
    if (harbor / 'VERSION').read_text().strip() != version:
        raise ValueError('Harbor source and chart versions differ')
    env = os.environ | dict(GOWORK='off', GOENV='off', GOFLAGS='', GOTOOLCHAIN='local',
                            GOMAXPROCS='4', GOSUMDB='sum.golang.org', GONOSUMDB='none')
    if subprocess.check_output(['go', 'env', 'GOVERSION'], env=env, text=True).strip() != build['go']:
        raise ValueError(f"Harbor requires {build['go']}")
    print('Generating Harbor REST API', flush=True)
    subprocess.run(['go', 'run', 'github.com/go-swagger/go-swagger/cmd/swagger@' + build['swagger'],
                    'generate', 'server', '--quiet', '--template-dir=tools/swagger/templates', '--exclude-main',
                    '--additional-initialism=CVE', '--additional-initialism=GC', '--additional-initialism=OIDC',
                    '-f', 'api/v2.0/swagger.yaml', '-A', 'harbor', '--target', 'src/server/v2.0'],
                   cwd=harbor, env=env, check=True, timeout=900)
    env.update(GOOS='linux', GOARCH='amd64', GOAMD64='v1', CGO_ENABLED='0')
    pins = lock['sources']
    pkg = 'github.com/goharbor/harbor/src/pkg/version'
    adapter = pins['harbor-scanner-trivy']['commit']
    registry = build['registry_version']
    binaries = [
        ('./core', 'core/harbor_core', f"-X {pkg}.GitCommit={pins['harbor']['commit'][:8]} -X {pkg}.ReleaseVersion={version}"),
        ('./jobservice', 'jobservice/harbor_jobservice', ''),
        ('./cmd/registry', 'registry/binary/registry',
         f'-X github.com/docker/distribution/version.Version={registry}'),
        ('./registryctl', 'registryctl/harbor_registryctl', ''),
        ('./cmd/scanner-trivy', 'trivy-adapter/binary/scanner-trivy',
         f"-X main.version={build['adapter_version'][1:]} -X main.commit={adapter}"),
    ]
    modules = {'./cmd/registry': harbor / 'src/distribution', './cmd/scanner-trivy': stage / 'harbor-scanner-trivy'}
    for package, relative, flags in binaries:
        print(f'Building {package}', flush=True)
        directory = modules.get(package, harbor / 'src')
        output = photon / relative
        output.parent.mkdir(exist_ok=True)
        subprocess.run(['go', 'build', '-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags',
                        '-s -w ' + flags, '-o', str(output), package], cwd=directory, env=env, check=True, timeout=1800)
    (photon / 'prepare/versions').write_text(
        f'VERSION_TAG: {version}\nREGISTRY_VERSION: {registry}\nTRIVY_VERSION: v{trivy_version}\n'
        f"TRIVY_ADAPTER_VERSION: {build['adapter_version']}\n", encoding='ascii', newline='\n')


def dockerfile(harbor, component, build, scanner, epoch):
    name = {'database': 'db', 'trivy': 'trivy-adapter'}.get(component, component)
    directory = harbor / 'make/photon' / name
    base = (directory / 'Dockerfile.base').read_text(encoding='utf-8-sig')
    recipe = (directory / 'Dockerfile').read_text()
    # Inline the verified base stage so a local tag cannot replace it between builds.
    target = 'FROM ${harbor_base_namespace}/harbor-' + name + '-base:${harbor_base_image_version}'
    before, sep, after = recipe.partition(target)
    if not sep:
        raise ValueError(f'Unexpected upstream recipe for {component}')
    prefix = ''
    if component == 'portal':
        prefix = before[before.index('FROM ${NODE}'):].replace('FROM ${NODE} as', f"FROM {build['node']} AS")
        script = harbor / 'src/portal/scripts/generate-build-timestamp.js'
        contents = script.read_text()
        stamp = 'new Date().getTime()'
        if contents.count(stamp) != 1:
            raise ValueError('Unexpected portal build timestamp source')
        script.write_text(contents.replace(stamp, epoch + '000'), newline='\n')
    elif component == 'trivy':
        prefix = f'FROM {scanner} AS scannercli\n'
        after = after.replace('COPY ./make/photon/trivy-adapter/binary/trivy ',
                              'COPY --from=scannercli /usr/local/bin/trivy ')
    return (prefix + base + '\n' + after).encode()


def build_layouts(stage, lock, output, run_id, scanner, epoch):
    if not re.fullmatch(r'aquasec/trivy@sha256:[a-f0-9]{64}', scanner):
        raise ValueError('Invalid Trivy image')
    version = subprocess.check_output(['docker', 'run', '--rm', '--network=none', scanner, '--version'],
                                      text=True, timeout=120).splitlines()[0].removeprefix('Version: ')
    if not re.fullmatch(r'\d+\.\d+\.\d+', version):
        raise ValueError('Invalid Trivy version')
    compile_binaries(stage, lock, version)
    harbor = stage / 'harbor'
    for item in lock['topology']['components']:
        name = item['id']
        ref = f'docker.io/library/chaimir-harbor-bootstrap:b-{run_id}-{name}'
        recipe = dockerfile(harbor, name, lock['build'], scanner, epoch)
        metadata = output / f'{name}.json'
        args = ['docker', 'buildx', 'build', '--platform', lock['platform'], '--progress=plain',
                '--tag', ref,
                '--provenance=false', '--metadata-file', str(metadata), '--build-arg', f'SOURCE_DATE_EPOCH={epoch}',
                '--label', f"org.opencontainers.image.revision={lock['sources']['harbor']['commit']}",
                '--label', f'io.chaimir.harbor.component={name}']
        if name == 'trivy':
            args.extend(['--build-arg', f'trivy_version=v{version}'])
        print(f'Exporting {name}', flush=True)
        for attempt in range(3):
            with tempfile.TemporaryDirectory(dir=output, prefix=f'.{name}-') as scratch:
                dest = Path(scratch) / name
                export = f'type=oci,tar=false,dest={dest},rewrite-timestamp=true'
                result = subprocess.run([*args, '--output', export, '-f', '-', '.'], cwd=harbor, input=recipe,
                                        timeout=1800, env=os.environ | {'BUILDX_GIT_INFO': 'false'})
                if result.returncode == 0:
                    dest.rename(output / name)
                    break
                if attempt == 2:
                    result.check_returncode()
                time.sleep(5 * (attempt + 1))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--lock', type=Path, default=CHART / 'bootstrap.lock.json')
    parser.add_argument('--output', type=Path)
    parser.add_argument('--scanner')
    args = parser.parse_args()
    lock = json.loads(args.lock.read_bytes())
    pins = lock['sources']
    if pins.keys() != SOURCES.keys() or lock['platform'] != 'linux/amd64':
        raise ValueError('Unexpected Harbor build inputs')
    base = DEPLOY.parent / '.tmp/harbor-bootstrap'
    if base.resolve() != base:
        raise ValueError('Harbor build directory must be inside the checkout')
    base.mkdir(parents=True, exist_ok=True)
    if args.output:
        output = args.output.resolve(strict=True)
        run = re.fullmatch(r'\.staging-([0-9a-f]{32})', output.parents[1].name)
        if (not run or not output.is_relative_to(base) or output.parts[-2:] != ('oci', 'components')
                or any(output.iterdir()) or not args.scanner):
            raise ValueError('Expected an empty staged Harbor OCI directory and scanner')
    with tempfile.TemporaryDirectory(dir=base, prefix='sources-') as temp:
        stage = Path(temp)
        times = {name: prepare(name, pins[name], stage / path) for name, path in SOURCES.items()}
        for script in (stage / 'harbor/make/photon').rglob('*.sh'):
            if b'\r\n' in script.read_bytes():
                raise ValueError(f'Unexpected CRLF in {script}')
        if args.output:
            build_layouts(stage, lock, output, run[1], args.scanner, times['harbor'])


if __name__ == '__main__':
    main()
