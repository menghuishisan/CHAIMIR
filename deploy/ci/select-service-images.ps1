param(
    [Parameter(Mandatory)][ValidateSet('backend', 'frontend')][string]$Group,
    [string]$Base,
    [string]$Rebuild
)

$ErrorActionPreference = 'Stop'
Import-Module ./images/lib/ImageMetadata.psm1
$null = Read-ChaimirTrivyLock -RepoRoot .

function Test-Changed([string[]]$Paths) {
    $pathsChanged = @(git diff --name-only --no-renames $Base HEAD -- @Paths)
    if ($LASTEXITCODE -ne 0) { throw "Cannot compare service image inputs against $Base" }
    return $pathsChanged.Count -gt 0
}

$services = if ($Group -eq 'frontend') { @('frontend') } else { @('backend', 'migrate', 'cron') }
$lockPath = 'images/image-digests.lock'
$current = Read-ChaimirDigestLock -Path $lockPath -Required
$previous = @{}
if ($Rebuild -and $Rebuild -cnotin $services) { throw "Invalid $Group image rebuild: $Rebuild" }
if (-not $Rebuild -or $Group -eq 'backend') {
    if ($Rebuild -or -not $Base -or $Base -ceq ('0' * 40)) {
        $Base = git rev-parse --verify 'HEAD^1'
        if ($LASTEXITCODE -ne 0) { throw 'Cannot determine the previous commit' }
    }
    if ($Base -cnotmatch '^[0-9a-f]{40}$') { throw "Invalid base commit: $Base" }
    $baseType = git cat-file -t $Base
    if ($LASTEXITCODE -ne 0 -or $baseType -cne 'commit') { throw "Base is not a usable commit: $Base" }
}
if (-not $Rebuild) {
    $previousLock = git ls-tree --name-only $Base -- $lockPath
    if ($LASTEXITCODE -ne 0) { throw "Cannot read tree for base commit $Base" }
    if ($previousLock) {
        $revision = "${Base}:$lockPath"
        $lines = @(git show $revision)
        if ($LASTEXITCODE -ne 0) { throw "Cannot read $revision" }
        $previous = Read-ChaimirDigestLock -Path $revision -Lines $lines
    }
}

$sourceDir = if ($Group -eq 'frontend') { 'frontend/' } else { 'backend/' }
$sharedChanged = -not $Rebuild -and (Test-Changed -Paths @(
    $sourceDir, '.dockerignore', 'deploy/ci/build-scan-sign-push/', 'deploy/ci/setup-image-signing/',
    'deploy/ci/trivy.yaml', 'deploy/ci/trivy.env',
    'images/lib/ImageMetadata.psm1'
))

$selected = @{}
$root = (Get-Location).Path
foreach ($service in $services) {
    $logical = "service/$service"
    $directory = "images/$logical"
    $paths = @("$directory/")
    if ($service -eq 'migrate') {
        $paths += @('tool', 'infra', 'runtime', 'judger') | ForEach-Object { ":(glob)images/$_/**/manifest.yaml" }
    }
    if ($Rebuild -and $service -cne $Rebuild) { continue }
    $manifest = Join-Path $root "$directory/manifest.yaml"
    $build = Resolve-ChaimirImageBuildPaths -RepoRoot $root -ManifestPath $manifest
    $recipe = (Resolve-Path -LiteralPath $build.Dockerfile -Relative).Replace('\', '/') -replace '^\./', ''
    $paths += ":(literal)$recipe"
    $sources = Get-ChaimirImageBuildSources -ManifestPath $manifest `
        -DockerfileText (Get-Content -LiteralPath $build.Dockerfile -Raw)
    $needsBuild = $Rebuild -or $sharedChanged -or (Test-Changed -Paths $paths)
    if (-not $needsBuild -and $previous[$logical] -eq $current[$logical]) {
        $needsBuild = [bool]($sources.Values | Where-Object {
            -not $_.Contains('@') -and $previous[$_] -ne $current[$_]
        })
    }
    if ($needsBuild) {
        $null = Resolve-ChaimirImageBuildArguments -Sources $sources -Registry 'unused.invalid' -DigestLock $current
        $selected[$service] = $true
    }
}

$outputs = @("required=$($selected.Count -gt 0)".ToLowerInvariant())
if ($Group -eq 'backend' -and $selected.Count -gt 0) {
    $outputs += "comparison_base=$Base"
}
foreach ($service in $services) {
    $outputs += "${service}_required=$($selected.ContainsKey($service))".ToLowerInvariant()
}
Add-Content -LiteralPath $env:GITHUB_OUTPUT -Value $outputs -Encoding utf8
