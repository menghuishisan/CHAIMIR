param(
    [string]$Base,
    [switch]$PullRequest,
    [switch]$All
)

$ErrorActionPreference = 'Stop'
Import-Module ./images/lib/ImageMetadata.psm1
$root = (Get-Location).Path
$catalog = Get-ChaimirImageCatalog -ImagesRoot (Join-Path $root 'images')
$manifests = @{}
$dependencies = @{}
foreach ($entry in ($catalog.Values | Sort-Object Image)) {
    if (-not $entry.Deployable -or $entry.SourceType -eq 'upstream-pinned' -or $entry.Image.StartsWith('service/')) { continue }
    $paths = Resolve-ChaimirImageBuildPaths -RepoRoot $root -ManifestPath $entry.Manifest
    $sources = Get-ChaimirImageBuildSources -ManifestPath $entry.Manifest -DockerfileText (Get-Content -LiteralPath $paths.Dockerfile -Raw)
    $manifests[$entry.Image] = $entry.Manifest
    $dependencies[$entry.Image] = @($sources.Values | Where-Object { -not $_.Contains('@') } | Sort-Object -Unique)
}

if (-not $All -and $Base -ceq ('0' * 40)) { $All = $true }
if (-not $All) {
    if ($Base -cnotmatch '^[a-f0-9]{40}$') { throw "Invalid base commit: $Base" }
    $baseType = git cat-file -t $Base
    if ($LASTEXITCODE -ne 0 -or $baseType -cne 'commit') { throw "Base is not a usable commit: $Base" }
    if ($PullRequest) {
        $Base = git merge-base $Base HEAD
        if ($LASTEXITCODE -ne 0) { throw 'Cannot determine the pull request comparison base' }
    }
    git diff --quiet $Base -- .github/workflows/images.yml .github/workflows/image-build-wave.yml deploy/ci/select-common-images.ps1 deploy/ci/image-build-plan.py
    if ($LASTEXITCODE -gt 1) { throw 'Cannot compare common image orchestration inputs' }
    $All = $LASTEXITCODE -eq 1
}
$selected = if ($All) {
    $result = @{}
    foreach ($image in $manifests.Keys) { $result[$image] = $true }
    $result
} else {
    Get-ChaimirImageInputChanges -RepoRoot $root -FromCommit $Base -Manifests $manifests
}

$promoted = Read-ChaimirDigestLock -Path ./images/image-digests.lock -Required
$consumers = @{}
foreach ($image in $dependencies.Keys) {
    foreach ($parent in $dependencies[$image]) { $consumers[$parent] += @($image) }
}
$selectedDependencies = Get-ChaimirCandidateBuildGraph -Images @($selected.Keys) -DigestLock $promoted -Consumers $consumers -ReadDependencies {
    param($name)
    if (-not $dependencies.ContainsKey($name)) { throw "Unpublished dependency cannot be built by this workflow: $name" }
    $dependencies[$name]
}
$items = @{}
foreach ($image in $selectedDependencies.Keys) {
    $items[$image] = @{
        logical = $image
        safe = $image.Replace('/', '-')
        required_candidates = $selectedDependencies[$image] -join ' '
    }
}
$waves = @(Get-ChaimirImageBuildWaves -Dependencies $selectedDependencies)
$ordered = @(foreach ($wave in $waves) { foreach ($image in $wave.Images) { $items[$image] } })
$OutputEncoding = [System.Text.UTF8Encoding]::new($false)
ConvertTo-Json -Compress -Depth 4 -InputObject $ordered | python ./deploy/ci/image-build-plan.py
if ($LASTEXITCODE -ne 0) { throw 'Cannot plan common image builds' }
