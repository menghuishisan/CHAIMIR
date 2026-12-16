"""Run the EVM image contracts and optional workspace receipt analysis on Docker or Kubernetes."""

import argparse
from contextlib import contextmanager, ExitStack
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import time
import uuid

import yaml

from kubernetes_image_identity import matches_manifest_digest


IMAGES = Path(__file__).resolve().parents[2] / 'images'
TEST_MNEMONIC = 'test test test test test test test test test test test junk'
REVERT_BYTECODE = '0x6001600c60003960016000f3fe'


def manifest(image):
    return yaml.safe_load((IMAGES / image / 'manifest.yaml').read_text(encoding='utf-8-sig'))


def run(*cmd, data=None, timeout=120, check=True, binary=False):
    result = subprocess.run(cmd, capture_output=True, input=data, encoding=None if binary else 'utf-8', timeout=timeout)
    if check and result.returncode:
        raise RuntimeError(f'{cmd[0]} failed ({result.returncode}): {result.stderr[-1500:]}')
    return result


@contextmanager
def kube_environment(config, refs, *, pull=False):
    ns = 'chaimir-evm-' + uuid.uuid4().hex[:12]

    def kube(*args, obj=None, data=None, check=True, binary=False):
        return run('kubectl', '--kubeconfig', str(config), '-n', ns, *args, timeout=150,
                   data=json.dumps(obj) if obj else data, check=check, binary=binary)

    kube('create', 'namespace', ns)
    try:
        kube('label', 'namespace', ns, 'pod-security.kubernetes.io/enforce=restricted')
        yield ns, kube, *kube_pods(ns, kube, refs, pull=pull)
    finally:
        kube('delete', 'namespace', ns, '--wait=true', '--timeout=120s')


def kube_pods(ns, kube, refs, *, pull=False, workspace_claim=None):
    if any(not re.fullmatch(r'[^@]+@sha256:[0-9a-f]{64}', ref) for ref in refs.values()):
        raise ValueError('Kubernetes candidates must use an immutable digest')
    manifests = {}
    pull_policy = 'Always' if pull else 'Never'

    def create(kind, name, **fields):
        kube('create', '-f', '-', obj={'apiVersion': 'v1', 'kind': kind,
             'metadata': {'name': name, 'namespace': ns, 'labels': {'app': name}}, **fields})

    def pod(name, spec, env, paths, *, files=None, ledger=None, container=None, initializer=None, **options):
        digest = refs[name].split('@')[1]
        if manifests.setdefault(digest, spec['image']) != spec['image']:
            raise ValueError('Different image manifests cannot share a digest')
        resources = spec['resources']
        locations = {path: '/' + path for path in paths}
        locations.update({item['name']: item['mount_path'] for item in spec.get('tool', {}).get('ephemeral_mounts', [])})
        volumes = [{'name': key, 'emptyDir': {}} for key in locations]
        mounts = [{'name': key, 'mountPath': path} for key, path in locations.items()]
        if workspace_claim and 'workspace' in locations:
            volumes = [v for v in volumes if v['name'] != 'workspace']
            volumes.append({'name': 'workspace', 'persistentVolumeClaim': {'claimName': workspace_claim}})
        if ledger:
            volumes.append({'name': 'runtime-state', 'persistentVolumeClaim': {'claimName': ledger}})
            mounts.append({'name': 'runtime-state', 'mountPath': '/runtime-state'})
        if files:
            create('ConfigMap', 'inputs', data={key: value for key, (_, value) in files.items()})
            volumes.append({'name': 'inputs', 'configMap': {'name': 'inputs'}})
            mounts.extend({'name': 'inputs', 'subPath': key, 'mountPath': '/judge-private/' + path,
                           'readOnly': True} for key, (path, _) in files.items())
        primary = {'name': container or name, 'image': refs[name], 'imagePullPolicy': pull_policy, 'env': env,
                   'securityContext': {'allowPrivilegeEscalation': False, 'readOnlyRootFilesystem': True,
                                       'capabilities': {'drop': ['ALL']}},
                   'resources': {'requests': {k: resources[k + '_request'] for k in ('cpu', 'memory')},
                                 'limits': {k: resources[k + '_limit'] for k in ('cpu', 'memory')}},
                   'volumeMounts': mounts, **options}
        containers = [primary]
        if initializer:
            volumes.append({'name': 'init-tmp', 'emptyDir': {}})
            containers.append({**primary, 'name': initializer, 'volumeMounts': [
                {'name': 'init-tmp', 'mountPath': '/tmp'}, {'name': 'workspace', 'mountPath': '/workspace'}]})
        create('Pod', name, spec={'automountServiceAccountToken': False, 'restartPolicy': 'Never',
            'volumes': volumes, 'containers': containers,
            'securityContext': {'runAsNonRoot': True, 'runAsUser': 1000, 'runAsGroup': 1000,
                                'fsGroup': 1000, 'seccompProfile': {'type': 'RuntimeDefault'}}})

    def ready():
        wait = kube('wait', '--for=condition=Ready', *('pod/' + name for name in refs), '--timeout=90s', check=False)
        if wait.returncode:
            raise RuntimeError(wait.stderr + kube('get', 'events').stdout[-2000:])
        identities = {}
        for name, ref in refs.items():
            obj = json.loads(kube('get', 'pod', name, '-o', 'json').stdout)
            statuses = obj['status']['containerStatuses']
            if any(not matches_manifest_digest(item['imageID'], ref) for item in statuses):
                raise RuntimeError(f'{name} has a container outside the requested digest')
            status = statuses[0]
            actual = status['imageID']
            container = obj['spec']['containers'][0]
            if container['imagePullPolicy'] != pull_policy:
                raise RuntimeError(f'{name} did not use the requested pull policy {pull_policy}')
            if container['image'] != ref or not matches_manifest_digest(actual, ref):
                raise RuntimeError(f'{name} expected {ref}, got {actual}')
            identities[name] = {'requested': ref, 'image': status['image'], 'image_id': actual,
                                'node': obj['spec']['nodeName'], 'pull_policy': pull_policy, 'pod_uid': obj['metadata']['uid']}
        return identities

    return create, pod, ready


