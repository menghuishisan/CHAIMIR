[CmdletBinding()]
param()
$ErrorActionPreference = 'Stop'
$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '../..')).Path
$fixture = Join-Path ([IO.Path]::GetTempPath()) ('chaimir-kind-image-' + [guid]::NewGuid().ToString('N'))
$module = Import-Module (Join-Path $repoRoot 'deploy/scripts/lib/KindNodeImage.psm1') -PassThru
$manifestSource = [IO.File]::ReadAllText((Join-Path $repoRoot 'images/infra/kind-node/manifest.yaml'))
$digest = 'sha256:' + ('a' * 64)
$nodeImage = "registry.chaimir.io/infra/kind-node@$digest"
$probe = @{ Case = ''; Calls = @(); Image = $nodeImage; Id = ('sha256:' + ('b' * 64)) }
$originalHost = $env:DOCKER_HOST
$originalConfig = $env:DOCKER_CONFIG
$originalContext = $env:DOCKER_CONTEXT
try {
    [void][IO.Directory]::CreateDirectory((Join-Path $fixture 'images/infra/kind-node'))
    [void][IO.Directory]::CreateDirectory((Join-Path $fixture 'deploy/config'))
    $manifest = Join-Path $fixture 'images/infra/kind-node/manifest.yaml'
    $lock = Join-Path $fixture 'images/image-digests.lock'
    $config = Join-Path $fixture 'deploy/config/chaimir.env'
    & $module {
        param($Probe)
        $script:probe = $Probe
        function script:Invoke-ChaimirDocker {
            param([string[]]$Arguments, [int]$TimeoutSeconds)
            if ($TimeoutSeconds -ne 30) { throw 'Expected bounded node reads' }
            $script:probe.Calls += $Arguments -join '|'
            if (($Arguments -join '|') -ceq "image|inspect|--format|{{.Id}}|$($script:probe.Image)") {
                if ($script:probe.Case -eq 'image-missing') { return @{ Code = 1; Text = '' } }
                return @{ Code = 0; Text = $(if ($script:probe.Case -eq 'bad-id') { 'tag' } else { $script:probe.Id }) }
            }
            if ($Arguments.Count -ne 4 -or $Arguments[0] -cne 'inspect' -or $Arguments[1] -cne '--format' -or
                $Arguments[2] -cne '{"id":{{json .Image}},"reference":{{json .Config.Image}},"cluster":{{json (index .Config.Labels "io.x-k8s.kind.cluster")}}}' -or
                $Arguments[3] -cne 'fixture-node') { throw 'Unexpected node operation' }
            if ($script:probe.Case -eq 'inspect-failed') { return @{ Code = 1; Text = '' } }
            if ($script:probe.Case -eq 'bad-json') { return @{ Code = 0; Text = '{' } }
            $state = @{ id = $script:probe.Id; reference = $script:probe.Image; cluster = 'fixture' }
            switch ($script:probe.Case) {
                'wrong-cluster' { $state.cluster = 'unrelated' }
                'wrong-id' { $state.id = 'sha256:' + ('c' * 64) }
                'same-tag' { $state.reference = 'registry.chaimir.io/infra/kind-node:latest' }
            }
            return @{ Code = 0; Text = (ConvertTo-Json -InputObject $state -Depth 8 -Compress) }
        }
    } $probe
    foreach ($case in 'blocked','missing-lock','absent','false','string','mismatch','wrong-status','valid') {
        $probe.Calls = @()
        [IO.File]::WriteAllText($manifest, $(if ($case -eq 'blocked') { $manifestSource } else { $manifestSource.Replace('deployable: false', 'deployable: true') }))
        [IO.File]::WriteAllText($lock, $(if ($case -eq 'missing-lock') { '' } else { "infra/kind-node $digest" }))
        $proof = @{ image_url = $nodeImage; digest = $digest; cosign_verified = $true; trivy_status = 'passed' }
        switch ($case) {
            'false' { $proof.cosign_verified = $false }
            'string' { $proof.cosign_verified = 'true' }
            'mismatch' { $proof.digest = 'sha256:' + ('c' * 64) }
            'wrong-status' { $proof.trivy_status = 'pending' }
        }
        $proofs = @($proof)
        if ($case -eq 'absent') { $proofs = @() }
        $json = ConvertTo-Json -InputObject $proofs -Compress
        [IO.File]::WriteAllLines($config, @('IMAGE_REGISTRY=registry.chaimir.io', 'SUPPLY_CHAIN_REGISTRY=registry.chaimir.io',
            'SUPPLY_CHAIN_REGISTRY_ENDPOINT=registry.chaimir.io', 'SUPPLY_CHAIN_HARBOR_EXTERNAL_URL=https://registry.chaimir.io',
            "PLATFORM_IMAGE_ATTESTATIONS_JSON=$json"))
        $accepted = $false
        try {
            $actual = Resolve-ChaimirKindNodeImage -RepoRoot $fixture
            $accepted = $actual -ceq $nodeImage
        } catch {
            if (-not $_.Exception.Message.Contains($(if ($case -eq 'blocked') { 'Kind node release is blocked' } else { 'infra/kind-node is not approved' }))) { throw }
        }
        if ($accepted -ne ($case -eq 'valid') -or $probe.Calls.Count -ne 0) { throw "Invalid approval behavior: $case" }
    }
    foreach ($case in 'valid','wrong-cluster','wrong-id','same-tag','image-missing','bad-id','inspect-failed','bad-json') {
        $probe.Case = $case
        $probe.Calls = @()
        $accepted = $false
        try { Assert-ChaimirKindNodeImage -Image $nodeImage -Nodes @('fixture-node') -ClusterName 'fixture'; $accepted = $true } catch {}
        if ($accepted -ne ($case -eq 'valid')) { throw "Invalid image identity behavior: $case" }
        if ($probe.Calls.Count -ne $(if ($case -in @('image-missing','bad-id')) { 1 } else { 2 })) { throw 'Unexpected node reads' }
    }
    $probe.Case = 'valid'
    $clusterName = 'fixture'
    $ast = [Management.Automation.Language.Parser]::ParseFile((Join-Path $repoRoot 'deploy/scripts/cilium-cluster.ps1'), [ref]$null, [ref]$null)
    foreach ($name in 'Ensure-Cluster','Assert-ClusterNodeImages','New-ClusterNodes') {
        $definition = $ast.Find({ param($node) $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -ceq $name }, $false)
        . ([scriptblock]::Create($definition.Extent.Text))
    }
    $trace = @{ Events = @() }
    function Get-Kind { 'Invoke-KindFixture' }
    function Invoke-KindFixture {
        $global:LASTEXITCODE = 0
        if (($args -join '|') -ceq 'get|clusters') { 'fixture'; return }
        if (($args -join '|') -ceq 'get|nodes|--name|fixture') { 'fixture-node'; return }
        $trace.Events += 'unexpected-kind-write'
        throw 'Unexpected Kind operation'
    }
    function Resume-ClusterNodes { $trace.Events += 'resume' }
    function Wait-KubernetesApi { $trace.Events += 'ready' }
    foreach ($case in 'wrong-cluster','wrong-id','same-tag','image-missing','inspect-failed') {
        $probe.Case = $case
        $probe.Calls = @()
        $trace.Events = @()
        $failed = $false
        try { Ensure-Cluster -RequireExisting } catch { $failed = $true }
        if (-not $failed -or $trace.Events.Count -ne 0) { throw "Recovery mutated an unapproved node: $case" }
    }
    $dockerConfigPath = Join-Path $fixture 'deploy/config/auth/config.json'
    $kindConfigPath = Join-Path $fixture 'kind.yaml'
    $runtimeKubeconfigPath = Join-Path $fixture 'runtime.kubeconfig'
    function Invoke-ChaimirDocker {
        param([string[]]$Arguments, [int]$TimeoutSeconds)
        if (($Arguments -join '|') -cne 'context|inspect|--format|{{.Endpoints.docker.Host}}' -or $TimeoutSeconds -ne 30 -or
            $env:DOCKER_CONFIG -cne 'unrelated-auth') { throw 'Resolved the engine after switching credentials' }
        return @{ Code = 0; Text = 'npipe://fixture-engine' }
    }
    function Invoke-Native {
        param([string]$FilePath, [string[]]$Arguments)
        if ($env:DOCKER_HOST -cne 'npipe://fixture-engine' -or $env:DOCKER_CONFIG -cne (Split-Path -Parent $dockerConfigPath) -or $env:DOCKER_CONTEXT) { throw 'Wrong Kind Docker target' }
        if ($FilePath -ceq 'docker' -and ($Arguments -join '|') -ceq "pull|$nodeImage") {
            $trace.Events += 'pull'
            if ($probe.Case -eq 'pull-fail') { throw 'fixture pull failure' }
        } elseif ($FilePath -ceq 'fixture-kind' -and ($Arguments -join '|') -ceq
            (@('create','cluster','--name',$clusterName,'--config',$kindConfigPath,'--image',$nodeImage,'--kubeconfig',$runtimeKubeconfigPath) -join '|')) {
            $trace.Events += 'create'
            if ($probe.Case -eq 'create-fail') { throw 'fixture create failure' }
        } else { throw 'Unexpected Kind creation arguments' }
    }
    foreach ($case in 'valid','pull-fail','create-fail') {
        $probe.Case = $case
        $trace.Events = @()
        $env:DOCKER_HOST = $null
        $env:DOCKER_CONFIG = 'unrelated-auth'
        $env:DOCKER_CONTEXT = 'unrelated-context'
        $failed = $false
        try { New-ClusterNodes -Kind 'fixture-kind' } catch { $failed = $true }
        $expected = if ($case -eq 'pull-fail') { 'pull' } else { 'pull create' }
        if (($trace.Events -join ' ') -cne $expected -or $failed -ne ($case -ne 'valid') -or
            $env:DOCKER_HOST -or $env:DOCKER_CONFIG -cne 'unrelated-auth' -or
            $env:DOCKER_CONTEXT -cne 'unrelated-context') { throw "Creation did not preserve the caller: $case" }
    }
    $metadata = Import-Module (Join-Path $repoRoot 'images/lib/ImageMetadata.psm1') -PassThru -Force
    & $metadata {
        param($Root)
        $probe = @{ Case = ''; Directory = ''; Calls = @() }
        function script:Invoke-ChaimirDocker {
            param([string[]]$Arguments, [int]$TimeoutSeconds, [hashtable]$Environment)
            $probe.Calls += $Arguments[0]
            if ($Arguments[0] -ceq 'rm') {
                if ($TimeoutSeconds -ne 60 -or $Environment['DOCKER_CONFIG'] -cne 'fixture-credentials' -or
                    $Arguments[1] -cne '--force' -or $Arguments[2] -cne '--volumes' -or
                    $Arguments[3] -cnotmatch '^chaimir-image-preloads-[0-9a-f]{32}$') { throw 'Unexpected export cleanup' }
                if ($probe.Case -in 'cleanup-fail','both-fail','copy-cleanup-fail') { return @{ Code = 1; Text = 'fixture cleanup failure' } }
                return @{ Code = 1; Text = 'No such container' }
            }
            if ($Arguments[0] -ceq 'run') {
              if ($TimeoutSeconds -ne 600 -or $Environment['DOCKER_CONFIG'] -cne 'fixture-credentials' -or
                ($Arguments -join '|') -notlike '*--network|none|--cap-drop|ALL|--security-opt|no-new-privileges=true*' -or
                $Arguments[-5] -cne 'fixture-node-image' -or $Arguments[-4] -cne '-ec' -or
                $Arguments[-3] -cne 'mkdir /output && exec /kind/bin/export-preloads "$1" /output' -or
                $Arguments[-2] -cne 'export-preloads' -or $Arguments[-1] -cne '/kind/preload-images.lock' -or
                $Arguments -contains '--volume' -or $Arguments -contains '--rm') {
                throw 'Unexpected preload export execution'
              }
              if ($probe.Case -in 'export-fail','both-fail') { return @{ Code = 1; Text = 'fixture export failure' } }
              return @{ Code = 0; Text = '' }
            }
            if ($Arguments[0] -cne 'cp' -or $TimeoutSeconds -ne 600 -or
                $Environment['DOCKER_CONFIG'] -cne 'fixture-credentials' -or
                $Arguments[1] -cnotmatch '^chaimir-image-preloads-[0-9a-f]{32}:/output/\.$' -or
                $Arguments[2] -cne $probe.Directory) {
                throw 'Unexpected preload copy execution'
            }
            if ($probe.Case -in 'copy-fail','copy-cleanup-fail') { return @{ Code = 1; Text = 'fixture copy failure' } }
            $line = 'registry.test.invalid/infra/component:v1 sha256:' + ('a' * 64)
            $lines = @($line)
            if ($probe.Case -eq 'duplicate') { $lines += $line }
            if ($probe.Case -eq 'bad-digest') { $lines = @('registry.test.invalid/infra/component:v1 sha256:bad') }
            if ($probe.Case -eq 'empty-inventory') { $lines = @() }
            [IO.File]::WriteAllLines((Join-Path $probe.Directory 'preload-images.lock'), [string[]]$lines)
            if ($probe.Case -ne 'missing-archive') { [IO.File]::WriteAllText((Join-Path $probe.Directory '1.tar'), 'fixture archive') }
            if ($probe.Case -eq 'extra-file') { [IO.File]::WriteAllText((Join-Path $probe.Directory 'unexpected.json'), '{}') }
            return @{ Code = 0; Text = '' }
        }
        foreach ($case in 'valid','export-fail','cleanup-fail','both-fail','copy-fail','copy-cleanup-fail','duplicate','bad-digest','empty-inventory','missing-archive','extra-file') {
            $probe.Case = $case
            $probe.Calls = @()
            $probe.Directory = Join-Path $Root $case
            $accepted = $false
            $failure = ''
            try {
                $archives = @(Export-ChaimirImagePreloads -Image 'fixture-node-image' -Inventory '/kind/preload-images.lock' -Directory $probe.Directory -Environment @{ DOCKER_CONFIG = 'fixture-credentials' })
                $accepted = $archives.Count -eq 1 -and $archives[0].Reference -ceq 'registry.test.invalid/infra/component:v1' -and $archives[0].Digest -ceq ('sha256:' + ('a' * 64))
            } catch { $failure = $_.Exception.Message }
            $expectedCalls = if ($case -in 'export-fail','both-fail') { 'run rm' } else { 'run cp rm' }
            if ($accepted -ne ($case -eq 'valid') -or ($probe.Calls -join ' ') -cne $expectedCalls) { throw "Invalid preload export behavior: $case; $failure" }
            if (($case -in 'export-fail','both-fail') -and $failure -notlike '*fixture export failure*') { throw 'Lost primary export failure' }
            if (($case -in 'cleanup-fail','both-fail','copy-cleanup-fail') -and $failure -notlike '*fixture cleanup failure*') { throw 'Lost export cleanup failure' }
            if (($case -in 'copy-fail','copy-cleanup-fail') -and $failure -notlike '*fixture copy failure*') { throw 'Lost archive copy failure' }
        }
        foreach ($inventory in 'relative.lock','/kind/../lock','/kind/./lock') {
            $probe.Calls = @()
            try {
                $null = Export-ChaimirImagePreloads -Image 'fixture' -Inventory $inventory -Directory (Join-Path $Root 'invalid')
                throw 'Accepted an invalid inventory path'
            } catch { if ($_.Exception.Message -notlike '*镜内绝对路径*') { throw } }
            if ($probe.Calls.Count -ne 0 -or (Test-Path -LiteralPath (Join-Path $Root 'invalid'))) { throw 'Invalid inventory reached side effects' }
        }
    } (Join-Path $fixture 'preload-export')
    Remove-Module $metadata
    Write-Host 'PASS preload export closure, primary failure preservation and bounded cleanup'
    Write-Host 'PASS Kind image approval, immutable identity, recovery rejection and credential cleanup'
} finally {
    $env:DOCKER_HOST = $originalHost
    $env:DOCKER_CONFIG = $originalConfig
    $env:DOCKER_CONTEXT = $originalContext
    Remove-Module $module -ErrorAction SilentlyContinue
    $resolved = [IO.Path]::GetFullPath($fixture)
    if ($resolved -cne [IO.Path]::Combine([IO.Path]::GetTempPath(), [IO.Path]::GetFileName($fixture)) -or
        [IO.Path]::GetFileName($fixture) -cnotmatch '\Achaimir-kind-image-[0-9a-f]{32}\z') { throw 'Unsafe test cleanup target' }
    if (Test-Path -LiteralPath $resolved) { Remove-Item -LiteralPath $resolved -Recurse }
}
