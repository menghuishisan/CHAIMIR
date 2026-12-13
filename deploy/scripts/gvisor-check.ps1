[CmdletBinding()]
param([Parameter(Mandatory)][string]$KubeconfigPath)

$ErrorActionPreference = 'Stop'
$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '../..')).Path
Import-Module (Join-Path $repoRoot 'images/lib/ImageMetadata.psm1') -ErrorAction Stop
Import-Module (Join-Path $PSScriptRoot 'lib/GvisorRuntime.psm1') -ErrorAction Stop
$path = (Resolve-Path -LiteralPath $KubeconfigPath -ErrorAction Stop).Path
$kubectl = if ([Environment]::OSVersion.Platform -eq [PlatformID]::Win32NT) { 'kubectl.exe' } else { 'kubectl' }
$target = Invoke-ChaimirProcess -FilePath $kubectl -Arguments @('--kubeconfig', $path, 'config', 'view', '--minify', '-o', 'json') -TimeoutSeconds 30
if ($target.Code -ne 0) { throw "Cannot read the selected gVisor kubeconfig: $($target.Text)" }
$config = $target.Stdout | ConvertFrom-Json
$context = [string]$config.'current-context'
if (-not $context -or @($config.clusters).Count -ne 1 -or -not $config.clusters[0].cluster.server) {
    throw 'The selected gVisor kubeconfig must contain a current context and an API endpoint'
}
if ($context -ceq 'kind-chaimir-cilium') {
    $canonical = (Resolve-Path (Join-Path $repoRoot 'deploy/config/supply-chain.kubeconfig')).Path
    if ($path -ine $canonical) { throw 'Use the canonical kubeconfig for the project Kind cluster' }
    & (Join-Path $PSScriptRoot 'cilium-cluster.ps1') -Action GvisorCheck
    return
}

$arguments = @('--kubeconfig', $path, '--context', $context)
Assert-ChaimirGvisorRuntimeClass -KubectlArguments $arguments
$states = @(Get-ChaimirGvisorNodeState -KubectlArguments $arguments -EligibleOnly)
$project = Read-ChaimirEnvFile -Path (Join-Path $repoRoot 'deploy/config/chaimir.env') -RequiredKeys @('IMAGE_REGISTRY')
$registry = Get-ChaimirCanonicalRegistry -Config $project
$lock = Read-ChaimirDigestLock -Path (Join-Path $repoRoot 'images/image-digests.lock') -Required
$image = Resolve-ChaimirLockedImageReference $lock $registry 'tool/workspace'
Invoke-ChaimirGvisorKernelProbe -KubectlArguments $arguments -Nodes @($states | ForEach-Object Name) -WorkspaceImage $image