@contextmanager
def docker_environment(docker, refs, env, commands):
    identities = {}
    containers = {}
    chains = [name for name in env if name not in ('history', 'wallet')]
    with ExitStack() as cleanup:
        network = 'none'
        if 'history' in refs:
            network = 'chaimir-evm-' + uuid.uuid4().hex
            run(docker, 'network', 'create', '--internal', network)
            cleanup.callback(run, docker, 'network', 'rm', network)
        for name, image in refs.items():
            image_id, user = run(docker, 'image', 'inspect', '--format', '{{.Id}} {{.Config.User}}', image).stdout.split()
            if not re.fullmatch('sha256:[0-9a-f]{64}', image_id) or user != '1000:1000':
                raise RuntimeError(f'Invalid identity or user for {image}')
            identities[name] = {'requested': image, 'image_id': image_id, 'user': user}
            owner = 'uid=0,gid=1000,mode=2770' if name == 'restored' else 'uid=1000,gid=1000,mode=0700'
            args = ['--tmpfs', '/tmp:rw,noexec,nosuid,nodev,mode=1777,size=64m',
                    '--tmpfs', f'/workspace:rw,noexec,nosuid,nodev,{owner},size=64m']
            if network != 'none':
                args.extend(['--network-alias', name])
            if name in chains:
                volume = run(docker, 'volume', 'create', 'chaimir-evm-' + uuid.uuid4().hex).stdout.strip()
                cleanup.callback(run, docker, 'volume', 'rm', volume)
                args.extend(['--volume', volume + ':/runtime-state'])
            if name in env:
                for pair in env[name]:
                    args.extend(['--env', pair['name'] + '=' + pair['value']])
                args.append(image_id)
            else:
                args.extend(['--entrypoint', commands[name][0], image_id, *commands[name][1:]])
            container = run(docker, 'run', '--detach', '--network', network, '--read-only', '--cap-drop', 'ALL',
                            '--security-opt', 'no-new-privileges=true', '--pids-limit', '256', '--memory', '2g',
                            '--cpus', '2', *args).stdout.strip()
            cleanup.callback(run, docker, 'rm', '--force', '--volumes', container)
            containers[name] = container
            identities[name]['container_id'] = container
            if name == 'history':
                wait_history(lambda _, *argv, **kw: run(docker, 'exec', '-i', container, *argv, **kw))

        def execute(name, *argv, **kwargs):
            result = run(docker, 'exec', '-i', containers[name], *argv, **kwargs)
            if result.returncode and 'is not running' in result.stderr:
                raise RuntimeError(run(docker, 'logs', containers[name]).stderr[-1200:])
            return result

        def restart():
            run(docker, 'stop', '--timeout', '30', *(containers[key] for key in chains))
            for key in chains:
                container = containers[key]
                if run(docker, 'inspect', '-f', '{{.State.ExitCode}}', container).stdout.strip() != '0':
                    raise RuntimeError(f'{key} did not shut down cleanly')
                run(docker, 'start', container)

        yield execute, identities, restart
        if 'history' in refs:
            return
        for name in chains:
            container = containers[name]
            run(docker, 'kill', container)
            run(docker, 'start', container)
            exit_code = run(docker, 'wait', container, timeout=15).stdout.strip()
            logs = run(docker, 'logs', container)
            if exit_code != '1' or 'Anvil state is missing or empty' not in logs.stderr:
                raise RuntimeError(f'{name} did not reject an interrupted ledger')
            identities[name]['rejected_stale_state'] = True


