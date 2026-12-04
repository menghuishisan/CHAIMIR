"""Render two independent schools from the exact software selected for distribution."""

import hashlib
import json
from pathlib import Path
import runpy
import shutil
import subprocess
import tempfile

import yaml


ROOT = Path(__file__).resolve().parents[2]
bundle = runpy.run_path(str(ROOT / 'deploy/scripts/school-bundle.py'))


def render(root, profile, tenant):
    app = f'learn.school-{tenant}.example'
    tool = f'tools.school-{tenant}.example'
    profile.write_text(json.dumps(dict(tenantId=tenant, appHost=app, toolHost=tool)), 'utf-8')
    result = subprocess.run([shutil.which('bash'), 'deploy/scripts/render-school.sh', profile.as_posix()], cwd=root,
                            stdout=subprocess.PIPE, check=True)
    docs = list(yaml.safe_load_all(result.stdout))
    ingresses = [doc for doc in docs if doc['kind'] == 'Ingress']
    assert {doc['metadata']['name'] for doc in ingresses} == {'chaimir', 'chaimir-public-deny'}
    for doc in ingresses:
        assert [rule['host'] for rule in doc['spec']['rules']] == [app, tool]
        assert doc['spec']['tls'][0]['hosts'] == [app, tool]
    configs = {doc['metadata']['namespace']: doc for doc in docs if doc['kind'] == 'ConfigMap'
               and doc['metadata'].get('labels', {}).get('chaimir.io/generated-config') == 'true'}
    assert set(configs) == {'chaimir-system', 'chaimir-data'}
    for doc in configs.values():
        data = doc['data']
        assert data['DEPLOY_MODE'] == 'school' and data['SCHOOL_TENANT_ID'] == str(tenant)
        assert data['DOCKER_RUNTIME_APP_ORIGIN'] == data['IDENTITY_SSO_ALLOWED_SERVICE_ORIGINS'] == f'https://{app}'
        assert data['SANDBOX_TOOL_ORIGIN'] == f'https://{tool}'
    images = {}
    for doc in docs:
        spec = doc.get('spec', {})
        pod = spec.get('jobTemplate', {}).get('spec', spec).get('template', {}).get('spec', {})
        for container in pod.get('containers', []) + pod.get('initContainers', []):
            images[doc['kind'], doc['metadata']['name'], container['name']] = container['image']
    assert images
    return images, {doc['metadata']['name'] for doc in configs.values()}


with tempfile.TemporaryDirectory() as temp:
    scratch = Path(temp).resolve()
    source, release = scratch / 'source', scratch / 'release'
    stage = bundle['stage_software']
    stage(source, ROOT)
    for manifest in source.glob('deploy/**/kustomization.yaml'):
        (manifest.parent / 'private-school.yaml').write_text('private school settings', 'utf-8')
    stage(release, source)
    assert not list(release.rglob('private-school.yaml'))
    profile = scratch / 'school.json'
    first, second = (render(release, profile, tenant) for tenant in (101, 202))
    assert first[0] == second[0] and first[1].isdisjoint(second[1])
    print('PASS same staged software, separate school routes, configuration, and identical workload images')

    # Complete pending middleware promotions only inside the disposable software tree.
    component = release / 'deploy/components/middleware/kustomization.yaml'
    spec = yaml.safe_load(component.read_bytes())
    lock = release / 'images/image-digests.lock'
    env = release / 'deploy/config/chaimir.env'
    settings = env.read_text('utf-8')
    line = next(line for line in settings.splitlines() if line.startswith('PLATFORM_IMAGE_ATTESTATIONS_JSON='))
    proofs = json.loads(line.split('=', 1)[1])
    with lock.open('a', encoding='utf-8') as stream:
        for image in spec['images']:
            if 'digest' in image:
                continue
            name = image['newName'].split('/', 1)[1]
            digest = 'sha256:' + hashlib.sha256(name.encode()).hexdigest()
            image['digest'] = digest
            stream.write(f'{name} {digest}\n')
            proofs.append(dict(image_url=image['newName'] + '@' + digest, digest=digest,
                               cosign_verified=True, trivy_status='passed'))
    component.write_text(yaml.safe_dump(spec), 'utf-8')
    settings = settings.replace(line, 'PLATFORM_IMAGE_ATTESTATIONS_JSON=' + json.dumps(proofs, separators=(',', ':')))
    env.write_text(settings, 'utf-8')
    refs = bundle['image_refs'](release)
    assert set(refs) == {item['image_url'] for item in proofs}
    # A registered runtime can reference an image absent from the pod templates.
    line = next(line for line in settings.splitlines() if line.startswith('SIM_BACKEND_STDIO_ADAPTERS_JSON='))
    adapters = json.loads(line.split('=', 1)[1])
    adapters[0]['image'] = 'registry.chaimir.io/sim/unavailable@sha256:' + '0' * 64
    env.write_text(settings.replace(line, 'SIM_BACKEND_STDIO_ADAPTERS_JSON=' + json.dumps(adapters)), 'utf-8')
    try:
        bundle['image_refs'](release)
    except subprocess.CalledProcessError:
        pass
    else:
        raise AssertionError('accepted unlocked runtime adapter')
    print('PASS promoted catalog and runtime-only image checks')
