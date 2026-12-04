"""Verify CI image selection and its shared supply-chain inputs without Docker."""

import argparse
import os
from pathlib import Path
import shutil
import subprocess
import tempfile


ROOT = Path(__file__).resolve().parents[2]
SELECTOR = 'deploy/ci/select-service-images.ps1'
LOCK = 'images/image-digests.lock'
TRIVY_LOCK = 'deploy/ci/trivy.env'
TRIVY_KEYS = ('SUPPLY_CHAIN_TRIVY_IMAGE', 'SUPPLY_CHAIN_TRIVY_DB_REPOSITORY', 'SUPPLY_CHAIN_TRIVY_JAVA_DB_REPOSITORY')
BACKEND = ('backend', 'migrate', 'cron')
SERVICES = (*BACKEND, 'frontend')


def check_scan_exceptions(powershell, repo):
    manifest = repo / 'scan-manifest.yaml'
    command = ('$ErrorActionPreference = "Stop"; Import-Module ./images/lib/ImageMetadata.psm1; '
               '(Read-ChaimirImageSupplyChain -ManifestPath scan-manifest.yaml).TrivySkipFiles')
    file = '/usr/lib/example/package.json'
    files = f'  trivy_skip_files:\n    - {file}\n'
    reason = '  trivy_skip_reason: "Individual package metadata is not executable"\n'
    for name, block, expected in (
        ('default scan', '  trivy_required: true\n', []),
        ('valid exception', files + reason, [file]),
        ('multiple paths', reason + files + '    - /second/file\n', [file, '/second/file']),
        ('blank reason', files + '  trivy_skip_reason: " "\n', None),
        ('escaped reason', files + '  trivy_skip_reason: "\\n"\n', None),
        ('missing reason', files, None),
        ('missing files', reason, None),
        ('empty list', '  trivy_skip_files:\n' + reason, None),
        ('glob', files.replace('package.json', '*.json') + reason, None),
        ('relative path', files.replace(file, 'example/package.json') + reason, None),
        ('parent segment', files.replace('/example/', '/../') + reason, None),
        ('duplicate path', files + f'    - {file}\n' + reason, None),
        ('duplicate reason', files + reason * 2, None),
        ('quoted key', files.replace('trivy_skip_files', '"trivy_skip_files"'), None),
        ('nested key', '  scan:\n' + ''.join('  ' + line for line in files.splitlines(keepends=True)), None),
        ('inline block', f'{{trivy_skip_files: [{file}], trivy_skip_reason: "Reason"}}\n', None),
        ('duplicate block', reason + files + 'name: example\nsupply_chain:\n' + reason + files, None),
    ):
        manifest.write_text(('supply_chain: ' if name == 'inline block' else 'supply_chain:\n') + block, encoding='utf-8')
        result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=repo, capture_output=True)
        if expected is None:
            assert result.returncode != 0 and not result.stdout, (name, result)
        else:
            assert result.returncode == 0 and result.stdout.decode().splitlines() == expected, (name, result)
    manifest.write_text('name: example\n', encoding='utf-8')
    result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=repo, capture_output=True)
    assert result.returncode != 0 and not result.stdout, result
    manifest.unlink()
    result = subprocess.run([powershell, '-NoProfile', '-Command', command], cwd=repo, capture_output=True)
    assert result.returncode != 0 and not result.stdout, result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--powershell', default='pwsh')
    args = parser.parse_args()

    with tempfile.TemporaryDirectory(prefix='chaimir-service-images-') as directory:
        repo = Path(directory)
        lock = {name: 'a' for name in (
            'base/go-builder', 'base/runtime-min', 'base/node-builder', 'infra/postgres',
            *(f'service/{service}' for service in SERVICES),
        )}

        def git(*cmd):
            return subprocess.run(['git', *cmd], cwd=repo, check=True, capture_output=True, text=True).stdout.strip()

        def write(path, value='fixture\n'):
            dest = repo / path
            dest.parent.mkdir(parents=True, exist_ok=True)
            dest.write_text(value, encoding='utf-8')

        def write_lock(**changes):
            write(LOCK, ''.join(f'{key} sha256:{value * 64}\n' for key, value in (lock | changes).items() if value))

        def commit(name):
            git('add', '-A')
            git('commit', '--quiet', '--allow-empty', '-m', name)

        git('init', '--quiet')
        git('config', 'user.email', 'fixture@example.invalid')
        git('config', 'user.name', 'Service Image Fixture')
        for path in (SELECTOR, '.dockerignore', 'images/lib/ImageMetadata.psm1', *(
            f'images/service/{service}/{name}' for service in SERVICES for name in ('Dockerfile', 'manifest.yaml')
        )):
            (repo / path).parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / path, repo / path)
        shutil.copytree(ROOT / 'deploy/ci/image-inputs', repo / 'deploy/ci/image-inputs')
        check_scan_exceptions(args.powershell, repo)
        write_lock()
        trivy_inputs = {key: f'example.invalid/{index}@sha256:' + 'a' * 64 for index, key in enumerate(TRIVY_KEYS)}

        def write_trivy_lock(inputs):
            write(TRIVY_LOCK, ''.join(f'{key}={value}\n' for key, value in inputs.items()))

        write_trivy_lock(trivy_inputs)
        write('frontend/apps/web/source.ts')
        write('images/runtime/example/manifest.yaml')
        commit('base')
        base = git('rev-parse', 'HEAD')

        def check(group, expected=(), *, rebuild='', error=None, diff_base=base):
            output = repo / '.git' / 'selector-output'
            output.write_text('', encoding='utf-8')
            # Include the native exit-code propagation appended by GitHub Actions' pwsh runner.
            script = f'./{SELECTOR} -Group $env:GROUP -Base $env:DIFF_BASE -Rebuild $env:REBUILD; exit $LASTEXITCODE'
            result = subprocess.run([args.powershell, '-NoProfile', '-Command', script], cwd=repo,
                                    env=os.environ | {'GITHUB_OUTPUT': str(output), 'GROUP': group,
                                                      'DIFF_BASE': diff_base, 'REBUILD': rebuild}, capture_output=True)
            lines = output.read_text(encoding='utf-8-sig').splitlines()
            if error:
                assert result.returncode != 0 and error.encode() in result.stderr and not lines, (group, result, lines)
                return
            assert result.returncode == 0, result.stderr.decode(errors='replace')
            flags = dict(line.split('=', 1) for line in lines)
            want = {'required': str(bool(expected)).lower()}
            for service in BACKEND if group == 'backend' else ('frontend',):
                want[f'{service}_required'] = str(service in expected).lower()
            if group == 'backend' and expected:
                want['comparison_base'] = git('rev-parse', 'HEAD^1') if rebuild or diff_base in ('', '0' * 40) else diff_base
            assert flags == want, (group, flags, want)

        def scenario(name, *, paths=(), digests=None, trivy=None):
            git('switch', '--quiet', '--detach', base)
            for path in paths:
                write(path)
            if digests is not None:
                write_lock(**digests)
            if trivy is not None:
                write_trivy_lock(trivy)
            commit(name)

        scenario('root context', paths=('.dockerignore',))
        check('backend', BACKEND)
        check('backend', BACKEND, diff_base='')
        check('frontend', ('frontend',), diff_base='0' * 40)
        check('backend', ('cron',), rebuild='cron', diff_base='not-used')
        check('frontend', error='Invalid frontend image rebuild', rebuild='cron')

        commit('second commit in one push')
        check('backend', BACKEND)
        check('backend', ('cron',), rebuild='cron')
        check('backend', diff_base='0' * 40)
        check('backend', error='not a usable commit', diff_base=git('rev-parse', f'{base}^{{tree}}'))

        scenario('front source rename out')
        git('mv', 'frontend/apps/web/source.ts', 'unrelated.ts')
        commit('rename front input')
        check('frontend', ('frontend',))
        check('backend')

        scenario('migrate catalog rename out')
        git('mv', 'images/runtime/example/manifest.yaml', 'manifest.yaml')
        commit('rename catalog input')
        check('backend', ('migrate',))
        check('frontend')

        scenario('cron recipe change')
        cron_recipe = 'images/service/cron/Dockerfile'
        write(cron_recipe, (repo / cron_recipe).read_text(encoding='utf-8') + '\n# revised recipe\n')
        commit('revise cron recipe')
        check('backend', ('cron',))

        scenario('unrelated source and ignored projection', paths=(
            'frontend/source.ts', 'images/service/cron/fixture', 'backend/.env.example', 'backend/vendor/fixture',
        ))
        check('backend')
        check('frontend')

        scenario('specific ignore file')
        write(cron_recipe + '.dockerignore', 'backend/**\n')
        commit('use specific ignore file')
        check('backend', ('cron',))
        specific_base = git('rev-parse', 'HEAD')
        write('.dockerignore', 'new-root-rule\n')
        write('backend/a.go')
        commit('change root ignore and excluded source')
        check('backend', ('backend', 'migrate'), diff_base=specific_base)

        scenario('renamed cron Dockerfile')
        cron_manifest = 'images/service/cron/manifest.yaml'
        old_recipe = 'images/service/cron/Dockerfile'
        new_recipe = 'images/release-recipes/cron.Dockerfile'
        (repo / new_recipe).parent.mkdir()
        git('mv', old_recipe, new_recipe)
        write(cron_manifest, (repo / cron_manifest).read_text(encoding='utf-8').replace(old_recipe, new_recipe))
        commit('select the Dockerfile declared by the manifest')
        check('backend', ('cron',))
        renamed_base = git('rev-parse', 'HEAD')
        write(new_recipe, (repo / new_recipe).read_text(encoding='utf-8') + '\n# New recipe revision\n')
        commit('change only the declared Dockerfile outside the service directory')
        check('backend', ('cron',), diff_base=renamed_base)
        write_lock(**{'infra/postgres': None})
        commit('selected recipe still requires its PostgreSQL digest')
        check('backend', rebuild='cron', error='infra/postgres')

        scenario('shared scan input', paths=('deploy/ci/trivy.yaml',))
        check('backend', BACKEND)
        check('frontend', ('frontend',))

        scenario('shared signing setup', paths=('deploy/ci/setup-image-signing/action.yml',))
        check('backend', BACKEND)
        check('frontend', ('frontend',))

        for path in ('deploy/ci/build-scan-sign-push/selftest.py', 'deploy/requirements-render.txt'):
            scenario('shared image selftest dependency', paths=(path,))
            check('backend', BACKEND)
            check('frontend', ('frontend',))

        for key in TRIVY_KEYS:
            scenario(f'{key} changed', trivy=trivy_inputs | {key: trivy_inputs[key][:-1] + 'b'})
            check('backend', BACKEND)
            check('frontend', ('frontend',))
            check('backend', ('cron',), rebuild='cron')

            scenario(f'{key} missing', trivy={k: v for k, v in trivy_inputs.items() if k != key})
            check('backend', error=key)
            check('frontend', rebuild='frontend', error=key)

            scenario(f'{key} not pinned', trivy=trivy_inputs | {key: 'example.invalid/image:latest'})
            check('frontend', error=key)

        scenario('Trivy lock removed')
        git('rm', '--', TRIVY_LOCK)
        commit('remove scanner lock')
        check('backend', error='trivy.env')

        scenario('deployment proof and unrelated settings only')
        write('deploy/config/chaimir.env', 'PLATFORM_IMAGE_ATTESTATIONS_JSON=[{}]\nGO_MODULE_PROXY=direct\n')
        commit('update environment configuration only')
        check('backend')
        check('frontend')

        scenario('promotion only', digests={'service/backend': 'b', 'service/frontend': 'b'})
        check('backend')
        check('frontend')

        digest = 'sha256:' + 'a' * 64
        entry = f'base/go-builder {digest}'
        scenario('lock comments and blank lines')
        write(LOCK, '# Published digests\n\n' + (repo / LOCK).read_text(encoding='utf-8'))
        commit('add comment and blank line')
        check('backend')
        for name, invalid in (
            ('equals separator', f'base/go-builder={digest}'),
            ('colon separator', f'base/go-builder:{digest}'),
            ('tab separator', f'base/go-builder\t{digest}'),
            ('multiple spaces', f'base/go-builder  {digest}'),
            ('trailing whitespace', entry + ' '),
            ('uppercase image', f'BASE/go-builder {digest}'),
            ('uppercase digest hex', 'base/go-builder sha256:' + 'A' * 64),
            ('duplicate image', entry + '\n' + entry),
        ):
            scenario(f'noncanonical digest lock: {name}')
            canonical = (repo / LOCK).read_text(encoding='utf-8')
            assert canonical.count(entry) == 1
            write(LOCK, canonical.replace(entry, invalid))
            commit(f'write invalid lock: {name}')
            check('backend', rebuild='cron', error=LOCK)

        invalid_base = git('rev-parse', 'HEAD')
        write(LOCK, canonical)
        commit('restore canonical lock after an invalid base')
        check('backend', diff_base=invalid_base, error=LOCK)

        scenario('Go builder and one consumer promoted', digests={'base/go-builder': 'b', 'service/backend': 'b'})
        check('backend', BACKEND)
        check('frontend')

        scenario('Node builder and frontend promoted', digests={'base/node-builder': 'b', 'service/frontend': 'b'})
        check('backend')
        check('frontend', ('frontend',))

        builder_promotion = git('rev-parse', 'HEAD')
        write_lock(**{'base/node-builder': 'b', 'service/frontend': 'c'})
        commit('promote the rebuilt frontend without changing its base')
        check('backend', diff_base=builder_promotion)
        check('frontend', diff_base=builder_promotion)

        scenario('runtime and node builders promoted', digests={'base/runtime-min': 'b', 'base/node-builder': 'b'})
        check('backend', ('backend', 'migrate'))
        check('frontend', ('frontend',))

        scenario('PostgreSQL promoted', digests={'infra/postgres': 'b'})
        check('backend', ('cron',))
        check('frontend')

        scenario('Go builder missing', digests={'base/go-builder': None})
        check('backend', rebuild='cron', error='base/go-builder')
        check('frontend')

        scenario('PostgreSQL removed while cron digest promoted', digests={'infra/postgres': None, 'service/cron': 'b'})
        check('backend', error='infra/postgres')
        check('frontend')

        scenario('PostgreSQL missing', paths=('backend/go.mod',), digests={'infra/postgres': None})
        check('backend', error='infra/postgres')
        check('frontend')
        check('backend', error='not a usable commit', diff_base='0' * 39 + '1')

    print('PASS service image selection and fail-closed dependency checks')


if __name__ == '__main__':
    main()