def wait_history(execute):
    query = manifest('runtime/evm-history')['runtime']['native']['actions']['query']
    deadline = time.monotonic() + 30
    while True:
        result = execute('history', *query, data='{"target":"chainId"}', check=False)
        if not result.returncode and int(json.loads(result.stdout)['chain_id'], 16) == 1:
            return
        if time.monotonic() >= deadline:
            raise RuntimeError(f'History RPC unavailable: {result.stderr}')
        time.sleep(0.3)


def history_environment(env):
    snapshot = json.loads((IMAGES / 'base/ethereum-genesis/snapshot.json').read_text())

    def identity(prefix):
        return [{'name': 'CHAIMIR_EVM_' + prefix + '_' + key.upper(), 'value': snapshot[key]}
                for key in ('block_number', 'block_hash', 'chain_id', 'state_root')]

    for values in env.values():
        values.extend(identity('FORK'))
        values.append({'name': 'CHAIMIR_EVM_FORK_RPC_URL', 'value': 'http://history:8545'})
    env['history'] = manifest('runtime/evm-history')['runtime']['workload']['env'] + identity('HISTORY')
    return snapshot


def verify_forks(execute, runtimes, gas, restart, snapshot):
    # Pinned Geth genesis allocation, independent of Anvil's funded test accounts.
    account = '0x000d836201318ec6899a67540690382780743280'
    query = manifest('runtime/evm-history')['runtime']['native']['actions']['query']
    results = {}
    for phase in ('initial', 'rebuilt'):
        if phase == 'rebuilt':
            restart()
        for name, spec in runtimes.items():
            actions = spec['runtime']['native']['actions']

            def action(key, **payload):
                return json.loads(execute(name, *actions[key], data=json.dumps(payload)).stdout)

            if ready_chain(execute, name) != int(snapshot['chain_id']):
                raise RuntimeError('Fork chain ID differs from the material')
            block = action('query', target='blockNumber')
            balance = action('query', target='balance:' + account)
            if block['block_number'] != snapshot['block_number'] or int(balance['balance']) != 200 * 10**18:
                raise RuntimeError(f'Unexpected frozen state: {block}, {balance}')
            result = results.setdefault(name, {'latest_block': block, 'balance': balance})
            if phase == 'rebuilt':
                old = result['initial']['address']
                if action('query', target='code:' + old)['code'] != '0x':
                    raise RuntimeError('Previously deployed contract survived fork reconstruction')
                rejected = {'last': ({}, 22)}
                rejected['named'] = ({'target_ref': 'sample'}, 66)
                result['rejected_references'] = {}
                for key, (target, code) in rejected.items():
                    tx = execute(name, *actions['tx'], data=json.dumps({'data': '0x00', **target}), check=False)
                    if tx.returncode != code or ('previous deployment' not in tx.stderr and 'requires to' not in tx.stderr):
                        raise RuntimeError(f'{name} stale target {target} returned {tx.returncode}: {tx.stdout} {tx.stderr}')
                    result['rejected_references'][key] = tx.returncode
                if action('query', target='blockNumber') != block:
                    raise RuntimeError('Rejected reference produced a transaction')
            payload = dict(spec['capability_selftest']['deploy_payload'])
            payload['contract_ref'] = 'sample'
            address = action('deploy', **payload)['contract_address']
            if action('query', target='code:' + address)['code'] != '0x6000600055':
                raise RuntimeError('Fork deployment has no contract code')
            tx = action('tx', data='0x00', target_ref='sample')
            receipt = tx['receipt']
            if receipt['to'].lower() != address.lower() or int(receipt['blockNumber'], 16) != 2:
                raise RuntimeError('Transaction did not reach the current deployment')
            lookup = execute(name, 'cast', 'rpc', '--rpc-url', 'http://127.0.0.1:8545',
                             'eth_getTransactionReceipt', receipt['transactionHash'])
            verify_receipt(receipt, json.loads(lookup.stdout))
            original = json.loads(execute(name, 'cast', 'rpc', '--rpc-url', 'http://history:8545',
                                          'eth_getBlockByNumber', '0x0', 'false').stdout)
            current = json.loads(execute(name, 'cast', 'rpc', '--rpc-url', 'http://127.0.0.1:8545',
                                         'eth_getBlockByNumber', 'latest', 'false').stdout)
            if (original['hash'] != snapshot['block_hash'] or original['stateRoot'] != snapshot['state_root']
                    or int(original['gasLimit'], 16) != 5000 or int(current['gasLimit'], 16) != 30000000):
                raise RuntimeError('Unexpected history identity or execution gas limit')
            result[phase] = {'address': address, 'receipt': receipt, 'source_gas_limit': original['gasLimit'],
                             'local_gas_limit': current['gasLimit']}
            if gas:
                result[phase]['analysis'] = analyze(on_chain(execute, name), tx, gas, name, phase)
            source = json.loads(execute('history', *query, data='{"target":"blockNumber"}').stdout)
            if int(source['block_number'], 16) != 0:
                raise RuntimeError('History provider advanced after a local transaction')
    return results


