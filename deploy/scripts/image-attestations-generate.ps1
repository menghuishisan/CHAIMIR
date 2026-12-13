# image-attestations-generate 执行候选/私有化镜像扫描、签名、验证并生成后端沙箱准入证明。
[CmdletBinding(PositionalBinding = $false)]
param(
    [string]$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path,
    [string]$ConfigPath = "",
    [string]$SecretPath = "",
    [string]$DigestLock = "",
    [string[]]$Images = @(),
    [string]$BackendEnvPath = "",
    [string]$DeployEnvPath = "",
    [string]$EvidenceDir = "",
    [string]$DigestFragmentsDir = "",
    [switch]$GenerateKeyIfMissing,
    [switch]$RefreshEnv,
    [int]$ToolMaxAttempts = 3,
    [int]$ToolRetryDelaySeconds = 5,
    [int]$ToolTimeoutSeconds = 1800
)

$ErrorActionPreference = "Stop"
$deliverFragments = -not [string]::IsNullOrWhiteSpace($DigestFragmentsDir)
if ($RefreshEnv.IsPresent -eq $deliverFragments) {
    throw "必须且只能指定 -DigestFragmentsDir 或 -RefreshEnv"
}
if ($RefreshEnv -and ($PSBoundParameters.ContainsKey('DigestLock') -or $PSBoundParameters.ContainsKey('Images'))) {
    throw "-RefreshEnv 只允许按正式 digest lock 全量重证；-DigestLock 和 -Images 仅用于片段交付"
}
if ($deliverFragments -and ($PSBoundParameters.ContainsKey('DeployEnvPath') -or $PSBoundParameters.ContainsKey('BackendEnvPath'))) {
    throw "-DeployEnvPath 和 -BackendEnvPath 仅用于 -RefreshEnv"
}
$RepoRoot = (Resolve-Path -LiteralPath $RepoRoot).Path
Import-Module (Join-Path $RepoRoot "images\lib\ImageMetadata.psm1") -Force
Assert-ChaimirImageSelection -Images $Images

if ($ToolMaxAttempts -lt 1) {
    throw "ToolMaxAttempts 必须大于等于 1"
}
if ($ToolRetryDelaySeconds -lt 0) {
    throw "ToolRetryDelaySeconds 不能小于 0"
}
if ($ToolTimeoutSeconds -lt 1) {
    throw "ToolTimeoutSeconds 必须大于等于 1"
}


if ([string]::IsNullOrWhiteSpace($ConfigPath)) {
    $ConfigPath = Join-Path $RepoRoot "deploy\config\chaimir.env"
}
if ([string]::IsNullOrWhiteSpace($SecretPath)) {
    $SecretPath = Join-Path $RepoRoot "deploy\config\supply-chain.secret.env"
}
if ([string]::IsNullOrWhiteSpace($DigestLock)) {
    $DigestLock = Join-Path $RepoRoot "images\image-digests.lock"
}
if ($RefreshEnv) {
    if ([string]::IsNullOrWhiteSpace($BackendEnvPath)) {
        $BackendEnvPath = Join-Path $RepoRoot "backend\.env"
    }
    if ([string]::IsNullOrWhiteSpace($DeployEnvPath)) {
        $DeployEnvPath = $ConfigPath
    }
    foreach ($envPath in @($DeployEnvPath, $BackendEnvPath)) {
        if (-not (Test-Path -LiteralPath $envPath -PathType Leaf)) { throw "缺少 env 文件: $envPath" }
    }
    $DeployEnvPath = (Resolve-Path -LiteralPath $DeployEnvPath).ProviderPath
    $BackendEnvPath = (Resolve-Path -LiteralPath $BackendEnvPath).ProviderPath
    $refreshPaths = @($DeployEnvPath, $BackendEnvPath) | Select-Object -Unique
}
if ([string]::IsNullOrWhiteSpace($EvidenceDir)) {
    $EvidenceDir = Join-Path $RepoRoot ".tmp\backend-functional-test\evidence"
}
$EvidenceDir = if ([System.IO.Path]::IsPathRooted($EvidenceDir)) {
    [System.IO.Path]::GetFullPath($EvidenceDir)
} else {
    [System.IO.Path]::GetFullPath((Join-Path $RepoRoot $EvidenceDir))
}
if ($deliverFragments) {
    $DigestFragmentsDir = if ([System.IO.Path]::IsPathRooted($DigestFragmentsDir)) {
        [System.IO.Path]::GetFullPath($DigestFragmentsDir)
    } else {
        [System.IO.Path]::GetFullPath((Join-Path $EvidenceDir $DigestFragmentsDir))
    }
    if (Test-Path -LiteralPath $DigestFragmentsDir) {
        throw "digest 片段交付目录必须是新路径: $DigestFragmentsDir"
    }
}

