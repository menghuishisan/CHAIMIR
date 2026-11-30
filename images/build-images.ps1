# 本脚本按当前 manifest 构建 Chaimir 自建、薄封装和构建基座镜像,并生成 Harbor digest 候选锁。
param(
    [string]$Root = (Split-Path -Parent $MyInvocation.MyCommand.Path),
    [string]$Registry = $env:CHAIMIR_IMAGE_REGISTRY,
    [string]$RegistryEndpoint = $env:SUPPLY_CHAIN_REGISTRY_ENDPOINT,
    [string]$DockerConfig = $env:DOCKER_CONFIG,
    [string]$DigestLock = "",
    [string]$DigestLockOut = "",
    [string]$Tag = "",
    [string[]]$Images = @(),
    [string[]]$CleanupCandidateDigestLockPaths = @(),
    [string[]]$CleanupKeepTags = @(),
    [string]$Platform = "linux/amd64",
    [string]$BuildxBuilder = $env:BUILDX_BUILDER,
    [string]$BuildNetwork = $env:SUPPLY_CHAIN_BUILD_NETWORK,
    [int]$MaxAttempts = 3,
    [int]$RetryDelaySeconds = 10,
    [int]$BuildTimeoutSeconds = 1800,
    [switch]$NoCache
)

$ErrorActionPreference = "Stop"
$rootPath = (Resolve-Path -LiteralPath $Root).Path
$repoRoot = [IO.Path]::GetFullPath((Join-Path $rootPath '..'))
$formalDigestLock = Join-Path $repoRoot 'images/image-digests.lock'
if ([string]::IsNullOrWhiteSpace($DigestLock)) {
    $DigestLock = Join-Path $rootPath 'image-digests.lock'
}
if ([string]::IsNullOrWhiteSpace($DigestLockOut)) {
    throw "必须通过 -DigestLockOut 指定本次新候选锁"
}
$DigestLock = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($DigestLock)
$DigestLockOut = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($DigestLockOut)
if ($DigestLockOut -in @($DigestLock, $formalDigestLock, (Join-Path $PSScriptRoot 'image-digests.lock')) -or (Test-Path -LiteralPath $DigestLockOut)) {
    throw "-DigestLockOut 必须是新候选锁路径，不能覆盖依赖锁、正式锁或已有文件: $DigestLockOut"
}

# 从项目配置加载供应链网络参数,避免构建时遗漏代理导致依赖重复下载。
$deployDir = Join-Path (Split-Path -Parent $PSScriptRoot) 'deploy'
$projectConfigPath = Join-Path $deployDir 'config/chaimir.env'
$projectConfig = @{}
if (Test-Path -LiteralPath $projectConfigPath) {
    foreach ($line in Get-Content -LiteralPath $projectConfigPath) {
        if ($line -match '^\s*([A-Za-z_][A-Za-z0-9_]*)=(.*)\s*$') {
            $projectConfig[$Matches[1]] = $Matches[2]
        }
    }
    foreach ($key in @("SUPPLY_CHAIN_REGISTRY", "SUPPLY_CHAIN_REGISTRY_ENDPOINT", "SUPPLY_CHAIN_HTTP_PROXY", "SUPPLY_CHAIN_HTTPS_PROXY", "SUPPLY_CHAIN_NO_PROXY", "GO_MODULE_PROXY")) {
        $currentValue = [Environment]::GetEnvironmentVariable($key)
        if ([string]::IsNullOrWhiteSpace($currentValue) -and $projectConfig.ContainsKey($key)) {
            [Environment]::SetEnvironmentVariable($key, $projectConfig[$key], "Process")
        }
    }
    if ([string]::IsNullOrWhiteSpace($DockerConfig) -and $projectConfig.ContainsKey("SUPPLY_CHAIN_DOCKER_CONFIG_HOST_DIR")) {
        $dockerConfigValue = $projectConfig["SUPPLY_CHAIN_DOCKER_CONFIG_HOST_DIR"]
        $DockerConfig = if ([IO.Path]::IsPathRooted($dockerConfigValue)) {
            $dockerConfigValue
        } else {
            Join-Path $deployDir $dockerConfigValue
        }
    }
}
if (-not [string]::IsNullOrWhiteSpace($env:GO_MODULE_PROXY)) {
    $env:GO_MODULE_PROXY = $env:GO_MODULE_PROXY -replace '\|', ','
}