def deploy_named_pair(http, path, instance, runtime, owner, outsider):
    addresses = []
    for ref in ('sample', 'latest'):
        payload = {**runtime['capability_selftest']['deploy_payload'], 'contract_ref': ref}
        request = {'runtime_instance': instance, 'payload': payload}
        http('POST', path, request, token=outsider, expected='22023')
        deployment = http('POST', path, request, token=owner, timeout=90)
        addresses.append(deployment['contract_address'].lower())
    if addresses[0] == addresses[1]:
        raise RuntimeError(f'{instance} needs distinct contracts')
    return addresses


def verify_receipt(receipt, ledger):
    if not ledger or any(ledger[key] != receipt[key] for key in
                         ('transactionHash', 'blockHash', 'blockNumber', 'status', 'gasUsed', 'to')):
        raise RuntimeError('Transaction receipt does not match the source ledger')
    if ledger['status'] != '0x1' or int(ledger['gasUsed'], 16) <= 0:
        raise RuntimeError('Transaction failed or has no gas consumption')


def verify_summary(ledger, summary):
    used = int(ledger['gasUsed'], 16)
    if summary != dict(count=1, total=used, min=used, max=used, mean=used):
        raise RuntimeError(f'Analysis differs from the source ledger: {summary}')


def analyze(execute, transaction, gas, instance, phase):
    receipt = transaction['receipt']
    tx_hash = receipt['transactionHash']
    ledger = json.loads(execute('evm', 'cast', 'rpc', '--rpc-url', 'http://127.0.0.1:8545',
                                'eth_getTransactionReceipt', tx_hash).stdout)
    verify_receipt(receipt, ledger)
    payload = json.dumps(transaction, indent=2).encode()
    path = ['/workspace', f'receipts/{instance}/{phase}/{tx_hash}.json']
    execute('workspace', 'chaimir-workspace', 'write', *path, 'new', data=payload, binary=True)
    saved = execute('workspace', 'chaimir-workspace', 'read', *path, binary=True).stdout
    if saved != payload:
        raise RuntimeError('Workspace changed the transaction result')
    argv = gas['tool']['command_policy']['allowed_argv'][0]
    summary = json.loads(execute('gas', *argv, data=saved, binary=True).stdout)
    verify_summary(ledger, summary)
    bad = execute('gas', *argv, data=json.dumps([transaction, {'receipt': None}]), check=False)
    if bad.returncode == 0 or bad.stdout or 'gasUsed' not in bad.stderr:
        raise RuntimeError('Malformed receipt did not reject the entire input')
    return {'transaction_hash': tx_hash, 'block_hash': ledger['blockHash'], 'workspace_file': path[1],
            'content_sha256': hashlib.sha256(payload).hexdigest(),
            'summary': summary, 'invalid_batch_rejected': True}