# Write-TextFile 统一写无 BOM UTF-8,避免 env/JSON 被 PowerShell 5 写入 BOM。
function Write-TextFile {
    param(
        [string]$Path,
        [string[]]$Lines
    )
    $encoding = New-Object System.Text.UTF8Encoding $false
    [System.IO.File]::WriteAllLines($Path, $Lines, $encoding)
}

# Resolve-DeployPath 支持配置使用 deploy/ 下相对路径或宿主机绝对路径。
function Resolve-DeployPath {
    param([string]$Value)
    if ([string]::IsNullOrWhiteSpace($Value)) {
        return ""
    }
    if ([System.IO.Path]::IsPathRooted($Value)) {
        return $Value
    }
    return (Join-Path (Join-Path $RepoRoot "deploy") $Value)
}

# Get-TrivyHighCriticalCounts 从同一次镜像扫描产出的 JSON 中汇总门禁严重度。
# 原始报告会作为证据保留，汇总仅用于让 blocked 条目可直接定位。
function Get-TrivyHighCriticalCounts {
    param([string]$Path)

    if (-not (Test-Path -LiteralPath $Path)) {
        return [pscustomobject]@{ High = -1; Critical = -1 }
    }

    try {
        $report = Get-Content -LiteralPath $Path -Raw | ConvertFrom-Json
    } catch {
        return [pscustomobject]@{ High = -1; Critical = -1 }
    }

    $high = 0
    $critical = 0
    foreach ($result in @($report.Results)) {
        foreach ($finding in @($result.Vulnerabilities)) {
            if ($finding.Severity -eq "HIGH") {
                $high++
            } elseif ($finding.Severity -eq "CRITICAL") {
                $critical++
            }
        }
    }
    return [pscustomobject]@{ High = $high; Critical = $critical }
}

