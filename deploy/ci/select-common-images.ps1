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
    git diff --quiet $Base -- .github/workflows/images.yml .github/workflows/image-build-wave.yml deploy/ci/select-common-images.ps1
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

# A rebuilt base changes its consumers even when their own repository inputs are unchanged.
do {
    $added = $false
    foreach ($image in $manifests.Keys) {
        if ($selected.ContainsKey($image)) { continue }
        if ($dependencies[$image] | Where-Object { $selected.ContainsKey($_) }) {
            $selected[$image] = $true
            $added = $true
        }
    }
} while ($added)
$selectedDependencies = @{}
$items = @{}
foreach ($image in $selected.Keys) {
    $required = @($dependencies[$image] | Where-Object { $selected.ContainsKey($_) })
    $selectedDependencies[$image] = $required
    $items[$image] = @{
        logical = $image
        safe = $image.Replace('/', '-')
        required_candidates = $required -join ' '
    }
}
$waves = @(Get-ChaimirImageBuildWaves -Dependencies $selectedDependencies)
if ($waves.Count -gt 3) { throw "通用镜像依赖需要 $($waves.Count) 批，流水线最多支持 3 批" }
$outputs = @(for ($index = 0; $index -lt 3; $index++) {
    $entries = @(if ($index -lt $waves.Count) { foreach ($image in $waves[$index].Images) { $items[$image] } })
    $matrix = ConvertTo-Json -Compress -Depth 4 -InputObject @{ include = $entries }
    "wave_$index=$matrix"
})
Add-Content -LiteralPath $env:GITHUB_OUTPUT -Value $outputs -Encoding utf8