def verify_saved_receipts(execute, chains, gas):
    def workspace(name, action, *args, **kwargs):
        return execute(name, 'chaimir-workspace', action, '/workspace', *args, **kwargs).stdout

    archive = workspace('workspace', 'pack', '.', binary=True)
    workspace('restored', 'prepare')
    if json.loads(workspace('restored', 'list', '.')):
        raise RuntimeError('Restore destination must start empty')
    metadata = ('stat', '-c', '%u:%g:%a', '/workspace')
    before = execute('restored', *metadata).stdout.strip()
    workspace('restored', 'unpack', '.', data=archive, binary=True)
    if execute('restored', *metadata).stdout.strip() != before:
        raise RuntimeError('Restore changed workspace mount ownership or permissions')
    argv = gas['tool']['command_policy']['allowed_argv'][0]
    paths = set()
    for chain in chains.values():
        records = [chain['initial'], chain['rebuilt']] if 'rebuilt' in chain else [chain]
        for stage in ('resumed', 'wallet'):
            if stage in chain:
                records.append(chain[stage])
        for record in records:
            path = record['analysis']['workspace_file']
            if path in paths:
                raise RuntimeError(f'Duplicate receipt path: {path}')
            paths.add(path)
            saved = workspace('restored', 'read', path, binary=True)
            if hashlib.sha256(saved).hexdigest() != record['analysis']['content_sha256']:
                raise RuntimeError(f'Restored workspace bytes changed: {path}')
            expected = record['successful_transaction'] if record is chain else record
            if json.loads(saved)['receipt'] != expected['receipt']:
                raise RuntimeError(f'Workspace receipt changed: {path}')
            summary = json.loads(execute('gas', *argv, data=saved, binary=True).stdout)
            verify_summary(expected['receipt'], summary)
    return {'archive_sha256': hashlib.sha256(archive).hexdigest(), 'archive_bytes': len(archive),
            'mount_uid_gid_mode': before, 'receipts': len(paths), 'gas_rechecked': True}


def verify_wallet(execute, spec, address, gas, instance):
    # The wallet HTTP service stays on its own loopback. Only the signed payload crosses to the chain.
    def sign(path, **payload):
        client = ('import os,sys,urllib.request as http; '
                  'url="http://127.0.0.1:"+os.environ["CHAIMIR_IMAGE_PORT"]+sys.argv[1]; '
                  'req=http.Request(url, data=sys.stdin.buffer.read(), headers={"Content-Type":"application/json"}); '
                  'print(http.urlopen(req,timeout=10).read().decode())')
        return json.loads(execute('wallet', 'python3.13', '-c', client, path, data=json.dumps(payload)).stdout)

    actions = spec['runtime']['native']['actions']

    def transact(**payload):
        return json.loads(execute('evm', *actions['tx'], data=json.dumps(payload)).stdout)

    message = sign('/sign', message='Chaimir wallet integration')
    account = message['address']
    if account != message['recovered_address']:
        raise RuntimeError('Message signature belongs to another account')
    funded = transact(to=account, data='0x', value='1000000000000000')['receipt']
    signed = sign('/tx', to=address, data='0x1234', nonce=0, gas=100000, gas_price_wei=2000000000,
                  chain_id=ready_chain(execute))
    if signed['address'] != account:
        raise RuntimeError('Wallet changed during signing')
    raw = signed['raw_transaction']
    invalid = execute('evm', *actions['tx'], data=json.dumps({'raw_transaction': raw, 'to': address}), check=False)
    if invalid.returncode != 22 or invalid.stdout:
        raise RuntimeError('Mixed signed transaction payload accepted')
    tx = transact(raw_transaction=raw)
    receipt = tx['receipt']
    if (receipt['transactionHash'] != signed['transaction_hash'] or receipt['from'].lower() != account.lower()
            or receipt['to'].lower() != address.lower()
            or int(receipt['blockNumber'], 16) != int(funded['blockNumber'], 16) + 1):
        raise RuntimeError('Broadcast differs from the original wallet transaction')
    result = {'signer': account, 'receipt': receipt, 'mixed_payload_rejected': True}
    if gas:
        result['analysis'] = analyze(execute, tx, gas, instance, 'wallet')
    else:
        lookup = execute('evm', 'cast', 'rpc', '--rpc-url', 'http://127.0.0.1:8545',
                         'eth_getTransactionReceipt', receipt['transactionHash'])
        verify_receipt(receipt, json.loads(lookup.stdout))
    return result


def ready_chain(execute, name='evm'):
    deadline = time.monotonic() + 45
    while True:
        rpc = execute(name, 'cast', 'rpc', '--rpc-url', 'http://127.0.0.1:8545',
                      '--rpc-timeout', '5', 'eth_chainId', check=False)
        if rpc.returncode == 0:
            break
        if time.monotonic() >= deadline:
            raise RuntimeError(f'RPC did not become ready: {rpc.stderr}')
        time.sleep(0.25)
    return int(json.loads(rpc.stdout), 16)