# 供应链 Registry 使用项目维护的 canonical CA;客户端必须显式校验证书链,不得退回 insecure。
$registryCaHostPath = $env:SUPPLY_CHAIN_REGISTRY_CA_HOST_PATH
if ([string]::IsNullOrWhiteSpace($registryCaHostPath) -and $projectConfig.ContainsKey("SUPPLY_CHAIN_REGISTRY_CA_HOST_PATH")) {
    $registryCaHostPath = $projectConfig["SUPPLY_CHAIN_REGISTRY_CA_HOST_PATH"]
}
if (-not [string]::IsNullOrWhiteSpace($registryCaHostPath) -and -not [IO.Path]::IsPathRooted($registryCaHostPath)) {
    $registryCaHostPath = Join-Path $deployDir $registryCaHostPath
}
if ([string]::IsNullOrWhiteSpace($registryCaHostPath) -or -not (Test-Path -LiteralPath $registryCaHostPath -PathType Leaf)) {
    throw "缺少供应链 Registry canonical CA,拒绝在未校验证书链的情况下构建: $registryCaHostPath"
}
if ($BuildTimeoutSeconds -le 0) {
    throw "BuildTimeoutSeconds 必须为正数"
}

Import-Module (Join-Path $PSScriptRoot "lib\ImageMetadata.psm1") -Force
Assert-ChaimirImageSelection -Images $Images


if ([string]::IsNullOrWhiteSpace($Registry)) {
    $Registry = $env:SUPPLY_CHAIN_REGISTRY
}
if ([string]::IsNullOrWhiteSpace($Registry)) {
    $Registry = $env:IMAGE_REGISTRY
}
if ([string]::IsNullOrWhiteSpace($Registry)) {
    throw "必须通过 -Registry 或 CHAIMIR_IMAGE_REGISTRY/SUPPLY_CHAIN_REGISTRY/IMAGE_REGISTRY 指定生产 Harbor registry"
}
if ([string]::IsNullOrWhiteSpace($RegistryEndpoint)) {
    $RegistryEndpoint = $Registry
}
if ([string]::IsNullOrWhiteSpace($Tag)) {
    throw "Tag 不能为空;生产候选构建必须显式声明发布标签"
}
if ([string]::IsNullOrWhiteSpace($Platform)) {
    throw "生产候选构建必须显式声明 Platform"
}
if ($MaxAttempts -lt 1) {
    throw "MaxAttempts 必须大于等于 1"
}

function Invoke-DockerCliWithTimeout {
    param([string[]]$Arguments, [int]$TimeoutSeconds)
    if (-not [string]::IsNullOrWhiteSpace($DockerConfig)) {
        $Arguments = @('--config', $DockerConfig) + $Arguments
    }
    Invoke-ChaimirDocker -Arguments $Arguments -TimeoutSeconds $TimeoutSeconds
}

# Invoke-DockerBuildWithRetry 只重试同一 builder 的完整构建推送,失败不发布本机同名旧镜像。
function Invoke-DockerBuildWithRetry {
    param(
        [string[]]$Arguments,
        [string]$Image,
        [string]$Context
    )
    $exitCode = 1
    for ($attempt = 1; $attempt -le $MaxAttempts; $attempt++) {
        Write-Host "Docker build attempt [$attempt/$MaxAttempts] $Image"
        $metadataPath = Join-Path ([IO.Path]::GetTempPath()) ('chaimir-build-' + [guid]::NewGuid().ToString('N') + '.json')
        try {
            $buildArgs = $Arguments + @('--metadata-file', $metadataPath, $Context)
            $buildResult = Invoke-DockerCliWithTimeout -Arguments $buildArgs -TimeoutSeconds $BuildTimeoutSeconds
            if (-not [string]::IsNullOrWhiteSpace($buildResult.Text)) { Write-Host $buildResult.Text }
            if ($buildResult.Code -eq 0) {
                $metadata = Get-Content -LiteralPath $metadataPath -Raw | ConvertFrom-Json
                $digest = $metadata.'containerimage.digest'
                if ($digest -isnot [string] -or $digest -cnotmatch '\Asha256:[0-9a-f]{64}\z') {
                    throw "构建推送元数据缺少有效摘要: $Image"
                }
                return $digest
            }
            $exitCode = $buildResult.Code
        } finally {
            [IO.File]::Delete($metadataPath)
        }
        Write-Warning "docker build 失败: $Image, attempt=$attempt, exit=$exitCode"

        if ($attempt -lt $MaxAttempts -and $RetryDelaySeconds -gt 0) {
            Start-Sleep -Seconds $RetryDelaySeconds
        }
    }
    throw "docker build 失败: $Image, exit=$exitCode"
}

