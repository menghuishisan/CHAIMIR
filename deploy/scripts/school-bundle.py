"""Create and import a signed offline application release for an existing school cluster."""

import argparse
import hashlib
import json
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile

OVERLAY = 'deploy/overlays/prod-school'
RELEASE_FILES = (
    'LICENSE', 'deploy/README.md', 'deploy/config/chaimir.env', 'deploy/config/kustomization.yaml',
    'deploy/requirements-render.txt', 'images/lib/ImageMetadata.psm1', 'images/image-digests.lock',
    'deploy/scripts/release.sh', 'deploy/scripts/render-school.sh', 'deploy/scripts/verify-overlay-image-lock.ps1',
    'deploy/scripts/ingress-tls-binding.jq', 'deploy/scripts/release-pg-budget.jq', 'deploy/scripts/release-secret-plan.jq',
    'deploy/scripts/check-release-cert-manager.sh', 'deploy/scripts/check-image-policy.sh',
    'deploy/scripts/wait-release-secrets.sh', 'deploy/scripts/wait-tls-secret.sh', 'deploy/scripts/check-tls-certificate.sh',
)


def run(*args, **kwargs):
    return subprocess.run(args, check=True, **kwargs)


def stage_software(root, repo):
    paths = [repo / name for name in RELEASE_FILES]
    # Copy only the resource graph referenced by the shipping overlay. Local school files
    # and unrelated YAML placed beside a manifest never become part of a release.
    import yaml
    directories = [repo / OVERLAY]
    visited = set()
    while directories:
        directory = directories.pop().resolve()
        if directory in visited:
            continue
        directory.relative_to(repo / 'deploy')
        visited.add(directory)
        manifest = directory / 'kustomization.yaml'
        paths.append(manifest)
        definition = yaml.safe_load(manifest.read_bytes())
        for resource in definition.get('resources', []) + definition.get('components', []):
            target = (directory / resource).resolve()
            target.relative_to(repo / 'deploy')
            if target.is_dir():
                directories.append(target)
            else:
                paths.append(target)
    paths.extend((repo / 'images').glob('*/*/manifest.yaml'))
    for source in set(paths):
        relative = source.relative_to(repo)
        if source.resolve() != repo / relative or not source.is_file():
            raise ValueError(f'invalid distribution file: {relative}')
        target = root / relative
        target.parent.mkdir(exist_ok=True, parents=True)
        shutil.copyfile(source, target)


def image_refs(root):
    import yaml
    rendered = run('kubectl', 'kustomize', root / OVERLAY, capture_output=True).stdout
    objects = [json.dumps(doc) for doc in yaml.safe_load_all(rendered) if doc]
    ps = shutil.which('pwsh') or 'powershell'
    result = run(ps, '-NoProfile', '-File', root / 'deploy/scripts/verify-overlay-image-lock.ps1',
                 '-OverlayPath', root / OVERLAY, '-ReleaseImages', input='\n'.join(objects).encode(),
                 stdout=subprocess.PIPE)
    return json.loads(result.stdout)


def check_layout(layout, expected):
    def check(descriptor, manifest):
        digest = descriptor['digest']
        if not re.fullmatch(r'sha256:[0-9a-f]{64}', digest):
            raise ValueError('unsupported OCI digest')
        blob = layout / 'blobs' / 'sha256' / digest[7:]
        with blob.open('rb') as stream:
            if blob.stat().st_size != descriptor['size'] or hashlib.file_digest(stream, 'sha256').hexdigest() != digest[7:]:
                raise ValueError(f'damaged OCI blob: {digest}')
            if manifest:
                stream.seek(0)
                obj = json.load(stream)
                if 'manifests' in obj:
                    for child in obj['manifests']:
                        check(child, True)
                else:
                    for child in [obj['config'], *obj['layers']]:
                        check(child, False)

    descriptors = json.loads((layout / 'index.json').read_bytes())['manifests']
    images = [d['digest'] for d in descriptors if d.get('annotations', {}).get('kind') in
              ('dev.cosignproject.cosign/image', 'dev.cosignproject.cosign/imageIndex')]
    if images != [expected]:
        raise ValueError(f'wrong saved image for {expected}')
    proof_kinds = [item.get('annotations', {}).get('kind') for item in descriptors]
    for proof in ('sigs', 'atts'):
        if proof_kinds.count('dev.cosignproject.cosign/' + proof) != 1:
            raise ValueError(f'missing or ambiguous {proof} for {expected}')
    for descriptor in descriptors:
        check(descriptor, True)