def verify(execute, runtime, gas, tx_data, instance):
    actions = runtime['runtime']['native']['actions']
    probe = runtime['capability_selftest']

    def action(name, payload):
        return json.loads(execute('evm', *actions[name], data=json.dumps(payload)).stdout)

    chain_id = ready_chain(execute)
    chain = action('query', {'target': probe['query_target']})
    if chain_id != 31337 or int(chain['chain_id']) != chain_id:
        raise RuntimeError(f'Wrong chain ID: {chain}')
    payload = dict(probe['deploy_payload'])
    payload['contract_ref'] = 'sample'
    deployed = action('deploy', payload)
    address = deployed['contract_address']
    if not re.fullmatch('0x[0-9a-fA-F]{40}', address) or deployed['receipt']['status'] != '0x1':
        raise RuntimeError('Adapter did not verify deployment')
    contract = action('query', {'target': 'code:' + address})
    if contract['code'].lower() != '0x6000600055':
        raise RuntimeError(f'Deployed bytecode was not queryable: {contract}')
    transaction = action('tx', {**probe['tx_payload'], 'to': address, 'data': tx_data})
    receipt = transaction['receipt']
    if receipt['status'] != '0x1' or receipt['to'].lower() != address.lower():
        raise RuntimeError('Adapter returned a failed transaction or wrong target')
    result = {'chain_id': chain_id, 'contract_address': address, 'deployment_receipt': deployed['receipt'],
              'code_query': contract, 'successful_transaction': transaction}
    if gas:
        result['analysis'] = analyze(execute, transaction, gas, instance, 'initial')
    before = action('query', {'target': 'blockNumber'})
    rejected = {}
    for label, target, expected in (('unknown', {'target_ref': 'unknown'}, 66),
                                    ('empty', {'target_ref': ''}, 22), ('null', {'to': None}, 22),
                                    ('invalid', {'target_ref': 'bad/name'}, 22),
                                    ('conflict', {'target_ref': 'sample', 'to': address}, 22)):
        invalid = execute('evm', *actions['tx'], data=json.dumps({'data': '0x00', **target}), check=False)
        if invalid.returncode != expected or invalid.stdout:
            raise RuntimeError(f'{label} transaction target was not rejected: {invalid}')
        rejected[label] = invalid.returncode
    if action('query', {'target': 'blockNumber'}) != before:
        raise RuntimeError('Invalid target changed the ledger')
    result['rejected_targets'] = rejected
    revert = action('deploy', {'bytecode': REVERT_BYTECODE})
    failed = execute('evm', *actions['tx'], data=json.dumps({'to': revert['contract_address'], 'data': '0x00'}), check=False)
    if failed.returncode == 0 or 'InvalidFEOpcode' not in failed.stdout + failed.stderr:
        raise RuntimeError(f'Expected rejection for EVM revert: {failed.stderr}')
    latest = action('query', {'target': 'blockNumber'})
    if int(latest['block_number']) < 3:
        raise RuntimeError(f'Unexpected latest block: {latest}')
    result.update(revert_contract_address=revert['contract_address'], revert_deployment_receipt=revert['receipt'],
                  reverted_transaction={'rejected': True, 'exit_code': failed.returncode}, latest_block=latest)
    return result


def on_chain(execute, name):
    def selected(component, *argv, **kwargs):
        return execute(name if component == 'evm' else component, *argv, **kwargs)
    return selected


def verify_chains(execute, runtimes, gas, restart=None):
    results = {}
    for index, (name, spec) in enumerate(runtimes.items()):
        data = spec['capability_selftest']['tx_payload']['data'] if index == 0 else '0x0102'
        results[name] = verify(on_chain(execute, name), spec, gas, data, name)
    if restart:
        restart()
        for index, (name, spec) in enumerate(runtimes.items(), 1):
            result = results[name]
            if ready_chain(execute, name) != result['chain_id']:
                raise RuntimeError(f'{name} changed chain ID')
            actions = spec['runtime']['native']['actions']

            def resumed(action, **payload):
                return json.loads(execute(name, *actions[action], data=json.dumps(payload)).stdout)

            block = resumed('query', target='blockNumber')
            code = resumed('query', target='code:' + result['contract_address'])
            if block != result['latest_block'] or code != result['code_query']:
                raise RuntimeError(f'{name} lost state after restart: {block}, {code}')
            transaction = resumed('tx', target_ref='sample', data='0x' + '1234' * index)
            receipt = transaction['receipt']
            if receipt['to'].lower() != result['contract_address'].lower():
                raise RuntimeError(f'{name} lost its deployment reference')
            if int(receipt['blockNumber'], 16) != int(block['block_number']) + 1:
                raise RuntimeError(f'{name} did not extend the restored chain')
            result['resumed'] = {'block': block, 'code': code, 'receipt': receipt}
            if gas:
                result['resumed']['analysis'] = analyze(on_chain(execute, name), transaction, gas, name, 'resumed')
    for name, result in results.items():
        receipts = [result['successful_transaction']['receipt']]
        if restart:
            receipts.append(result['resumed']['receipt'])
        for receipt in receipts:
            for peer in runtimes:
                lookup = execute(peer, 'cast', 'rpc', '--rpc-url', 'http://127.0.0.1:8545',
                                 'eth_getTransactionReceipt', receipt['transactionHash'])
                ledger = json.loads(lookup.stdout)
                if name == peer:
                    verify_receipt(receipt, ledger)
                elif ledger is not None:
                    raise RuntimeError(f'{name} transaction was also present on {peer}')
                else:
                    result['absent_from'] = peer
    return results


