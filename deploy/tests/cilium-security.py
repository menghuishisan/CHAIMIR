"""Render the pinned Cilium Chart through the production Helm plugin and verify its security boundary."""

import argparse
import copy
import json
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

import yaml


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--chart", type=Path, help="Previously downloaded pinned Chart for offline rendering")
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[2]
    lock = dict(line.split("=", 1) for line in (root / "deploy/config/supply-chain-tools.env").read_text().splitlines()
                if line and not line.startswith("#"))
    helm = lock["SUPPLY_CHAIN_HELM_IMAGE"]
    chart, = re.findall(r'^\$ciliumChart = "(oci://[^"\s]+@sha256:[0-9a-f]{64})"$',
                       (root / "deploy/scripts/cilium-cluster.ps1").read_text(encoding="utf-8"), re.M)
    docker = ["docker", "run", "--rm", "--mount", f"type=bind,source={root},target=/workspace,readonly",
              "-e", "HELM_PLUGINS=/workspace/deploy/helm-plugins"]
    if args.chart:
        chart = "/chart.tgz"
        docker += ["--network", "none", "--mount", f"type=bind,source={args.chart.resolve()},target={chart},readonly"]
    render = [helm, "template", "cilium", chart, "--namespace", "kube-system",
              "--values", "/workspace/deploy/charts/cilium/values.yaml"]

    def run(command, data=None):
        return subprocess.run(command, input=data, capture_output=True, timeout=180)

    def documents(data):
        return [item for item in yaml.safe_load_all(data) if item is not None]

    def target(item):
        return item.get("apiVersion") == "apps/v1" and item.get("kind") == "DaemonSet" and item["metadata"].get("namespace") == "kube-system" and item["metadata"]["name"] == "cilium-envoy"

    def validate(items):
        for image, kind, name in (("cilium-envoy", "DaemonSet", "cilium-envoy"), ("cilium-operator", "Deployment", "cilium-operator")):
            manifest = yaml.safe_load((root / f"images/infra/{image}/manifest.yaml").read_bytes())["security"]
            item, = [item for item in items if item.get("kind") == kind and item["metadata"]["name"] == name]
            pod = item["spec"]["template"]["spec"]
            container, = [c for c in pod["containers"] if c["name"] == name]
            context = container["securityContext"]
            assert pod["hostNetwork"] == manifest["host_network"]
            assert pod["automountServiceAccountToken"] == manifest["automount_service_account_token"]
            for field, key in (("allowPrivilegeEscalation", "allow_privilege_escalation"), ("readOnlyRootFilesystem", "read_only_root_filesystem")):
                assert context[field] == manifest[key], (image, field, context)
            assert context.get("privileged", False) == manifest["privileged"]
            assert context["capabilities"]["drop"] == manifest["drop_capabilities"]
            assert context["capabilities"].get("add", []) == manifest.get("add_capabilities", [])
            if manifest["run_as_non_root"]:
                assert context["runAsNonRoot"] is True and context["runAsUser"] == context["runAsGroup"] == 1000
            else:
                assert context["runAsUser"] == 0

    original = run(docker + render)
    if original.returncode:
        raise RuntimeError(original.stderr.decode(errors="replace"))
    secured = run(docker + render + ["--post-renderer", "chaimir-cilium-security"])
    if secured.returncode:
        raise RuntimeError(secured.stderr.decode(errors="replace"))
    validate(documents(secured.stdout))
    renderer = docker + ["-i", "--entrypoint", "/bin/sh", helm, "/workspace/deploy/scripts/cilium-security-post-renderer.sh"]
    secured = run(renderer, original.stdout)
    if secured.returncode:
        raise RuntimeError(secured.stderr.decode(errors="replace"))
    raw, current = documents(original.stdout), documents(secured.stdout)
    validate(current)
    assert [item for item in raw if not target(item)] == [item for item in current if not target(item)], "postrenderer changed unrelated resources"
    repeated = run(renderer, secured.stdout)
    assert repeated.returncode == 0 and documents(repeated.stdout) == current, "postrenderer is not idempotent"
    for name in ("missing-daemonset", "duplicate-daemonset", "missing-container", "duplicate-container", "wrong-namespace"):
        fixture = copy.deepcopy(raw)
        item, = [item for item in fixture if target(item)]
        if name == "missing-daemonset":
            fixture.remove(item)
        elif name == "duplicate-daemonset":
            fixture.append(copy.deepcopy(item))
        elif name == "missing-container":
            item["spec"]["template"]["spec"]["containers"] = []
        elif name == "duplicate-container":
            item["spec"]["template"]["spec"]["containers"] *= 2
        else:
            item["metadata"]["namespace"] = "unrelated"
        outcome = run(renderer, yaml.safe_dump_all(fixture).encode())
        assert outcome.returncode != 0 and not outcome.stdout, (name, outcome)
    operator, = [item for item in current if item.get("kind") == "Deployment" and item["metadata"]["name"] == "cilium-operator"]
    envoy, = [item for item in current if target(item)]
    cases = [{"name": "valid", "operator": operator, "envoy": envoy, "accepted": True}]
    for component, fields in (("operator", {"runAsNonRoot": False, "runAsUser": 0, "runAsGroup": 0, "privileged": True,
                                           "allowPrivilegeEscalation": True, "readOnlyRootFilesystem": False}),
                              ("envoy", {"runAsUser": 1000, "privileged": True, "allowPrivilegeEscalation": True,
                                         "readOnlyRootFilesystem": False})):
        for field, value in fields.items():
            sample = copy.deepcopy(cases[0])
            sample.update(name=component + ":" + field, accepted=False)
            sample[component]["spec"]["template"]["spec"]["containers"][0]["securityContext"][field] = value
            cases.append(sample)
        for field, value in (("hostNetwork", False), ("automountServiceAccountToken", component != "operator")):
            sample = copy.deepcopy(cases[0])
            sample.update(name=component + ":" + field, accepted=False)
            sample[component]["spec"]["template"]["spec"][field] = value
            cases.append(sample)
        sample = copy.deepcopy(cases[0])
        sample.update(name=component + ":capabilities", accepted=False)
        sample[component]["spec"]["template"]["spec"]["containers"][0]["securityContext"]["capabilities"]["add"] = ["SYS_ADMIN"]
        cases.append(sample)
    powershell = shutil.which("pwsh") or shutil.which("powershell")
    if not powershell:
        raise RuntimeError("PowerShell is required to verify the production state check")
    with tempfile.TemporaryDirectory(prefix="chaimir-cilium-security-") as directory:
        directory = Path(directory)
        fixture = directory / "workloads.json"
        fixture.write_text(json.dumps(cases), encoding="utf-8")
        harness = directory / "check.ps1"
        harness.write_text(r'''
param([string]$Repository, [string]$Fixture)
$ErrorActionPreference = 'Stop'
$errors = $null
$ast = [Management.Automation.Language.Parser]::ParseFile((Join-Path $Repository 'deploy/scripts/cilium-cluster.ps1'), [ref]$null, [ref]$errors)
if ($errors.Count) { throw ($errors | Out-String) }
$definition = $ast.Find({ param($node) $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq 'Assert-CiliumWorkloadSecurity' }, $false)
if ($null -eq $definition) { throw 'Production Cilium security owner is missing' }
. ([scriptblock]::Create($definition.Extent.Text))
foreach ($sample in (Get-Content -LiteralPath $Fixture -Raw | ConvertFrom-Json)) {
    $accepted = $false
    try { Assert-CiliumWorkloadSecurity -Operator $sample.operator -Envoy $sample.envoy; $accepted = $true } catch {}
    if ($accepted -ne $sample.accepted) { throw "Unexpected Cilium state acceptance: $($sample.name)" }
}
$definition = $ast.Find({ param($node) $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq 'Wait-CiliumNodePods' }, $false)
if ($null -eq $definition) { throw 'Current-boot Cilium readiness owner is missing' }
. ([scriptblock]::Create($definition.Extent.Text))
$ClusterName = 'fixture-cluster'
$runtimeKubectlArgs = @('--kubeconfig','fixture-config')
function Get-Kind { 'fixture-kind' }
function fixture-kind {
    if (($args -join '|') -cne 'get|nodes|--name|fixture-cluster') { throw 'Wrong Kind target' }
    $global:LASTEXITCODE = 0
    'node-a'; 'node-b'
}
function docker {
    if (($args[0..2] -join '|') -cne 'inspect|--format|{{.State.StartedAt}}' -or $args[3] -cnotin @('node-a','node-b')) { throw 'Wrong Docker target' }
    $global:LASTEXITCODE = if ($probe.Mode -ceq 'docker-error') { 1 } else { 0 }
    '2026-12-10T01:00:00.123456789Z'
}
function kubectl {
    if (($args -join '|') -cne '--kubeconfig|fixture-config|--request-timeout=30s|-n|kube-system|get|pods|-l|k8s-app in (cilium,cilium-envoy)|-o|json') { throw 'Wrong Cilium query target' }
    $global:LASTEXITCODE = if ($probe.Mode -ceq 'api-error') { 1 } else { 0 }
    $probe.Queries++
    $pods = @(foreach ($node in @('node-a','node-b')) {
        foreach ($app in @('cilium','cilium-envoy')) {
            @{ metadata = @{ labels = @{ 'k8s-app' = $app } }; spec = @{ nodeName = $node }; status = @{ containerStatuses = @(@{
                name = $(if ($app -ceq 'cilium') { 'cilium-agent' } else { 'cilium-envoy' }); ready = $true
                state = @{ running = @{ startedAt = '2026-12-10T01:00:00Z' } }
            }) } }
        }
    })
    switch -CaseSensitive ($probe.Mode) {
        'stale' { $pods[0].status.containerStatuses[0].state.running.startedAt = '2026-12-10T00:59:59Z' }
        'retry' { if ($probe.Queries -eq 1) { $pods[0].status.containerStatuses[0].state.running.startedAt = '2026-12-10T00:59:59Z' } }
        'unready' { $pods[0].status.containerStatuses[0].ready = $false }
        'waiting' { $pods[0].status.containerStatuses[0].state = @{ waiting = @{} } }
        'missing' { $pods = @($pods | Select-Object -Skip 1) }
        'duplicate' { $pods += $pods[0] }
        'wrong-container' { $pods[0].status.containerStatuses[0].name = 'unrelated' }
        'terminating' { $pods[0].metadata.deletionTimestamp = '2026-12-10T01:01:00Z' }
    }
    @{ items = $pods } | ConvertTo-Json -Depth 15 -Compress
}
function Start-Sleep { param($Seconds) }
foreach ($mode in @('valid','stale','retry','unready','waiting','missing','duplicate','wrong-container','terminating','docker-error','api-error')) {
    $probe = @{ Mode = $mode; Queries = 0 }
    $accepted = $false
    try { Wait-CiliumNodePods -TimeoutSeconds $(if ($mode -ceq 'retry') { 2 } else { 0 }); $accepted = $true } catch {}
    if ($accepted -ne ($mode -cin @('valid','retry'))) { throw "Unexpected Cilium current-boot acceptance: $mode" }
    if ($mode -ceq 'retry' -and $probe.Queries -ne 2) { throw 'Readiness accepted the cached pre-boot Pod state' }
}
$definition = $ast.Find({ param($node) $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq 'Wait-CiliumComponents' }, $false)
. ([scriptblock]::Create($definition.Extent.Text))
$sequence = [Collections.Generic.List[string]]::new()
function Repair-StaleCiliumEndpoints { $sequence.Add('repair') }
function Wait-CiliumNodePods { param($TimeoutSeconds); if ($TimeoutSeconds -ne 7) { throw 'Lost readiness deadline' }; $sequence.Add('current-boot') }
function Wait-CiliumEndpoints { param($TimeoutSeconds); if ($TimeoutSeconds -ne 7) { throw 'Lost endpoint deadline' }; $sequence.Add('endpoints') }
function Invoke-Native {
    param($FilePath,$Arguments)
    if ($FilePath -cne 'kubectl' -or ($Arguments[0..1] -join '|') -cne '--kubeconfig|fixture-config') { throw 'Wrong rollout target' }
    if ($Arguments -contains 'rollout') { $sequence.Add($Arguments[-2]) } else { $sequence.Add('nodes') }
}
Wait-CiliumComponents -TimeoutSeconds 7
if (($sequence -join '|') -cne 'repair|current-boot|daemonset/cilium|daemonset/cilium-envoy|deployment/cilium-operator|nodes|endpoints') { throw 'Cilium recovery waited on cached state before the current-boot barrier' }
$smoke = $ast.Find({ param($node) $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq 'Invoke-NetworkPolicySmoke' }, $false)
$assignment = $smoke.Find({ param($node) $node -is [Management.Automation.Language.AssignmentStatementAst] -and $node.Left.VariablePath.UserPath -eq 'request' }, $true)
$expression = $assignment.Find({ param($node) $node -is [Management.Automation.Language.ScriptBlockExpressionAst] }, $true)
$request = [scriptblock]::Create($expression.ScriptBlock.Extent.Text.TrimStart('{').TrimEnd('}'))
$serverIP = '10.0.0.1'
$marker = 'current-marker'
function Invoke-ChaimirProcess {
    param($FilePath,$TimeoutSeconds,$Arguments)
    $expected = $runtimeKubectlArgs + @('--request-timeout=15s','-n','fixture-namespace','exec','client','--','timeout','4','bash','-c')
    if ($FilePath -cne 'kubectl' -or $TimeoutSeconds -ne 20 -or ($Arguments[0..($expected.Count-1)] -join '|') -cne ($expected -join '|') -or
        ($Arguments[-3..-1] -join '|') -cne '--|10.0.0.1|current-marker') { throw 'Incorrect bounded native network probe' }
    $probe.Queries++
    $code = if ($probe.Mode -in @('denied','outer-timeout') -or ($probe.Mode -ceq 'allow-retry' -and $probe.Queries -eq 1) -or ($probe.Mode -ceq 'deny-retry' -and $probe.Queries -gt 1)) { 124 } else { 0 }
    if ($probe.Mode -ceq 'tool-error') { $code = 1 }
    @{ Code = $code; TimedOut = ($probe.Mode -ceq 'outer-timeout'); Stdout = $(if ($probe.Mode -ceq 'wrong-echo') { 'old-marker' } else { $marker }); Text = 'fixture process result' }
}
foreach ($case in @(
    @{ Mode = 'allowed'; Allowed = $true; Pass = $true },
    @{ Mode = 'denied'; Allowed = $false; Pass = $true },
    @{ Mode = 'wrong-echo'; Allowed = $true; Pass = $false },
    @{ Mode = 'tool-error'; Allowed = $false; Pass = $false },
    @{ Mode = 'outer-timeout'; Allowed = $false; Pass = $false },
    @{ Mode = 'allow-retry'; Allowed = $true; Pass = $true },
    @{ Mode = 'deny-retry'; Allowed = $false; Pass = $true }
)) {
    $probe = @{ Mode = $case.Mode; Queries = 0 }
    $accepted = $false
    try { & $request 'fixture-namespace' $case.Allowed; $accepted = $true } catch {}
    if ($accepted -ne $case.Pass) { throw "Incorrect native NetworkPolicy outcome: $($case.Mode)" }
    if ($case.Mode -like '*-retry' -and $probe.Queries -ne 2) { throw 'NetworkPolicy did not wait for the actual decision' }
}
''', encoding="utf-8")
        state = run([powershell, "-NoProfile", "-File", str(harness), str(root), str(fixture)])
        if state.returncode:
            raise RuntimeError(state.stderr.decode(errors="replace") + state.stdout.decode(errors="replace"))
    print(f"PASS pinned Cilium Helm rendering, manifest security, idempotence, unrelated resource preservation, five render rejection cases, {len(cases)} production security checks, 11 current-boot readiness cases and seven native network probe outcomes")


if __name__ == "__main__":
    main()