# Invoke-ComposeTool 通过统一 Docker Compose 入口运行 Trivy/Cosign。
function Invoke-ComposeTool {
    param(
        [string]$Tool,
        [string[]]$ToolArgs,
        [string]$Context,
        [string]$PredicateFile,
        [string]$TrivyOutput,
        [string]$KeyGenerationDirectory
    )
    $composeArgs = @(
        "compose", "--project-name", "chaimir-supply-chain", "--env-file", $ConfigPath,
        "-f", "image-supply-chain.compose.yaml", "run", "--rm"
    )
    $environment = $toolEnvironment
    if ($Tool -ceq 'cosign') {
        $mount, $needsPassword = switch -CaseSensitive -Regex ($ToolArgs[0]) {
            '^generate-key-pair$' { "${KeyGenerationDirectory}:/cosign"; $true }
            '^(sign|attest)$'     { "${cosignKey}:/cosign/cosign.key:ro"; $true }
            '^(verify|verify-attestation)$' { "${cosignPub}:/cosign/cosign.pub:ro"; $false }
            default { throw "Unsupported Cosign operation: $($ToolArgs[0])" }
        }
        $composeArgs += @('--volume', $mount)
        if ($needsPassword) {
            $environment = $toolEnvironment.Clone()
            $environment['COSIGN_PASSWORD'] = $secret['COSIGN_PRIVATE_KEY_PASSWORD']
            $composeArgs += @('--env', 'COSIGN_PASSWORD')
        }
        if ($ToolArgs[0] -ceq 'attest') {
            $composeArgs += @('--volume', "${PredicateFile}:/predicate.json:ro")
        }
    }
    $composeArgs += $Tool
    $maxAttempts = if ($KeyGenerationDirectory) { 1 } else { $ToolMaxAttempts }
    for ($attempt = 1; $attempt -le $maxAttempts; $attempt++) {
        $argsForAttempt = $composeArgs
        if ($TrivyOutput) {
            $directory, $name = $TrivyOutput.Split('/')
            $attemptOutput = "$directory/.attempt-$attempt-$name"
            $attemptPath = Join-Path $runDirectory $attemptOutput
            $argsForAttempt += @($ToolArgs[0], '--output', "/evidence/$attemptOutput") + $ToolArgs[1..($ToolArgs.Length - 1)]
        } else {
            $argsForAttempt += $ToolArgs
        }
        $result = Invoke-ChaimirDocker -Arguments $argsForAttempt `
            -TimeoutSeconds $ToolTimeoutSeconds -WorkingDirectory (Join-Path $RepoRoot 'deploy') -Environment $environment
        if ($result.Text) { Write-Output $result.Text }
        $failure = if ($result.Code -ne 0) { "exit=$($result.Code)" } else { '' }
        if ($TrivyOutput) {
            $file = [IO.FileInfo]::new($attemptPath)
            $hasOutput = $file.Exists -and $file.Length -gt 0
            if (-not $failure -and -not $hasOutput) { $failure = "Trivy 未生成非空产物: $attemptPath" }
            if ($hasOutput -and (-not $failure -or $attempt -eq $maxAttempts)) {
                [IO.File]::Move($attemptPath, (Join-Path $runDirectory $TrivyOutput))
            }
        }
        if (-not $failure) { return }
        if ($attempt -eq $maxAttempts) { throw "$Context 失败, $failure" }
        Write-Warning "$Context 失败, $failure, 将在 $ToolRetryDelaySeconds 秒后重试 ($attempt/$maxAttempts)"
        if ($ToolRetryDelaySeconds -gt 0) { Start-Sleep -Seconds $ToolRetryDelaySeconds }
    }
}

function Test-CosignKeyPair {
    param([string]$Directory)
    foreach ($name in 'cosign.key', 'cosign.pub') {
        $file = [IO.FileInfo]::new((Join-Path $Directory $name))
        if (-not $file.Exists -or $file.Length -le 0) { return $false }
    }
    return $true
}

$ConfigPath = (Resolve-Path -LiteralPath $ConfigPath).Path
$scannerLock = Read-ChaimirTrivyLock -RepoRoot $RepoRoot
# Trivy decides freshness by time and schema, not the locked DB reference.
$lockValues = ($scannerLock.Keys | Sort-Object | ForEach-Object { "$_=$($scannerLock[$_])" }) -join "`n"
$hasher = [Security.Cryptography.SHA256]::Create()
try {
    $cacheScope = [BitConverter]::ToString($hasher.ComputeHash([Text.Encoding]::UTF8.GetBytes($lockValues))).Replace('-', '').ToLowerInvariant()
} finally { $hasher.Dispose() }
$toolEnvironment = $scannerLock + (Read-ChaimirDeploymentToolLock -RepoRoot $RepoRoot)
$toolEnvironment['SUPPLY_CHAIN_TRIVY_CACHE_SCOPE'] = $cacheScope
$config = Read-ChaimirEnvFile -Path $ConfigPath -RequiredKeys @(
    "SUPPLY_CHAIN_REGISTRY", "SUPPLY_CHAIN_REGISTRY_ENDPOINT", "SUPPLY_CHAIN_HARBOR_EXTERNAL_URL", "IMAGE_REGISTRY",
    "SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR"
)
$secret = Read-ChaimirEnvFile -Path $SecretPath -RequiredKeys @("COSIGN_PRIVATE_KEY_PASSWORD")
$registry = Get-ChaimirCanonicalRegistry -Config $config
if ($RefreshEnv) {
    foreach ($path in $refreshPaths) {
        $document = Read-ChaimirProjectionDocument -Path $path
        $null = Read-ChaimirAttestationEnv -Document $document -ExpectedRegistry $registry -AllowMissingProof
    }
}
# registryEndpoint 与规范 Registry 使用同一主机,禁止把端口转发或另一套地址写入证明结果。
$registryEndpoint = $registry
$digestItems = Read-ChaimirDigestLock -Path $DigestLock -Required
$selectedImages = if ($Images.Count -gt 0) { $Images } else { $digestItems.Keys }
if (@($selectedImages).Count -eq 0) {
    throw "digest lock 中没有可证明镜像: $DigestLock"
}
$catalog = Get-ChaimirImageCatalog -ImagesRoot (Join-Path $RepoRoot "images")
$items = @($selectedImages | Sort-Object | ForEach-Object {
    $image = $_
    if (-not $catalog.ContainsKey($image)) { throw "镜像缺少 manifest: $image" }
    $digest = $digestItems[$image]
    $upstream = $catalog[$image].Upstream
    if ($upstream) {
        if ($digest -and $digest -cne $upstream.Digest) {
            throw "digest lock 与 manifest.upstream.digest 不一致: $image"
        }
        $digest = $upstream.Digest
    } elseif (-not $digest) {
        throw "digest lock 缺少已选镜像 ${image}: $DigestLock"
    }
    [pscustomobject]@{ Image = $image; Digest = $digest }
})

New-Item -ItemType Directory -Force -Path $EvidenceDir | Out-Null
$runDirectory = Join-Path $EvidenceDir ('attestation-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $runDirectory | Out-Null
$toolEnvironment['SUPPLY_CHAIN_EVIDENCE_HOST_DIR'] = $runDirectory
$cosignDir = Resolve-DeployPath -Value $config["SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR"]
$cosignKey = Join-Path $cosignDir "cosign.key"
$cosignPub = Join-Path $cosignDir "cosign.pub"
if (-not (Test-CosignKeyPair -Directory $cosignDir)) {
    if (Test-Path -LiteralPath $cosignDir) {
        throw "Cosign 密钥目录已存在但不含完整的非空密钥对，未修改: $cosignDir"
    }
    if (-not $GenerateKeyIfMissing) {
        throw "缺少 Cosign 私钥或公钥: $cosignDir; 如需首次初始化请加 -GenerateKeyIfMissing"
    }
    $target = [IO.DirectoryInfo]::new($cosignDir)
    $staging = Join-Path $target.Parent.FullName ('.cosign-keygen-' + [guid]::NewGuid().ToString('N'))
    [void][IO.Directory]::CreateDirectory($staging)
    try {
        Invoke-ComposeTool -Tool 'cosign' -ToolArgs @('generate-key-pair', '--output-key-prefix', '/cosign/cosign') `
            -Context '生成 Cosign 密钥' -KeyGenerationDirectory $staging
        if (-not (Test-CosignKeyPair -Directory $staging)) {
            throw 'Cosign 未生成完整的非空密钥对，未发布密钥目录'
        }
        [IO.Directory]::Move($staging, $target.FullName)
    } finally {
        if ([IO.Directory]::Exists($staging)) {
            foreach ($file in [IO.Directory]::EnumerateFiles($staging)) { [IO.File]::Delete($file) }
            [IO.Directory]::Delete($staging)
        }
    }
}

$dockerConfigDir = $config["SUPPLY_CHAIN_DOCKER_CONFIG_HOST_DIR"]
$preloadExportEnvironment = @{}
if (-not [string]::IsNullOrWhiteSpace($dockerConfigDir)) {
    $resolvedDockerConfig = Resolve-DeployPath -Value $dockerConfigDir
    if (-not (Test-Path -LiteralPath (Join-Path $resolvedDockerConfig "config.json"))) {
        throw "缺少 Docker registry 认证配置: $resolvedDockerConfig\config.json"
    }
    $preloadExportEnvironment['DOCKER_CONFIG'] = $resolvedDockerConfig
}

$scanLog = Join-Path $runDirectory "image-attestations-trivy.log"
$signLog = Join-Path $runDirectory "image-attestations-cosign.log"
$sbomDir = Join-Path $runDirectory "sbom"
$trivyDir = Join-Path $runDirectory "trivy"
New-Item -ItemType Directory -Force -Path $sbomDir | Out-Null
New-Item -ItemType Directory -Force -Path $trivyDir | Out-Null
$jsonPath = Join-Path $runDirectory "platform-image-attestations.json"
$summaryPath = Join-Path $runDirectory "image-attestations-summary.txt"

$blockedItems = [System.Collections.Generic.List[object]]::new()
$attestations = [System.Collections.Generic.List[object]]::new()
foreach ($item in $items) {
    $entry = $catalog[$item.Image]
    if (-not $entry.Deployable) {
        $blockedItems.Add([pscustomobject]@{
            image    = $item.Image
            digest   = $item.Digest
            reason   = $entry.BlockReason
            manifest = $entry.Manifest
        })
        Write-Host "Blocking attestation $($item.Image)@$($item.Digest): $($entry.BlockReason)"
        continue
    }
    $toolRef = "$registryEndpoint/$($item.Image)@$($item.Digest)"
    $canonicalRef = "$registry/$($item.Image)@$($item.Digest)"
    $artifactName = $item.Image.Replace("/", "_")
    $trivyName = "$artifactName.json"
    $trivyPath = Join-Path $trivyDir $trivyName
    Write-Host "Attesting $canonicalRef via $registryEndpoint"
    try {
        $trivyArgs = @(
            "image", "--image-src", "remote", "--config", "/trivy.yaml",
            "--format", "json"
        )
        foreach ($skipFile in $entry.TrivySkipFiles) {
            $trivyArgs += @("--skip-files", $skipFile)
        }
        $trivyArgs += $toolRef
        Invoke-ComposeTool -Tool "trivy" -ToolArgs $trivyArgs -Context "Trivy 扫描 $canonicalRef" -TrivyOutput "trivy/$trivyName" *>> $scanLog
    } catch {
        $counts = Get-TrivyHighCriticalCounts -Path $trivyPath
        $countDetail = if ($counts.High -ge 0 -and $counts.Critical -ge 0) {
            "HIGH=$($counts.High), CRITICAL=$($counts.Critical)"
        } else {
            "未生成可解析的 Trivy JSON"
        }
        $blockedItems.Add([pscustomobject]@{
            image    = $item.Image
            digest   = $item.Digest
            reason   = "Trivy 扫描未通过 ($countDetail): $($_.Exception.Message)"
            manifest = ""
            trivy_report = $trivyPath
        })
        Write-Warning "Blocking attestation ${canonicalRef}: Trivy 扫描未通过"
        continue
    }
    $preloads = @()
    $preloadSboms = [System.Collections.Generic.List[string]]::new()
    if ($entry.PreloadInventory) {
        try {
            $preloads = @(Export-ChaimirImagePreloads -Image $canonicalRef -Inventory $entry.PreloadInventory `
                -Directory (Join-Path $runDirectory "preloads-$artifactName") -Environment $preloadExportEnvironment)
            $preloadIndex = 0
            foreach ($preload in $preloads) {
                $preloadIndex++
                $preloadName = "$artifactName-preload-$preloadIndex"
                $preloadInput = "/evidence/preloads-$artifactName/$preloadIndex.tar"
                Invoke-ComposeTool -Tool 'trivy' -ToolArgs @(
                    'image', '--input', $preloadInput, '--config', '/trivy.yaml', '--format', 'json'
                ) -Context "预载镜像扫描 $($preload.Reference)@$($preload.Digest)" `
                    -TrivyOutput "trivy/$preloadName.json" *>> $scanLog
                $preloadReport = Get-Content -LiteralPath (Join-Path $trivyDir "$preloadName.json") -Raw | ConvertFrom-Json
                if (-not @($preloadReport.Results | Where-Object { $null -ne $_ }).Count) { throw "预载扫描未识别任何包: $($preload.Reference)" }
                Invoke-ComposeTool -Tool 'trivy' -ToolArgs @(
                    'image', '--input', $preloadInput, '--format', 'cyclonedx'
                ) -Context "预载镜像 SBOM $($preload.Reference)@$($preload.Digest)" `
                    -TrivyOutput "sbom/$preloadName.cdx.json" *>> $scanLog
                $preloadSbomPath = Join-Path $sbomDir "$preloadName.cdx.json"
                $bom = Get-Content -LiteralPath $preloadSbomPath -Raw | ConvertFrom-Json
                if ($bom.bomFormat -cne 'CycloneDX') { throw "预载 SBOM 无效: $($preload.Reference)" }
                $preloadSboms.Add($preloadSbomPath)
            }
        } catch {
            $blockedItems.Add([pscustomobject]@{
                image = $item.Image; digest = $item.Digest
                reason = "预载镜像导出、扫描或 SBOM 未通过: $($_.Exception.Message)"
                manifest = $entry.Manifest
            })
            Write-Warning "Blocking attestation ${canonicalRef}: 预载镜像未通过"
            continue
        }
    }
    $sbomName = "$artifactName.cdx.json"
    $sbomFile = Join-Path $sbomDir $sbomName
    try {
        # The preceding Trivy invocation owns the vulnerability and secret gates. Keep SBOM generation as inventory plus license metadata so global scanner config cannot rerun vulnerability analysis with different manifest exceptions.
        $sbomArgs = @("image", "--image-src", "remote", "--scanners", "license", "--exit-code", "0", "--format", "cyclonedx")
        $sbomArgs += $toolRef
        Invoke-ComposeTool -Tool "trivy" -ToolArgs $sbomArgs -Context "生成 SBOM $canonicalRef" -TrivyOutput "sbom/$sbomName" *>> $scanLog
    } catch {
        $blockedItems.Add([pscustomobject]@{
            image    = $item.Image
            digest   = $item.Digest
            reason   = "SBOM 生成失败: $($_.Exception.Message)"
            manifest = ""
        })
        Write-Warning "Blocking attestation ${canonicalRef}: SBOM 生成失败"
        continue
    }
    try {
        $cosignSignArgs = @(
            "sign", "--yes", "--key", "/cosign/cosign.key", "--tlog-upload=false"
        )
        $cosignSignArgs += $toolRef
        Invoke-ComposeTool -Tool "cosign" -ToolArgs $cosignSignArgs -Context "Cosign 签名 $canonicalRef" *>> $signLog

        $cosignAttestArgs = @(
            "attest", "--yes", "--key", "/cosign/cosign.key", "--type", "cyclonedx",
            "--predicate", "/predicate.json", "--tlog-upload=false"
        )
        $cosignAttestArgs += $toolRef
        Invoke-ComposeTool -Tool "cosign" -ToolArgs $cosignAttestArgs -Context "Cosign SBOM 证明 $canonicalRef" -PredicateFile $sbomFile *>> $signLog
        foreach ($preloadSbom in $preloadSboms) {
            Invoke-ComposeTool -Tool 'cosign' -ToolArgs $cosignAttestArgs -Context "Cosign 预载 SBOM 证明 $canonicalRef" -PredicateFile $preloadSbom *>> $signLog
        }
    } catch {
        $blockedItems.Add([pscustomobject]@{
            image    = $item.Image
            digest   = $item.Digest
            reason   = "Cosign 签名或 SBOM 证明失败: $($_.Exception.Message)"
            manifest = ""
        })
        Write-Warning "Blocking attestation ${canonicalRef}: Cosign 签名或 SBOM 证明失败"
        continue
    }
    try {
        # 私有基础设施不上传公共透明日志;保留公钥签名和 claims 验证,不使用不安全跳过参数。
        $cosignVerifyArgs = @("verify", "--private-infrastructure", "--key", "/cosign/cosign.pub")
        $cosignVerifyArgs += $toolRef
        Invoke-ComposeTool -Tool "cosign" -ToolArgs $cosignVerifyArgs -Context "Cosign 验签 $canonicalRef" *>> $signLog

        $cosignVerifyAttestationArgs = @(
            "verify-attestation", "--private-infrastructure", "--key", "/cosign/cosign.pub", "--type", "cyclonedx"
        )
        $cosignVerifyAttestationArgs += $toolRef
        Invoke-ComposeTool -Tool "cosign" -ToolArgs $cosignVerifyAttestationArgs -Context "Cosign SBOM 验证 $canonicalRef" *>> $signLog
    } catch {
        $blockedItems.Add([pscustomobject]@{
            image    = $item.Image
            digest   = $item.Digest
            reason   = "Cosign 签名或 SBOM 验证失败: $($_.Exception.Message)"
            manifest = ""
        })
        Write-Warning "Blocking attestation ${canonicalRef}: Cosign 签名或 SBOM 验证失败"
        continue
    }
    $attestations.Add([pscustomobject]@{
        image_url       = $canonicalRef
        digest          = $item.Digest
        cosign_verified = $true
        trivy_status    = "passed"
    })
}

$json = if ($attestations.Count -eq 0) {
    "[]"
} else {
    ConvertTo-Json -InputObject ([array]$attestations) -Compress -Depth 5
}
Write-TextFile -Path $jsonPath -Lines @($json)
$blockedPath = Join-Path $runDirectory "image-attestations-blocked.json"
$blockedJson = $blockedItems | ConvertTo-Json -Compress -Depth 5
Write-TextFile -Path $blockedPath -Lines @($blockedJson)
$summary = @(
    "attested_count=$($attestations.Count)",
    "blocked_count=$($blockedItems.Count)",
    "registry=$registry",
    "registry_endpoint=$registryEndpoint",
    "digest_lock=$DigestLock",
    "json=$jsonPath",
    "blocked_json=$blockedPath",
    "summary=$summaryPath",
    "scan_log=$scanLog",
    "sign_log=$signLog",
    "sbom_dir=$sbomDir",
    "trivy_dir=$trivyDir"
)
if ($blockedItems.Count -eq 0) {
    if ($attestations.Count -ne $items.Count) {
        throw "已选镜像的准入证明数量不完整: expected=$($items.Count), actual=$($attestations.Count)"
    }
    if ($RefreshEnv) {
        Invoke-ChaimirImageMetadataWrite -RepoRoot $RepoRoot -Operation {
            # 验签在锁外；复核与写回之间不得插入晋升。
            $current = Read-ChaimirDigestLock -Path $DigestLock -Required
            if ($current.Count -ne $items.Count -or ($items | Where-Object { $current[$_.Image] -cne $_.Digest })) {
                throw "正式 digest lock 在重证期间发生变化；未回写环境"
            }
            $documents = foreach ($path in $refreshPaths) {
                $document = Read-ChaimirProjectionDocument -Path $path
                $attestationEnv = Read-ChaimirAttestationEnv -Document $document -ExpectedRegistry $registry -AllowMissingProof
                Write-ChaimirAttestationProjection -Document $document -Env $attestationEnv -Json $json
                $document
            }
            foreach ($document in $documents) {
                Write-ChaimirProjectionDocument -Document $document
            }
        }
        $summary += @("deploy_env=$DeployEnvPath", "backend_env=$BackendEnvPath")
    }
}
if ($blockedItems.Count -eq 0 -and $deliverFragments) {
    # 在同一父目录写齐，再无覆盖地交付；晋升入口不会读到半批片段。
    $target = [IO.DirectoryInfo]::new($DigestFragmentsDir)
    $staging = Join-Path $target.Parent.FullName ('.digest-' + [guid]::NewGuid().ToString('N'))
    [void][IO.Directory]::CreateDirectory($staging)
    try {
        foreach ($proof in $attestations) {
            Write-ChaimirDigestFragment -Directory $staging -Reference $proof.image_url | Out-Null
        }
        [IO.Directory]::Move($staging, $target.FullName)
    } finally {
        if ([IO.Directory]::Exists($staging)) {
            foreach ($file in [IO.Directory]::EnumerateFiles($staging)) { [IO.File]::Delete($file) }
            [IO.Directory]::Delete($staging)
        }
    }
    $summary += "digest_fragments_dir=$($target.FullName)"
}
Write-TextFile -Path $summaryPath -Lines $summary
Write-Output ($summary -join "`n")
if ($blockedItems.Count -gt 0) {
    Write-Error "镜像供应链证明存在阻塞项,详见 $blockedPath"
    exit 1
}
