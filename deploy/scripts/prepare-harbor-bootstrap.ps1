param(
    [string]$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path,
    [string]$ConfigPath = "",
    [string]$SecretPath = "",
    [string]$LockPath = "",
    [string]$EvidencePath = "",
    [int]$TimeoutSeconds = 1800
)

$ErrorActionPreference = "Stop"
if ($TimeoutSeconds -lt 1) { throw "TimeoutSeconds 必须大于等于 1" }
$RepoRoot = (Resolve-Path -LiteralPath $RepoRoot).Path
$deployRoot = Join-Path $RepoRoot 'deploy'
Import-Module (Join-Path $RepoRoot 'images/lib/ImageMetadata.psm1') -Force

if ([string]::IsNullOrWhiteSpace($ConfigPath)) { $ConfigPath = Join-Path $deployRoot 'config/chaimir.env' }
if ([string]::IsNullOrWhiteSpace($SecretPath)) { $SecretPath = Join-Path $deployRoot 'config/supply-chain.secret.env' }
if ([string]::IsNullOrWhiteSpace($LockPath)) { $LockPath = Join-Path $deployRoot 'charts/harbor/bootstrap.lock.json' }
$ConfigPath = (Resolve-Path -LiteralPath $ConfigPath).Path
$SecretPath = (Resolve-Path -LiteralPath $SecretPath).Path
$LockPath = (Resolve-Path -LiteralPath $LockPath).Path
$config = Read-ChaimirEnvFile -Path $ConfigPath -RequiredKeys @(
    'SUPPLY_CHAIN_REGISTRY', 'SUPPLY_CHAIN_REGISTRY_ENDPOINT', 'SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR'
)
$secret = Read-ChaimirEnvFile -Path $SecretPath -RequiredKeys @('COSIGN_PRIVATE_KEY_PASSWORD')
$registry = Get-ChaimirCanonicalRegistry -Config $config
function Get-FileSha256 {
    param([string]$Path)
    return 'sha256:' + (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant()
}

$lockDigest = Get-FileSha256 $LockPath
$lock = Get-Content -LiteralPath $LockPath -Raw | ConvertFrom-Json
$chart = $lock.chart
$components = @($lock.topology.components)
if ([int]$lock.schema_version -ne 2 -or [string]$lock.kind -cne 'supply-chain-bootstrap' -or
    [string]$lock.platform -cne 'linux/amd64' -or [string]$chart.name -cne 'harbor' -or
    [string]$chart.application_version -cnotmatch '^\d+\.\d+\.\d+$' -or
    [string]$chart.version -cnotmatch '^\d+\.\d+\.\d+$' -or
    [string]$chart.archive_sha256 -cnotmatch '^sha256:[0-9a-f]{64}$' -or
    [string]$lock.topology.expose_type -cne 'ingress' -or $lock.topology.metrics_enabled -ne $false -or
    [int]$lock.admission.max_high -ne 0 -or [int]$lock.admission.max_critical -ne 0 -or
    $lock.admission.require_sbom -ne $true -or $lock.admission.require_signed_component_archives -ne $true -or
    $lock.admission.require_node_preload -ne $true -or
    $lock.build.node -cnotmatch '\Adocker\.io/library/node@sha256:[a-f0-9]{64}\z' -or
    $lock.build.go -cnotmatch '\Ago\d+\.\d+\.\d+\z' -or $lock.build.swagger -cnotmatch '\Av\d+\.\d+\.\d+\z' -or
    $components.Count -ne 8) {
    throw 'Harbor bootstrap lock 必须是完整、固定平台且匹配官方 Chart 拓扑的稳定发布契约'
}
$componentIDs = [System.Collections.Generic.HashSet[string]]::new([System.StringComparer]::Ordinal)
foreach ($component in $components) {
    if ([string]$component.id -cnotmatch '^[a-z][a-z0-9-]*$' -or -not $componentIDs.Add([string]$component.id) -or
        [string]$component.image -cnotmatch '^middleware/[a-z0-9-]+$' -or
        [string]$component.values_path -cnotmatch '^[a-z][a-zA-Z0-9]*(\.[a-z][a-zA-Z0-9]*)+$' -or $component.PSObject.Properties['source']) {
        throw "Harbor bootstrap lock 的组件来源非法: $($component.id)"
    }
}
$expectedComponentIDs = [string[]]@('core','jobservice','portal','registry','registryctl','database','valkey','trivy')
$unexpectedComponentIDs = @($expectedComponentIDs | Where-Object { -not $componentIDs.Contains($_) })
if ($componentIDs.Count -ne $expectedComponentIDs.Length -or $unexpectedComponentIDs.Count -ne 0) {
    throw 'Harbor bootstrap lock 与固定官方 Chart 运行拓扑不一致'
}

if ([string]::IsNullOrWhiteSpace($EvidencePath)) {
    $EvidencePath = [string]$config['SUPPLY_CHAIN_HARBOR_BOOTSTRAP_EVIDENCE_PATH']
}
if ([string]::IsNullOrWhiteSpace($EvidencePath)) { throw '缺少 SUPPLY_CHAIN_HARBOR_BOOTSTRAP_EVIDENCE_PATH' }
$EvidencePath = if ([IO.Path]::IsPathRooted($EvidencePath)) {
    [IO.Path]::GetFullPath($EvidencePath)
} else {
    [IO.Path]::GetFullPath((Join-Path $RepoRoot $EvidencePath))
}
if (-not $EvidencePath.StartsWith($RepoRoot + [IO.Path]::DirectorySeparatorChar, [StringComparison]::OrdinalIgnoreCase)) {
    throw "Harbor bootstrap 证据必须写入仓库内的忽略产物目录: $EvidencePath"
}
$evidenceDirectory = Split-Path -Parent $EvidencePath
$bootstrapRoot = Join-Path $RepoRoot '.tmp/harbor-bootstrap'
$chartDirectory = Join-Path $bootstrapRoot 'chart'
$chartArchive = Join-Path $chartDirectory "harbor-$($chart.version).tgz"
$cosignDirectory = [string]$config['SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR']
if (-not [IO.Path]::IsPathRooted($cosignDirectory)) { $cosignDirectory = Join-Path $deployRoot $cosignDirectory }
$cosignKey = Join-Path $cosignDirectory 'cosign.key'
$cosignPublicKey = Join-Path $cosignDirectory 'cosign.pub'
foreach ($keyPath in @($cosignKey, $cosignPublicKey)) {
    if (-not (Test-Path -LiteralPath $keyPath -PathType Leaf) -or (Get-Item -LiteralPath $keyPath).Length -eq 0) {
        throw "Cosign bootstrap 密钥缺失或为空: $keyPath"
    }
}

function Protect-ExternalToolOutput {
    param([AllowNull()][string]$Text)
    if ([string]::IsNullOrEmpty($Text)) { return $Text }
    return [regex]::Replace($Text, '(?i)(https?://[^?\s]+)\?[^\s]+', '$1?<redacted>')
}

function Invoke-Docker {
    param([string[]]$Arguments, [string]$Context, [int]$Budget = $TimeoutSeconds)
    $result = Invoke-ChaimirDocker -Arguments $Arguments -TimeoutSeconds $Budget -WorkingDirectory $deployRoot
    if ($result.Code -ne 0) { throw "$Context 失败(exit=$($result.Code)): $(Protect-ExternalToolOutput ([string]$result.Text))" }
    return [string]$result.Text
}

function Invoke-SupplyChainTool {
    param(
        [string]$Tool,
        [string[]]$Arguments,
        [string]$Context
    )
    $environment = $toolRuntimeEnvironment.Clone()
    $composeArguments = @(
        'compose', '--project-name', 'chaimir-harbor-bootstrap',
        '--env-file', $ConfigPath,
        '--env-file', (Join-Path $deployRoot 'ci/trivy.env'),
        '--env-file', (Join-Path $deployRoot 'config/supply-chain-tools.env'),
        '-f', 'image-supply-chain.compose.yaml', 'run', '--rm', '--no-deps'
    )
    if ($Tool -ceq 'cosign') {
        switch -CaseSensitive ($Arguments[0]) {
            'sign-blob' {
                $composeArguments += @('--volume', "${runRoot}:/evidence:rw", '--volume', "${cosignKey}:/cosign/cosign.key:ro", '--env', 'COSIGN_PASSWORD')
                $environment.COSIGN_PASSWORD = $secret['COSIGN_PRIVATE_KEY_PASSWORD']
            }
            'verify-blob' {
                $composeArguments += @('--volume', "${runRoot}:/evidence:ro", '--volume', "${cosignPublicKey}:/cosign/cosign.pub:ro")
            }
            default { throw 'Unsupported Harbor bootstrap Cosign operation' }
        }
    }
    $composeArguments += @($Tool) + $Arguments
    $result = Invoke-ChaimirDocker -Arguments $composeArguments -TimeoutSeconds $TimeoutSeconds `
        -WorkingDirectory $deployRoot -Environment $environment
    if ($result.Code -ne 0) { throw "$Context 失败(exit=$($result.Code)): $(Protect-ExternalToolOutput ([string]$result.Text))" }
    return [string]$result.Text
}

function Protect-HarborEvidence {
    $evidenceSignArgs = @('sign-blob','--yes','--key','/cosign/cosign.key','--output-signature','/evidence/bootstrap-evidence.json.sig','--tlog-upload=false','/evidence/bootstrap-evidence.json')
    [void](Invoke-SupplyChainTool -Tool 'cosign' -Arguments $evidenceSignArgs -Context '签名 Harbor bootstrap 证据')

    $verifyEvidence = @('verify-blob','--private-infrastructure','--key','/cosign/cosign.pub','--signature','/evidence/bootstrap-evidence.json.sig','/evidence/bootstrap-evidence.json')
    [void](Invoke-SupplyChainTool -Tool 'cosign' -Arguments $verifyEvidence -Context '验证 Harbor bootstrap 证据签名')
}

function Publish-HarborRun {
    param([string]$RunID, [string]$RunRoot, [string]$EvidencePath)
    if ($RunID -cnotmatch '\A[0-9a-f]{32}\z') { throw 'Harbor bootstrap run id 非法' }
    $runDirectory = Split-Path -Parent $RunRoot
    $publishedRunRoot = Join-Path $runDirectory $RunID
    if (Test-Path -LiteralPath $publishedRunRoot) { throw "Harbor bootstrap run 已存在: $publishedRunRoot" }
    foreach ($file in @('bootstrap-evidence.json', 'bootstrap-evidence.json.sig')) {
        if (-not (Test-Path -LiteralPath (Join-Path $RunRoot $file) -PathType Leaf)) {
            throw "Harbor bootstrap 发布缺少 $file"
        }
    }
    $pointerTemp = "$EvidencePath.$RunID.tmp"
    $pointerJSON = ConvertTo-Json -InputObject ([ordered]@{ run_id = $RunID }) -Compress
    [IO.Directory]::Move($RunRoot, $publishedRunRoot)
    try {
        [IO.File]::WriteAllText($pointerTemp, $pointerJSON, [Text.UTF8Encoding]::new($false))
        if ([IO.File]::Exists($EvidencePath)) {
            [IO.File]::Replace($pointerTemp, $EvidencePath, [NullString]::Value)
        } else {
            [IO.File]::Move($pointerTemp, $EvidencePath)
        }
    } catch {
        [IO.Directory]::Move($publishedRunRoot, $RunRoot)
        throw
    } finally {
        if ([IO.File]::Exists($pointerTemp)) { [IO.File]::Delete($pointerTemp) }
    }
}

function Remove-GeneratedDirectory {
    param([string]$Path, [string]$Boundary)
    $fullPath = [IO.Path]::GetFullPath($Path)
    $trimCharacters = [char[]]@([IO.Path]::DirectorySeparatorChar, [IO.Path]::AltDirectorySeparatorChar)
    $fullBoundary = [IO.Path]::GetFullPath($Boundary).TrimEnd($trimCharacters)
    $boundaryPrefix = $fullBoundary + [IO.Path]::DirectorySeparatorChar
    if (-not $fullPath.StartsWith($boundaryPrefix, [StringComparison]::OrdinalIgnoreCase) -or
        ([IO.File]::GetAttributes($fullBoundary) -band [IO.FileAttributes]::ReparsePoint) -or
        ([IO.File]::GetAttributes($fullPath) -band [IO.FileAttributes]::ReparsePoint)) {
        throw "拒绝清理边界外或链接目录: $fullPath"
    }
    [IO.Directory]::Delete($fullPath, $true)
}

function Preserve-FailedRunDiagnostics {
    param([string]$RunRoot, [string]$FailedRoot)
    if (-not (Test-Path -LiteralPath $RunRoot -PathType Container)) { return $null }
    $ociDirectory = Join-Path $RunRoot 'oci'
    if (Test-Path -LiteralPath $ociDirectory -PathType Container) {
        Remove-GeneratedDirectory -Path $ociDirectory -Boundary $RunRoot
    }
    [void][IO.Directory]::CreateDirectory((Split-Path -Parent $FailedRoot))
    if (Test-Path -LiteralPath $FailedRoot) {
        $FailedRoot = "$FailedRoot-$([Guid]::NewGuid().ToString('N'))"
    }
    [IO.Directory]::Move($RunRoot, $FailedRoot)
    return $FailedRoot
}

[void][IO.Directory]::CreateDirectory($chartDirectory)
if (Test-Path -LiteralPath $chartArchive -PathType Leaf) {
    if ((Get-FileSha256 $chartArchive) -cne [string]$chart.archive_sha256) {
        throw "已暂存的 Harbor Chart 摘要与 lock 不符，保留原文件供诊断: $chartArchive"
    }
} else {
    $download = "$chartArchive.$([Guid]::NewGuid().ToString('N')).download"
    try {
        Invoke-WebRequest -Uri "$($chart.repository)/$($chart.name)-$($chart.version).tgz" -OutFile $download -UseBasicParsing
        if ((Get-FileSha256 $download) -cne [string]$chart.archive_sha256) {
            throw "官方 Harbor Chart 与锁定摘要不符: $download"
        }
        [IO.File]::Move($download, $chartArchive)
    } finally {
        if ([IO.File]::Exists($download)) { [IO.File]::Delete($download) }
    }
}
$chartArchiveTarPath = [string]::Join('/', @('..', '.tmp', 'harbor-bootstrap', 'chart', [IO.Path]::GetFileName($chartArchive)))
Push-Location -LiteralPath $deployRoot
try {
    $chartMetadataOutput = & tar -xOf $chartArchiveTarPath 'harbor/Chart.yaml' 2>&1
    $chartTarExitCode = $LASTEXITCODE
} finally {
    Pop-Location
}
$chartMetadata = $chartMetadataOutput | Out-String
$quotePattern = '[' + [char]34 + [char]39 + ']?'
$appVersionPattern = '(?m)^appVersion:\s*' + $quotePattern + [regex]::Escape([string]$chart.application_version) + $quotePattern + '\s*$'
if ($chartTarExitCode -ne 0 -or $chartMetadata -notmatch "(?m)^version:\s*$([regex]::Escape([string]$chart.version))\s*$" -or
    $chartMetadata -notmatch $appVersionPattern) {
    throw 'Harbor Chart 内容与 bootstrap lock 版本不匹配'
}

$dockerConfig = [string]$config['SUPPLY_CHAIN_DOCKER_CONFIG_HOST_DIR']
if (-not [string]::IsNullOrWhiteSpace($dockerConfig) -and -not [IO.Path]::IsPathRooted($dockerConfig)) {
    $dockerConfig = Join-Path $deployRoot $dockerConfig
}
$registryCA = [string]$config['SUPPLY_CHAIN_REGISTRY_CA_HOST_PATH']
if (-not [IO.Path]::IsPathRooted($registryCA)) { $registryCA = Join-Path $deployRoot $registryCA }
if (-not [string]::IsNullOrWhiteSpace($dockerConfig)) {
    $dockerConfigFile = Join-Path $dockerConfig 'config.json'
    if (-not (Test-Path -LiteralPath $dockerConfigFile -PathType Leaf)) { throw "缺少 Docker OCI registry 认证配置: $dockerConfigFile" }
}
if (-not (Test-Path -LiteralPath $registryCA -PathType Leaf)) { throw "缺少 Registry TLS CA: $registryCA" }

$runID = [Guid]::NewGuid().ToString('N')
$importRepository = 'docker.io/library/chaimir-harbor-bootstrap'
$importTagPrefix = "b-$runID"
$runRoot = Join-Path $evidenceDirectory "runs/.staging-$runID"
$failedRoot = Join-Path $bootstrapRoot "failed/$runID"
$ociDirectory = Join-Path $runRoot 'oci'
$reportDirectory = Join-Path $runRoot 'trivy'
$sbomDirectory = Join-Path $runRoot 'sbom'
$scanDirectory = Join-Path $ociDirectory 'components'
$cacheVolume = "chaimir-harbor-bootstrap-trivy-$runID"
$scanReports = [System.Collections.Generic.List[object]]::new()
$scanPolicyFailures = [System.Collections.Generic.List[string]]::new()
$toolRuntimeEnvironment = (Read-ChaimirComposeToolLocks -RepoRoot $RepoRoot) + @{
    SUPPLY_CHAIN_EVIDENCE_HOST_DIR = $runRoot
    SUPPLY_CHAIN_TRIVY_CACHE_VOLUME = $cacheVolume
}
try {
    [void][IO.Directory]::CreateDirectory($reportDirectory)
    [void][IO.Directory]::CreateDirectory($sbomDirectory)
    [void][IO.Directory]::CreateDirectory($scanDirectory)

    $builder = Join-Path $deployRoot 'scripts/prepare-harbor-sources.py'
    $builderDigest = Get-FileSha256 $builder
    $scanner = $toolRuntimeEnvironment.SUPPLY_CHAIN_TRIVY_IMAGE
    & python $builder --lock $LockPath --output $scanDirectory --scanner $scanner
    if ($LASTEXITCODE -ne 0) { throw 'Harbor source build failed' }
    foreach ($component in $components) {
        $layoutPath = Join-Path $scanDirectory ([string]$component.id)
        $archivePath = Join-Path $scanDirectory "$($component.id).oci.tar"
        $archiveTag = "$importTagPrefix-$($component.id)"
        $buildPath = Join-Path $scanDirectory "$($component.id).json"
        $build = Get-Content -LiteralPath $buildPath -Raw | ConvertFrom-Json
        $digest = $build.'containerimage.digest'
        if ($digest -cnotmatch '\Asha256:[a-f0-9]{64}\z' -or $build.'image.name' -cne "${importRepository}:$archiveTag") {
            throw "Harbor build output mismatch: $($component.id)"
        }
        $layoutEntries = @(Get-ChildItem -LiteralPath $layoutPath -Recurse -Force)
        if (([IO.File]::GetAttributes($layoutPath) -band [IO.FileAttributes]::ReparsePoint) -or
            @($layoutEntries | Where-Object { $_.Attributes -band [IO.FileAttributes]::ReparsePoint }).Count -ne 0) {
            throw "Buildx 为 Harbor $($component.id) OCI layout 创建了链接路径: $layoutPath"
        }
        $layoutIndexPath = Join-Path $layoutPath 'index.json'
        $layoutVersionPath = Join-Path $layoutPath 'oci-layout'
        $manifestBlobPath = Join-Path $layoutPath ("blobs/sha256/" + $digest.Substring(7))
        if (-not (Test-Path -LiteralPath $layoutIndexPath -PathType Leaf) -or
            -not (Test-Path -LiteralPath $layoutVersionPath -PathType Leaf) -or
            -not (Test-Path -LiteralPath (Join-Path $layoutPath 'blobs') -PathType Container) -or
            (Get-FileSha256 $manifestBlobPath) -cne $digest) {
            throw "Buildx 未生成 Harbor $($component.id) OCI layout，或 manifest blob 与锁定 digest 不符: $layoutPath"
        }
        $ociLayout = Get-Content -LiteralPath $layoutVersionPath -Raw | ConvertFrom-Json
        $layoutIndex = Get-Content -LiteralPath $layoutIndexPath -Raw | ConvertFrom-Json
        $layoutDigests = @($layoutIndex.manifests | ForEach-Object { [string]$_.digest })
        if ([string]$ociLayout.imageLayoutVersion -cne '1.0.0' -or $layoutDigests.Count -ne 1 -or
            $layoutDigests[0] -cne $digest -or
            $layoutIndex.manifests[0].annotations.'io.containerd.image.name' -cne $build.'image.name' -or
            $layoutIndex.manifests[0].annotations.'org.opencontainers.image.ref.name' -cne $archiveTag) {
            throw "Harbor $($component.id) OCI layout 未准确绑定锁定 manifest digest"
        }
        $manifest = [IO.File]::ReadAllText($manifestBlobPath) | ConvertFrom-Json
        $configDigest = [string]$manifest.config.digest
        if ($configDigest -cne $build.'containerimage.config.digest' -or $configDigest -cnotmatch '\Asha256:[0-9a-f]{64}\z' -or
            (Get-FileSha256 (Join-Path $layoutPath ("blobs/sha256/" + $configDigest.Substring(7)))) -cne $configDigest) {
            throw "Invalid config blob for Harbor $($component.id)"
        }

        $imageConfig = Get-Content -LiteralPath (Join-Path $layoutPath ("blobs/sha256/" + $configDigest.Substring(7))) -Raw | ConvertFrom-Json
        if ($imageConfig.os -cne 'linux' -or $imageConfig.architecture -cne 'amd64' -or
            $imageConfig.config.Labels.'io.chaimir.harbor.component' -cne $component.id -or
            $imageConfig.config.Labels.'org.opencontainers.image.revision' -cne $lock.sources.harbor.commit) {
            throw "Harbor build identity mismatch: $($component.id)"
        }
        [IO.File]::Delete($buildPath)
        $reportPath = Join-Path $reportDirectory "$($component.id).json"
        $sbomPath = Join-Path $sbomDirectory "$($component.id).cdx.json"
        $layoutContainerPath = "/evidence/oci/components/$($component.id)"
        $trivyArgs = @('image','--input',$layoutContainerPath,'--config','/trivy.yaml','--format','json','--output',"/evidence/trivy/$($component.id).json")
        $scanExecutionFailure = $null
        try {
            [void](Invoke-SupplyChainTool -Tool 'trivy' -Arguments $trivyArgs -Context "扫描 Harbor $($component.id) OCI 内容")
        } catch {
            if (-not (Test-Path -LiteralPath $reportPath -PathType Leaf)) { throw }
            $scanExecutionFailure = $_.Exception
        }
        $policyFailure = Get-ChaimirTrivyPolicyFailure -Path $reportPath -Image $component.id -ConfigDigest $configDigest
        if ($policyFailure) {
            $scanPolicyFailures.Add($policyFailure)
        } elseif ($scanExecutionFailure) {
            throw $scanExecutionFailure
        }
        $sbomArgs = @('image','--input',$layoutContainerPath,'--scanners','license','--exit-code','0','--format','cyclonedx','--output',"/evidence/sbom/$($component.id).cdx.json")
        [void](Invoke-SupplyChainTool -Tool 'trivy' -Arguments $sbomArgs -Context "生成 Harbor $($component.id) CycloneDX SBOM")
        Assert-ChaimirTrivySbom -Path $sbomPath -ConfigDigest $configDigest

        if ($scanPolicyFailures.Count -gt 0) {
            Remove-GeneratedDirectory -Path $layoutPath -Boundary $scanDirectory
            continue
        }

        $relativeRunRoot = $runRoot.Substring($RepoRoot.Length).TrimStart([char[]]@([IO.Path]::DirectorySeparatorChar, [IO.Path]::AltDirectorySeparatorChar)).Replace('\','/')
        $archiveTarPath = [string]::Join('/', @('..', $relativeRunRoot, 'oci', 'components', "$($component.id).oci.tar"))
        $layoutTarPath = [string]::Join('/', @('..', $relativeRunRoot, 'oci', 'components', [string]$component.id))
        Push-Location -LiteralPath $deployRoot
        try {
            $tarOutput = & tar -cf $archiveTarPath -C $layoutTarPath 'index.json' 'oci-layout' 'blobs' 2>&1
            $tarExitCode = $LASTEXITCODE
            $archiveIndexOutput = & tar -xOf $archiveTarPath 'index.json' 2>&1
            $archiveIndexExitCode = $LASTEXITCODE
            $archiveLayoutOutput = & tar -xOf $archiveTarPath 'oci-layout' 2>&1
            $archiveLayoutExitCode = $LASTEXITCODE
        } finally {
            Pop-Location
        }
        $archiveIndex = ($archiveIndexOutput | Out-String) | ConvertFrom-Json
        $archiveIndexDigests = @($archiveIndex.manifests | ForEach-Object { [string]$_.digest })
        $archiveLayout = ($archiveLayoutOutput | Out-String) | ConvertFrom-Json
        if ($tarExitCode -ne 0 -or -not (Test-Path -LiteralPath $archivePath -PathType Leaf) -or
            (Get-Item -LiteralPath $archivePath).Length -eq 0 -or $archiveIndexExitCode -ne 0 -or
            $archiveLayoutExitCode -ne 0 -or [string]$archiveLayout.imageLayoutVersion -cne '1.0.0' -or
            $archiveIndexDigests.Count -ne 1 -or $archiveIndexDigests[0] -cne $digest) {
            throw "Harbor $($component.id) OCI layout 打包失败或归档 manifest digest 不匹配: $($tarOutput -join ' ')"
        }
        Remove-GeneratedDirectory -Path $layoutPath -Boundary $scanDirectory
        $scanReports.Add([pscustomobject]@{
            component = $component
            digest = $digest
            config_digest = $configDigest
            archive_path = $archivePath
            report_path = $reportPath
            sbom_path = $sbomPath
        })
    }

    if ($scanPolicyFailures.Count -ne 0) {
        throw "Harbor 组件安全门禁拒绝发布 ($($scanPolicyFailures.Count) 个组件):`n$($scanPolicyFailures -join "`n")"
    }

    $evidenceComponents = [System.Collections.Generic.List[object]]::new()
    foreach ($record in $scanReports) {
        $component = $record.component
        $reportRelative = "runs/$runID/trivy/$($component.id).json"
        $sbomRelative = "runs/$runID/sbom/$($component.id).cdx.json"
        $evidenceComponents.Add([ordered]@{
            id = [string]$component.id
            repository = "$registry/$($component.image)"
            digest = $record.digest
            config_digest = $record.config_digest
            oci_file = "runs/$runID/oci/components/$($component.id).oci.tar"
            oci_sha256 = Get-FileSha256 $record.archive_path
            trivy_high = 0
            trivy_critical = 0
            trivy_secrets = 0
            trivy_report = [ordered]@{ file = $reportRelative; sha256 = Get-FileSha256 $record.report_path }
            sbom = [ordered]@{ file = $sbomRelative; sha256 = Get-FileSha256 $record.sbom_path }
        })
    }
    $evidence = [ordered]@{
        schema_version = 2
        builder_sha256 = $builderDigest
        scanner = $scanner
        lock_sha256 = $lockDigest
        chart_archive_sha256 = [string]$chart.archive_sha256
        platform = [string]$lock.platform
        import_repository = $importRepository
        import_tag_prefix = $importTagPrefix
        components = @($evidenceComponents.ToArray())
    }
    $bootstrapEvidencePath = Join-Path $runRoot 'bootstrap-evidence.json'
    $evidenceJSON = ConvertTo-Json -InputObject $evidence -Depth 20 -Compress
    [IO.File]::WriteAllText($bootstrapEvidencePath,$evidenceJSON,[Text.UTF8Encoding]::new($false))

    Protect-HarborEvidence

    $evidenceByID = @{}
    foreach ($componentEvidence in @($evidence.components)) {
        $evidenceByID[[string]$componentEvidence.id] = $componentEvidence
    }
    $artifactsValid = $true
    foreach ($record in $scanReports) {
        $componentID = [string]$record.component.id
        if (-not $evidenceByID.ContainsKey($componentID) -or
            (Get-FileSha256 $record.archive_path) -cne [string]$evidenceByID[$componentID].oci_sha256 -or
            (Get-FileSha256 $record.report_path) -cne [string]$evidenceByID[$componentID].trivy_report.sha256 -or
            (Get-FileSha256 $record.sbom_path) -cne [string]$evidenceByID[$componentID].sbom.sha256) {
            $artifactsValid = $false
            break
        }
    }
    if ((Get-FileSha256 $chartArchive) -cne [string]$chart.archive_sha256 -or
        (Get-FileSha256 $builder) -cne $builderDigest -or
        (Get-FileSha256 $LockPath) -cne $lockDigest -or
        [IO.File]::ReadAllText($bootstrapEvidencePath) -cne $evidenceJSON -or
        @($evidence.components).Count -ne $components.Count -or -not $artifactsValid) {
        throw 'Harbor bootstrap 发布前完整性复核失败'
    }
    Publish-HarborRun -RunID $runID -RunRoot $runRoot -EvidencePath $EvidencePath
    Write-Output "Harbor bootstrap evidence published: version=$($chart.application_version) chart=$($chart.version) components=$($components.Count) platform=$($lock.platform)"
    Write-Output "Evidence: $EvidencePath"
    Write-Output "OCI component archives: $($components.Count)"
} catch {
    if (Test-Path -LiteralPath $runRoot -PathType Container) {
        try {
            $failedRoot = Preserve-FailedRunDiagnostics -RunRoot $runRoot -FailedRoot $failedRoot
            Write-Warning "保留未发布的失败证据: $failedRoot"
        } catch {
            Write-Warning "未能回收 $runRoot 的暂存数据: $($_.Exception.Message)"
        }
    }
    throw
} finally {
    try { [void](Invoke-Docker -Arguments @('volume','rm','--force',$cacheVolume) -Context '清理本轮 Trivy 缓存卷' -Budget 120) } catch { Write-Warning $_.Exception.Message }
}
