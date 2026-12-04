"""Partition a topologically ordered selection without rebuilding shared dependencies."""
import json
import os
from pathlib import Path
import re
import sys


def plan(entries):
    ordered = {}
    parents = set()
    for entry in entries:
        name = entry['logical']
        dependencies = entry['required_candidates'].split()
        if (not re.fullmatch(r'[a-z0-9-]+/[a-z0-9-]+', name) or name in ordered
                or not ordered.keys() >= set(dependencies)):
            raise ValueError(f'Invalid or unordered image: {name}')
        ordered[name] = entry
        parents.update(dependencies)

    # Parents that consume one another share a runner and its verified fragments.
    groups = {}
    for name in ordered:
        if name not in parents:
            continue
        group = {name}
        for dep in ordered[name]['required_candidates'].split():
            group.update(groups[dep])
        for member in group:
            groups[member] = group
    batches = {}
    for name in ordered:
        if name in parents:
            batches.setdefault(min(groups[name]), []).append(ordered[name])
    producers = [{'name': key.replace('/', '_'), 'entries': value} for key, value in batches.items()]
    leaves = [entry for name, entry in ordered.items() if name not in parents]
    return {'producers': {'include': producers}, 'leaves': {'include': leaves}, 'expected': list(ordered)}


def write_group_action(entries):
    keys = ['registry', 'registry-username', 'registry-password', 'cosign-key', 'cosign-password']
    steps = []
    for entry in entries:
        inputs = {k: '${{ inputs.' + k + ' }}' for k in keys}
        inputs.update({'logical-image': entry['logical'], 'required-candidates': entry['required_candidates'],
                       'candidate-fragments': '${{ runner.temp }}/image-digest-artifacts'})
        steps.append({'name': entry['logical'], 'uses': './deploy/ci/build-scan-sign-push', 'with': inputs})
    action = {'name': 'Build verified dependency group', 'description': 'Build in dependency order',
              'inputs': {k: {'description': k, 'required': True} for k in keys},
              'runs': {'using': 'composite', 'steps': steps}}
    path = Path('.git/chaimir-image-group/action.yml')
    path.parent.mkdir()
    path.write_text(json.dumps(action), encoding='utf-8')


if __name__ == '__main__':
    if sys.argv[1:] == ['action']:
        group = json.loads(os.environ['IMAGE_GROUP'])
        plan(group)  # Validate names and dependency order before generating an action.
        write_group_action(group)
    else:
        outputs = plan(json.load(sys.stdin.buffer))
        with open(os.environ['GITHUB_OUTPUT'], 'a', encoding='utf-8') as target:
            for key, value in outputs.items():
                print(f"{key}={json.dumps(value, separators=(',', ':'))}", file=target)