def start_chains(pod, runtimes, env, claims=None, *, container=None):
    for name, spec in runtimes.items():
        probe = spec['runtime']['workload']['readiness_probe']
        if probe['type'] != 'exec' or not probe['command']:
            raise ValueError(f'{name} lacks an RPC readiness command')
        paths = ['tmp', 'workspace'] if claims else ['tmp', 'workspace', 'runtime-state']
        pod(name, spec, env[name], paths, ledger=claims[name] if claims else None, container=container,
            readinessProbe={'exec': {'command': probe['command']}, 'periodSeconds': probe['period_seconds'],
                            'failureThreshold': probe['failure_threshold']})


def runtime_environment(runtimes):
    return {name: [*spec['runtime']['workload']['env'],
                   {'name': 'CHAIMIR_EVM_DEPLOYER_MNEMONIC', 'value': TEST_MNEMONIC}]
            for name, spec in runtimes.items()}


def verify_live_runtimes(ns, kube, selections, image):
    runtimes = {item['instance_code']: manifest('runtime/' + item['runtime_code']) for item in selections}
    _, pod, ready = kube_pods(ns, kube, dict.fromkeys(runtimes, image))
    start_chains(pod, runtimes, runtime_environment(runtimes))
    identities = ready()

    def execute(name, *argv, **kwargs):
        return kube('exec', '-i', name, '--', *argv, **kwargs)

    return {'images': identities, 'chains': verify_chains(execute, runtimes, None)}