$digestLockItems = Read-ChaimirDigestLock -Path $DigestLock -Required
$catalog = Get-ChaimirImageCatalog -ImagesRoot $rootPath
$selected = [System.Collections.Generic.List[object]]::new()
foreach ($entry in ($catalog.Values | Sort-Object Image)) {
    if ($entry.SourceType -notin @('platform-built', 'thin-wrapper', 'build-base')) { continue }
    $image = $entry.Image
    if (-not $entry.Deployable) {
        Write-Host "Skipping non-deployable image $image ($($entry.BlockReason))"
        continue
    }
    if ($Images.Count -gt 0 -and $image -notin $Images) {
        continue
    }
    $buildPaths = Resolve-ChaimirImageBuildPaths -RepoRoot $repoRoot -ManifestPath $entry.Manifest
    $contextPath = $buildPaths.Context
    $dockerfilePath = $buildPaths.Dockerfile
    if (-not (Test-Path -LiteralPath $contextPath)) {
        throw "$image 构建上下文不存在: $contextPath"
    }
    if (-not (Test-Path -LiteralPath $dockerfilePath)) {
        throw "$image Dockerfile 不存在: $dockerfilePath"
    }
    $dockerfileText = Get-Content -Raw -LiteralPath $dockerfilePath
    $imageSources = Get-ChaimirImageBuildSources -ManifestPath $entry.Manifest -DockerfileText $dockerfileText
    $dependencies = @($imageSources.Values | Where-Object { -not $_.Contains('@') })
    $selected.Add([pscustomobject]@{
        Image = $image
        Context = $contextPath
        Dockerfile = $dockerfilePath
        DockerfileText = $dockerfileText
        ImageSources = $imageSources
        Dependencies = $dependencies
        Ref = "$RegistryEndpoint/$image`:$Tag"
    })
}

# 先构建本批次里的依赖；未选中的镜像继续使用 digest 锁。
$selectedByImage = @{}
$dependenciesByImage = @{}
foreach ($item in $selected) {
    $selectedByImage[$item.Image] = $item
    $dependenciesByImage[$item.Image] = $item.Dependencies
}
foreach ($image in $Images) {
    if (-not $selectedByImage.ContainsKey($image)) { throw "所选镜像不能构建: $image" }
}
if ($selected.Count -eq 0) { throw '未找到可构建镜像' }
$selected = @(foreach ($wave in (Get-ChaimirImageBuildWaves -Dependencies $dependenciesByImage)) {
    foreach ($image in $wave.Images) { $selectedByImage[$image] }
})