def verify_image(layout, ref, key):
    check_layout(layout, ref.split('@')[1])
    for command, extra in [('verify', []), ('verify-attestation', ['--type', 'cyclonedx'])]:
        run('cosign', command, '--private-infrastructure', '--local-image', '--key', key, *extra, layout,
            stdout=subprocess.DEVNULL)


def publish(args, stage):
    root = stage / 'software'
    stage_software(root, Path(__file__).resolve().parents[2])
    refs = image_refs(root)
    for ref in refs:
        layout = root / 'oci' / ref.split('/', 1)[1].split('@')[0]
        layout.parent.mkdir(parents=True, exist_ok=True)
        run('cosign', 'save', '--dir', layout, ref)
        verify_image(layout, ref, args.image_key)
    (root / 'release.json').write_text(json.dumps({'version': args.version, 'images': refs}, indent=2), 'utf-8')
    package = stage / 'delivery'
    package.mkdir()
    archive = package / 'platform.tar'
    with tarfile.open(archive, 'w') as tar:
        for file in sorted(root.rglob('*')):
            if file.is_file():
                tar.add(file, arcname=file.relative_to(root).as_posix(), recursive=False)
    run('openssl', 'dgst', '-sha256', '-sign', args.signing_key, '-out', package / 'platform.sig', archive)
    package.rename(args.output)


def install(args, stage):
    # Verify and extract the same private copy even when the transport is removable media.
    archive = stage / 'platform.tar'
    shutil.copyfile(args.bundle / 'platform.tar', archive)
    run('openssl', 'dgst', '-sha256', '-verify', args.release_key, '-signature', args.bundle / 'platform.sig', archive)
    root = stage / 'software'
    root.mkdir()
    with tarfile.open(archive, 'r:') as tar:
        seen = set()
        for entry in tar:
            if (not entry.isfile() or entry.name in seen or any(x in ('', '.', '..') for x in entry.name.split('/'))
                    or not re.fullmatch(r'[A-Za-z0-9_./-]+', entry.name)):
                raise ValueError('invalid release member')
            seen.add(entry.name)
            tar.extract(entry, root, filter='data')
    release = json.loads((root / 'release.json').read_bytes())
    refs = image_refs(root)
    if release['images'] != refs:
        raise ValueError('release does not match image lock')
    for ref in refs:
        verify_image(root / 'oci' / ref.split('/', 1)[1].split('@')[0], ref, args.image_key)
    for ref in refs:
        layout = root / 'oci' / ref.split('/', 1)[1].split('@')[0]
        run('cosign', 'load', '--dir', layout, ref)
    shutil.rmtree(root / 'oci')
    root.rename(args.output)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest='action', required=True)
    pack = sub.add_parser('pack')
    pack.add_argument('--version', required=True)
    pack.add_argument('--signing-key', required=True, type=Path)
    receive = sub.add_parser('import')
    receive.add_argument('--bundle', required=True, type=Path)
    receive.add_argument('--release-key', required=True, type=Path)
    for cmd in (pack, receive):
        cmd.add_argument('--image-key', required=True, type=Path)
        cmd.add_argument('--output', required=True, type=Path)
    args = parser.parse_args()
    if args.output.exists():
        parser.error('output already exists')
    with tempfile.TemporaryDirectory(dir=args.output.parent) as temp:
        (publish if args.action == 'pack' else install)(args, Path(temp).resolve())


if __name__ == '__main__':
    main()