def ledger_identities(kube, claims):
    volumes = {}
    for name, claim in claims.items():
        pvc = json.loads(kube('get', 'pvc', claim, '-o', 'json').stdout)
        volumes[name] = {'claim': claim, 'uid': pvc['metadata']['uid'], 'volume': pvc['spec']['volumeName']}
    if len({v['volume'] for v in volumes.values()}) != len(claims):
        raise RuntimeError('Runtimes share a ledger volume')
    return volumes


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--image', required=True)
    codes = ('evm-hardhat', 'evm-foundry')
    parser.add_argument('--runtime-code', choices=codes, required=True)
    parser.add_argument('--peer-runtime-code', choices=codes)
    parser.add_argument('--peer-image')
    parser.add_argument('--history-image')
    parser.add_argument('--workspace-image')
    parser.add_argument('--gas-image')
    parser.add_argument('--wallet-image')
    parser.add_argument('--evidence-dir', required=True, type=Path)
    parser.add_argument('--docker', default=os.environ.get('DOCKER', 'docker'))
    parser.add_argument('--kubeconfig', type=Path)
    parser.add_argument('--pull', action='store_true', help='Have Kubernetes pull pinned digests from the registry')
    args = parser.parse_args()
    if args.pull and not args.kubeconfig:
        parser.error('--pull requires --kubeconfig')
    if bool(args.workspace_image) != bool(args.gas_image):
        parser.error('receipt analysis requires both --workspace-image and --gas-image')
    if bool(args.peer_runtime_code) != bool(args.peer_image):
        parser.error('peer requires both --peer-runtime-code and --peer-image')
    refs = {'ledger': args.image}
    runtimes = {'ledger': manifest('runtime/' + args.runtime_code)}
    if args.peer_image:
        refs['peer'] = args.peer_image
        runtimes['peer'] = manifest('runtime/' + args.peer_runtime_code)
    env = runtime_environment(runtimes)
    if args.history_image:
        refs = {'history': args.history_image, **refs}
        snapshot = history_environment(env)
    tools, commands = {}, {}
    if args.gas_image:
        refs.update(workspace=args.workspace_image, restored=args.workspace_image, gas=args.gas_image)
        tools = {'workspace': manifest('tool/workspace'), 'gas': manifest('tool/gas-profiler')}
        tools['restored'] = tools['workspace']
        commands = dict.fromkeys(('workspace', 'restored'), ['sleep', '2147483647'])
        commands['gas'] = tools['gas']['tool']['keepalive_command']

    if args.wallet_image:
        refs['wallet'] = args.wallet_image
        wallet = manifest('tool/wallet-sim')
        env['wallet'] = wallet['tool']['env']

    def verify_runtime(execute, restart, identities):
        if args.gas_image:
            source, destination = identities['workspace'], identities['restored']
            key = 'pod_uid' if args.kubeconfig else 'container_id'
            if source[key] == destination[key] or source['image_id'] != destination['image_id']:
                raise RuntimeError('Workspace restore requires distinct instances of the same image')
            execute('workspace', 'chaimir-workspace', 'prepare', '/workspace')
        if args.history_image:
            result = {'history': snapshot, 'chains': verify_forks(execute, runtimes, tools.get('gas'), restart, snapshot)}
        else:
            result = {'chains': verify_chains(execute, runtimes, tools.get('gas'), restart)}
        if args.wallet_image:
            for name, spec in runtimes.items():
                chain = result['chains'][name]
                address = chain['rebuilt']['address'] if args.history_image else chain['contract_address']
                chain['wallet'] = verify_wallet(on_chain(execute, name), spec, address, tools.get('gas'), name)
        if args.gas_image:
            result['workspace_restore'] = verify_saved_receipts(execute, result['chains'], tools['gas'])
        return result

    if args.kubeconfig:
        with kube_environment(args.kubeconfig, refs, pull=args.pull) as (ns, kube, create, pod, ready):
            def execute(name, *argv, **kwargs):
                return kube('exec', '-i', name, '--', *argv, **kwargs)

            if args.history_image:
                create('Service', 'history', spec={'selector': {'app': 'history'}, 'ports': [{'port': 8545}]})
                pod('history', manifest('runtime/evm-history'), env['history'], ['tmp'],
                    readinessProbe={'tcpSocket': {'port': 8545}, 'periodSeconds': 2})
                kube('wait', '--for=condition=Ready', 'pod/history', '--timeout=90s')
                wait_history(execute)
            claims = {name: f'runtime-{name}-runtime-state' for name in runtimes}
            for claim in claims.values():
                create('PersistentVolumeClaim', claim, spec={'accessModes': ['ReadWriteOnce'],
                       'resources': {'requests': {'storage': '256Mi'}}})
            start_chains(pod, runtimes, env, claims)
            if args.wallet_image:
                pod('wallet', wallet, env['wallet'], ['tmp', 'workspace'],
                    readinessProbe={'httpGet': {'path': wallet['tool']['readiness_path'],
                                                'port': wallet['ports'][0]['container_port']}, 'periodSeconds': 2})
            for name, spec in tools.items():
                pod(name, spec, [], ['tmp', 'workspace'], command=commands[name])
            identities = ready()

            def restart():
                before = ledger_identities(kube, claims)
                kube('delete', 'pod', *runtimes, '--wait=true', '--timeout=90s')
                start_chains(pod, runtimes, env, claims)
                after = ready()
                if ledger_identities(kube, claims) != before:
                    raise RuntimeError('Ledger claim changed across Pod recreation')
                for name in runtimes:
                    if identities[name]['pod_uid'] == after[name]['pod_uid']:
                        raise RuntimeError(f'{name} was not recreated')
                    identities[name].update(resumed_pod_uid=after[name]['pod_uid'], ledger=before[name])

            result = verify_runtime(execute, restart, identities)
        result['namespace_deleted'] = ns
    else:
        with docker_environment(args.docker, refs, env, commands) as (execute, identities, restart):
            result = verify_runtime(execute, restart, identities)
    for name, spec in runtimes.items():
        identities[name]['runtime_code'] = spec['name']
    result.update(status='PASS', runtime=args.runtime_code, images=identities)
    args.evidence_dir.mkdir(parents=True, exist_ok=True)
    (args.evidence_dir / (args.runtime_code + '-runtime.json')).write_text(
        json.dumps(result, ensure_ascii=False, indent=2) + '\n', encoding='utf-8')
    for name, chain in result['chains'].items():
        print(name, 'PASS', chain.get('analysis', chain['latest_block']))


if __name__ == '__main__':
    main()