foreach ($item in $selected) {
    $args = @("buildx", "build")
    if (-not [string]::IsNullOrWhiteSpace($BuildxBuilder)) {
        $args += @("--builder", $BuildxBuilder)
    }
    $args += @("--platform", $Platform, "--push", "--provenance=false", "--sbom=false", "-f", $item.Dockerfile, "-t", $item.Ref)
    if ($RegistryEndpoint -match ":\d+$") {
        $registryHost = ($RegistryEndpoint -replace "^https?://", "").Split("/")[0].Split(":")[0]
        $args += @("--add-host", "$registryHost`:host-gateway")
    }
    if ($NoCache) {
        $args += "--no-cache"
    }
    $buildArguments = Resolve-ChaimirImageBuildArguments -Sources $item.ImageSources -Registry $RegistryEndpoint -DigestLock $digestLockItems
    if ($item.DockerfileText -match "(?m)^\s*ARG\s+GO_MODULE_PROXY\b" -and -not [string]::IsNullOrWhiteSpace($env:GO_MODULE_PROXY)) {
        $buildArguments["GO_MODULE_PROXY"] = $env:GO_MODULE_PROXY
    }
    if ($item.DockerfileText -match "(?m)^\s*ARG\s+PIP_INDEX_URL\b" -and -not [string]::IsNullOrWhiteSpace($env:PIP_INDEX_URL)) {
        $buildArguments["PIP_INDEX_URL"] = $env:PIP_INDEX_URL
    }
    if ($item.DockerfileText -match "(?m)^\s*ARG\s+NPM_CONFIG_REGISTRY\b" -and -not [string]::IsNullOrWhiteSpace($env:NPM_CONFIG_REGISTRY)) {
        $buildArguments["NPM_CONFIG_REGISTRY"] = $env:NPM_CONFIG_REGISTRY
    }
    foreach ($key in $buildArguments.Keys | Sort-Object) {
        $args += @("--build-arg", "$key=$($buildArguments[$key])")
    }
    if ($BuildNetwork -ne "host") {
        $proxyBuildArgs = @(
            @('HTTP_PROXY', $env:SUPPLY_CHAIN_HTTP_PROXY),
            @('HTTPS_PROXY', $env:SUPPLY_CHAIN_HTTPS_PROXY),
            @('NO_PROXY', $env:SUPPLY_CHAIN_NO_PROXY),
            @('http_proxy', $env:SUPPLY_CHAIN_HTTP_PROXY),
            @('https_proxy', $env:SUPPLY_CHAIN_HTTPS_PROXY),
            @('no_proxy', $env:SUPPLY_CHAIN_NO_PROXY)
        )
        foreach ($proxyPair in $proxyBuildArgs) {
            if (-not [string]::IsNullOrWhiteSpace($proxyPair[1])) {
                $args += @('--build-arg', "$($proxyPair[0])=$($proxyPair[1])")
            }
        }
    }
    if (-not [string]::IsNullOrWhiteSpace($BuildNetwork)) {
        $args += @("--network", $BuildNetwork)
    }
    Write-Host "Building $($item.Image) -> $($item.Ref)"
    $digestLockItems[$item.Image] = Invoke-DockerBuildWithRetry -Arguments $args -Image $item.Image -Context $item.Context
    Write-Host "Locked $($item.Image) $($digestLockItems[$item.Image])"
}

$pendingLock = Join-Path ([IO.Path]::GetDirectoryName($DigestLockOut)) ('.candidate-' + [guid]::NewGuid().ToString('N') + '.lock')
try {
    Write-ChaimirDigestLock -Path $pendingLock -Items $digestLockItems
    $cleanupCandidateLocks = @($DigestLock, $pendingLock) + @($CleanupCandidateDigestLockPaths) | Where-Object { -not [string]::IsNullOrWhiteSpace($_) } | Select-Object -Unique
    $cleanupKeepTags = @($Tag) + @($CleanupKeepTags) | Where-Object { -not [string]::IsNullOrWhiteSpace($_) } | Select-Object -Unique
    & (Join-Path $PSScriptRoot 'cleanup-local-images.ps1') `
        -RepoRoot $repoRoot `
        -Registry $Registry `
        -DigestLockPath $formalDigestLock `
        -CandidateDigestLockPath $cleanupCandidateLocks `
        -KeepTags $cleanupKeepTags `
        -Apply
    [IO.File]::Move($pendingLock, $DigestLockOut)
} finally {
    if ([IO.File]::Exists($pendingLock)) { [IO.File]::Delete($pendingLock) }
}
Write-Host "Built and pushed $($selected.Count) image(s). registry=$Registry registry_endpoint=$RegistryEndpoint tag=$Tag digestLock=$DigestLockOut"
