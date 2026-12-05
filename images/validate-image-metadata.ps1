# 本脚本在无任何私钥的环境中校验镜像 manifest、目录、Dockerfile 与 digest lock 一致性。
[CmdletBinding(PositionalBinding = $false)]
param(
    [string]$RepoRoot = "",
    [switch]$AllowUnpromoted
)

$ErrorActionPreference = "Stop"
if ([string]::IsNullOrWhiteSpace($RepoRoot)) {
    $RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
}
$digestLockPath = Join-Path $RepoRoot "images\image-digests.lock"
$deployConfigPath = Join-Path $RepoRoot "deploy\config\chaimir.env"

Import-Module (Join-Path $PSScriptRoot "lib\ImageMetadata.psm1") -Force
$null = Read-ChaimirComposeToolLocks -RepoRoot $RepoRoot
$imagesRoot = (Resolve-Path (Join-Path $RepoRoot "images")).Path
$catalog = Get-ChaimirImageCatalog -ImagesRoot $imagesRoot
$lock = Read-ChaimirDigestLock -Path $digestLockPath -Required
$allowedCategories = @("service", "runtime", "infra", "tool", "judger", "sim", "sidecar", "init", "base")
$buildDependencies = @{}
$buildSourceTypes = @("platform-built", "thin-wrapper", "build-base")
$errors = [System.Collections.Generic.List[string]]::new()
$deployableImages = @($catalog.Values | Where-Object { $_.Deployable } | ForEach-Object { $_.Image })
function Test-DockerfileImmutableSources {
    param(
        [string]$Image,
        [string]$DockerfilePath,
        [string]$ManifestPath
    )
    $manifestContents = Get-Content -LiteralPath $ManifestPath -Raw
    try {
        $imageSources = Get-ChaimirImageBuildSources -ManifestPath $ManifestPath -DockerfileText (Get-Content -LiteralPath $DockerfilePath -Raw)
    } catch {
        $errors.Add($_.Exception.Message)
        return
    }
    $internalSources = @($imageSources.Values | Where-Object { -not $_.Contains('@') })
    $buildDependencies[$Image] = $internalSources
    foreach ($source in $internalSources) {
        if (-not $catalog.ContainsKey($source) -or -not $catalog[$source].Deployable) {
            $errors.Add("${Image}: unknown or unavailable build source $source")
        }
    }
    $stageNames = @{}
    $dockerfileArguments = @{}
    $stageCount = 0
    $lineNumber = 0
    $instructionLine = 0
    $pending = ''
    foreach ($raw in Get-Content -LiteralPath $DockerfilePath) {
        $lineNumber++
        if ($raw -match '^\s*#\s*(?:syntax|escape)\s*=') {
            $errors.Add("Dockerfile 必须使用正式 BuildKit 的默认前端与续行语法: ${Image}:$lineNumber")
            continue
        }
        if ($raw -match '^\s*(?:#|$)') { continue }
        if ($pending -eq '') { $instructionLine = $lineNumber }
        $line = $pending + $raw.TrimEnd()
        if ($line -match '(?<!\\)\\$') {
            $pending = $line.Substring(0, $line.Length - 1)
            continue
        }
        $pending = ''
        $location = "${Image}:$instructionLine"
        if ($line -match '^\s*ONBUILD(?:\s|$)' -or $line -match '^\s*RUN\s+(?:--\S+\s+)*?--mount=\S*?\bfrom=') {
            $errors.Add("Dockerfile 不使用 ONBUILD 或跨镜像挂载，跨镜像取文件统一用 COPY --from: $location")
            continue
        }
        if ($line -match '^\s*ARG\s+([A-Z0-9_]+_IMAGE)(?:=(.*))?\s*$') {
            $argument = $Matches[1]
            $default = $Matches[2]
            if ($stageCount -gt 0 -or $dockerfileArguments.ContainsKey($argument)) {
                $errors.Add("Dockerfile 镜像参数只允许在首个 FROM 前声明一次: $location -> $argument")
            }
            $dockerfileArguments[$argument] = $true
            if ($default -notmatch '^invalid\.invalid/.+:required$') {
                $errors.Add("Dockerfile 镜像参数必须使用显式失败默认值: $location -> $argument")
            }
            if (-not $imageSources.Contains($argument)) {
                $errors.Add("Dockerfile 镜像参数没有统一注入映射: $location -> $argument")
            }
            continue
        }

        $stageName = $null
        $isFrom = $line -match '^\s*FROM(?:\s|$)'
        if ($isFrom) {
            if ($line -notmatch '^\s*FROM\s+(?:--platform=\S+\s+)?(\S+)(?:\s+AS\s+([A-Za-z0-9_.-]+))?\s*$') {
                $errors.Add("Dockerfile FROM 无法识别: $location")
                continue
            }
            $source = $Matches[1]
            $stageName = $Matches[2]
        } elseif ($line -match '^\s*COPY\s+(?:--\S+\s+)*?--from=(\S+)') {
            $source = $Matches[1]
        } else {
            continue
        }

        $localStage = $stageNames.ContainsKey($source) -or
            (-not $isFrom -and $source -match '^\d{1,8}$' -and [int]$source -lt $stageCount)
        $knownArg = $isFrom -and $source -match '^\$\{([A-Z0-9_]+_IMAGE)\}$' -and $dockerfileArguments.ContainsKey($Matches[1])
        if (-not ($localStage -or $knownArg -or ($isFrom -and $source -eq 'scratch'))) {
            if ($source -notmatch '@(sha256:[0-9a-f]{64})$') {
                $errors.Add("Dockerfile 镜像来源必须锁定 digest 或引用已登记阶段/参数: $location -> $source")
            } elseif ($manifestContents -notmatch [regex]::Escape($Matches[1])) {
                $errors.Add("Dockerfile 镜像来源 digest 未同步到 manifest: $location -> $source")
            }
        }
        if ($isFrom) {
            $stageCount++
            if ($stageName) { $stageNames[$stageName] = $true }
        }
    }
    if ($pending -ne '') {
        $errors.Add("Dockerfile 续行未结束: ${Image}:$instructionLine")
    }
}

# Test-RuntimeCapabilityDeclaration 防止“能启动节点”被错误登记为“可编排链能力”。
function Test-RuntimeCapabilityDeclaration {
    param(
        [string]$Image,
        [string]$ManifestPath
    )
    $lines = Get-Content -LiteralPath $ManifestPath
    $contents = Get-Content -LiteralPath $ManifestPath -Raw
    $runtimeStart = -1
    for ($index = 0; $index -lt $lines.Count; $index++) {
        if ($lines[$index] -match '^runtime:\s*$') {
            $runtimeStart = $index
            break
        }
    }
    if ($runtimeStart -lt 0) {
        return
    }
    $runtimeLines = [System.Collections.Generic.List[string]]::new()
    for ($index = $runtimeStart + 1; $index -lt $lines.Count; $index++) {
        if ($lines[$index] -match '^[A-Za-z_][A-Za-z0-9_]*:\s*') {
            break
        }
        $runtimeLines.Add($lines[$index])
    }
    $levelMatch = [regex]::Match([string]::Join("`n", $runtimeLines), '(?m)^\s+adapter_level:\s*(\d+)\s*$')
    if (-not $levelMatch.Success) {
        return
    }
    $level = [int]$levelMatch.Groups[1].Value
    $runtimeText = [string]::Join("`n", $runtimeLines)
    if ($level -eq 1) {
        $protocolMatch = [regex]::Match($runtimeText, '(?ms)^  protocol_selftest:[ \t]*\r?\n(?<body>(?:^ {4,}.*(?:\r?\n|$))*)')
        $protocolCommand = $protocolMatch.Groups['body'].Value
        if (-not $protocolMatch.Success -or $protocolCommand -notmatch '(?m)^    command:\s*$' -or $protocolCommand -notmatch '(?m)^\s+-\s+\S') {
            $errors.Add("L1 运行时必须声明 runtime.protocol_selftest.command: $Image")
        } elseif ($protocolCommand -match '(?i)(?:--?version|\bcluster-version\b|\bversion\b)') {
            $errors.Add("L1 协议自检不得执行版本命令: $Image")
        } elseif ($protocolCommand -notmatch '(?i)(?:https?://|tcp://|\brpc\b|\bpeer\b|\bchannel\b|\bstatus\b|\bchain\b|\bsystem_[a-z0-9_]+\b|\beth_[a-z0-9_]+\b|\bget[A-Z][A-Za-z0-9_]*\b|/v[0-9]+(?:/|\b)|protocol[-_]selftest)') {
            $errors.Add("L1 协议自检必须声明本地 RPC、peer 或 REST 查询: $Image")
        }
        return
    }
    if ($runtimeText -match '(?m)^  protocol_selftest\s*:') {
        $errors.Add("runtime.protocol_selftest 仅适用于 L1: $Image")
    }

    $nativeMatch = [regex]::Match($runtimeText, '(?m)^  native:[ \t]*\r?\n(?<body>(?:^ {4,}[^\r\n]*(?:\r?\n|$))*)')
    if (-not $nativeMatch.Success) {
        $errors.Add("标准运行时缺少 runtime.native 声明: $Image")
        return
    }
    $nativeText = $nativeMatch.Groups['body'].Value
    foreach ($field in @('helper', 'profile', 'exec_target')) {
        if ($nativeText -notmatch "(?m)^\s{4}$([regex]::Escape($field)):\s*\S") {
            $errors.Add("标准运行时 native.$field 缺失: $Image")
        }
    }
    $actionsMatch = [regex]::Match($nativeText, '(?m)^    actions:[ \t]*\r?\n(?<body>(?:^ {6,}[^\r\n]*(?:\r?\n|$))*)')
    $actions = @([regex]::Matches($actionsMatch.Groups['body'].Value, '(?m)^ {6}([\w-]+):') | ForEach-Object { $_.Groups[1].Value })
    if ($actions.Count -eq 0) { $errors.Add("标准运行时必须声明 native.actions: $Image") }
    $selftest = (Get-ChaimirYamlBlock -Path $ManifestPath -BlockName 'capability_selftest') -join "`n"
    foreach ($action in $actions) {
        if ($action -notin @('deploy','tx','query','reset')) { $errors.Add("未知原生动作 ${action}: $Image"); continue }
        if ($action -eq 'reset') { continue }
        $field = if ($action -eq 'query') { 'query_target' } else { "${action}_payload" }
        if ($selftest -notmatch "(?m)^  ${field}:") { $errors.Add("缺少 capability_selftest.${field}: $Image") }
    }
    if (($actions -contains 'reset' -or $nativeText -match '(?m)^    reset_strategy:') -and $actions -notcontains 'query') {
        $errors.Add("重置必须声明查询以验证恢复: $Image")
    }
}

# Test-StructuredCapabilities 保证 runtime/infra/tool/judger 使用同一套能力字段。
function Test-StructuredCapabilities {
    param(
        [string]$Image,
        [string]$Category,
        [string]$Scope,
        [string]$ManifestPath
    )
    # infra 同时承载沙箱可编排组件和集群/平台设施。只有前者参与
    # CompositionSpec 能力解析；平台设施沿用自身的扁平能力说明。
    $requiresStructured = $Category -in @("runtime", "tool", "judger") -or
        ($Category -eq "infra" -and $Scope -eq "sandbox")
    if (-not $requiresStructured) {
        return
    }
    $lines = Get-Content -LiteralPath $ManifestPath
    $start = -1
    for ($index = 0; $index -lt $lines.Count; $index++) {
        if ($lines[$index] -match '^capabilities:\s*$') {
            $start = $index
            break
        }
    }
    if ($start -lt 0) {
        $errors.Add("$Category 镜像缺少 capabilities 结构: $Image")
        return
    }
    $body = [System.Collections.Generic.List[string]]::new()
    for ($index = $start + 1; $index -lt $lines.Count; $index++) {
        if ($lines[$index] -match '^[A-Za-z_][A-Za-z0-9_]*:\s*') {
            break
        }
        $body.Add($lines[$index])
    }
    foreach ($key in @('provides', 'requires', 'conflicts', 'cardinality', 'placement', 'config_schema', 'student_access')) {
        if (-not ($body -match "^  ${key}:\s*")) {
            $errors.Add("$Category 镜像 capabilities.$key 缺失: $Image")
        }
    }
}

# Test-StructuredBindings 校验依赖组件只使用角色化 bindings,拒绝旧的 required_bindings。
function Test-StructuredBindings {
    param(
        [string]$Image,
        [string]$Category,
        [string]$Scope,
        [string]$ManifestPath
    )
    $lines = Get-Content -LiteralPath $ManifestPath
    $contents = Get-Content -LiteralPath $ManifestPath -Raw
    if ($contents -match '(?m)^\s+required_bindings:\s*$') {
        $errors.Add("$Category 镜像仍使用已删除的 required_bindings 字段: $Image")
    }
    $requiresBindings = $Category -in @("tool", "judger") -or
        ($Category -eq "infra" -and $Scope -eq "sandbox")
    if (-not $requiresBindings) {
        return
    }

    $capabilities = Get-ChaimirYamlBlock -Path $ManifestPath -BlockName "capabilities"
    $requiresNonEmpty = $false
    $insideRequires = $false
    foreach ($line in $capabilities) {
        if ($line -match '^  requires:\s*$') {
            $insideRequires = $true
            continue
        }
        if ($insideRequires -and $line -match '^  [A-Za-z_][A-Za-z0-9_]*:\s*') {
            break
        }
        if ($insideRequires -and $line -match '^    -\s+\S') {
            $requiresNonEmpty = $true
            break
        }
    }

    $configEnvKeys = @{}
    $insideConfigKeys = $false
    foreach ($line in $lines) {
        if ($line -match '^env_keys:\s*$') {
            $insideConfigKeys = $false
            continue
        }
        if ($line -match '^  config:\s*$') {
            $insideConfigKeys = $true
            continue
        }
        if ($insideConfigKeys -and $line -match '^  [A-Za-z_][A-Za-z0-9_]*:\s*') {
            break
        }
        if ($insideConfigKeys -and $line -match '^    -\s+([A-Za-z_][A-Za-z0-9_]*)\s*$') {
            $configEnvKeys[$Matches[1]] = $true
        }
    }

    $bindingCount = 0
    for ($index = 0; $index -lt $lines.Count; $index++) {
        if ($lines[$index] -notmatch '^  bindings:\s*$') {
            continue
        }
        $items = [System.Collections.Generic.List[string]]::new()
        $current = [System.Collections.Generic.List[string]]::new()
        for ($cursor = $index + 1; $cursor -lt $lines.Count; $cursor++) {
            $line = $lines[$cursor]
            if ($line -match '^ {0,2}[A-Za-z_][A-Za-z0-9_]*:\s*') {
                break
            }
            if ($line -match '^    - name:\s*\S+') {
                if ($current.Count -gt 0) {
                    $items.Add([string]::Join("`n", $current))
                    $current = [System.Collections.Generic.List[string]]::new()
                }
            }
            if ($line.Trim() -ne '') {
                $current.Add($line)
            }
        }
        if ($current.Count -gt 0) {
            $items.Add([string]::Join("`n", $current))
        }
        if ($items.Count -eq 0) {
            $errors.Add("$Category bindings 不能为空: $Image")
            continue
        }
        $bindingCount += $items.Count
        $names = @{}
        foreach ($item in $items) {
            $nameMatch = [regex]::Match($item, '(?m)^\s{4}- name:\s*([A-Za-z][A-Za-z0-9_-]*)\s*$')
            if (-not $nameMatch.Success) {
                $errors.Add("$Category bindings 缺少合法 name: $Image")
                continue
            }
            $name = $nameMatch.Groups[1].Value
            if ($names.ContainsKey($name)) {
                $errors.Add("$Category bindings.name 重复: $Image -> $name")
            }
            $names[$name] = $true
            foreach ($field in @('capability', 'endpoint', 'protocol', 'required_at_start', 'config_binding')) {
                if ($item -notmatch "(?m)^\s{6}$([regex]::Escape($field)):\s*\S") {
                    $errors.Add("$Category binding $name 缺少 ${field}: $Image")
                }
            }
            $protocolMatch = [regex]::Match($item, '(?m)^\s{6}protocol:\s*(\S+)\s*$')
            if ($protocolMatch.Success -and $protocolMatch.Groups[1].Value -notin @('TCP', 'HTTP', 'HTTPS', 'WS', 'WSS', 'GRPC')) {
                $errors.Add("$Category binding $name 的 protocol 非法: $Image -> $($protocolMatch.Groups[1].Value)")
            }
            $configMatch = [regex]::Match($item, '(?m)^\s{6}config_binding:\s*env:([A-Za-z_][A-Za-z0-9_]*)\s*$')
            if (-not $configMatch.Success) {
                $errors.Add("$Category binding $name 的 config_binding 必须是 env:ENV_NAME: $Image")
            } elseif (-not $configEnvKeys.ContainsKey($configMatch.Groups[1].Value)) {
                $errors.Add("$Category binding $name 的环境键未在 manifest 声明: $Image -> $($configMatch.Groups[1].Value)")
            }
        }
    }
    if ($requiresNonEmpty -and $bindingCount -eq 0) {
        $errors.Add("$Category capabilities.requires 非空但没有 bindings: $Image")
    }
}

# Test-DeclaredChecksumFile 校验镜像 manifest 声明的源码/补丁摘要清单未被静默替换。
function Test-DeclaredChecksumFile {
    param(
        [string]$Image,
        [string]$ManifestPath
    )
    $upstream = Get-ChaimirYamlBlock -Path $ManifestPath -BlockName "upstream"
    $checksumFile = Get-ChaimirYamlValue -Lines $upstream -Key "patch_artifact_checksum_file"
    $declaredDigest = Get-ChaimirYamlValue -Lines $upstream -Key "patch_artifact_checksum_file_sha256"
    if ([string]::IsNullOrWhiteSpace($checksumFile) -and [string]::IsNullOrWhiteSpace($declaredDigest)) {
        return
    }
    if ([string]::IsNullOrWhiteSpace($checksumFile) -or $declaredDigest -notmatch '^sha256:[0-9a-f]{64}$') {
        $errors.Add("patch_artifact_checksum_file 与 patch_artifact_checksum_file_sha256 必须同时声明且使用 sha256: 摘要: $Image")
        return
    }
    $manifestDirectory = (Resolve-Path (Split-Path -Parent $ManifestPath)).Path
    $checksumPath = [System.IO.Path]::GetFullPath((Join-Path $manifestDirectory $checksumFile))
    if (-not $checksumPath.StartsWith($manifestDirectory + [System.IO.Path]::DirectorySeparatorChar, [System.StringComparison]::OrdinalIgnoreCase)) {
        $errors.Add("patch_artifact_checksum_file 不能越出镜像目录: $Image")
        return
    }
    if (-not (Test-Path -LiteralPath $checksumPath -PathType Leaf)) {
        $errors.Add("patch_artifact_checksum_file 不存在: $Image -> $checksumFile")
        return
    }
    $actualDigest = (Get-FileHash -LiteralPath $checksumPath -Algorithm SHA256).Hash.ToLowerInvariant()
    if ("sha256:$actualDigest" -ne $declaredDigest) {
        $errors.Add("patch_artifact_checksum_file 摘要不匹配: $Image")
    }
}

foreach ($entry in $catalog.Values) {
    $relative = $entry.Manifest.Substring($imagesRoot.Length).TrimStart("\", "/").Replace("\", "/")
    $parts = $relative.Split("/")
    if ($parts.Count -ne 3 -or $parts[2] -ne "manifest.yaml") {
        $errors.Add("manifest 目录必须是 images/<category>/<name>/manifest.yaml: $relative")
        continue
    }
    $category = $parts[0]
    $name = $parts[1]
    if ($category -notin $allowedCategories) {
        $errors.Add("镜像分类非法: $relative -> $category")
    }
    if ($entry.Image -ne "$category/$name") {
        $errors.Add("目录与逻辑镜像名不一致: $relative -> $($entry.Image)")
    }
    $lines = Get-Content -LiteralPath $entry.Manifest
    $contents = Get-Content -LiteralPath $entry.Manifest -Raw
    if ($contents -match '(?m)^local_dev:\s*$') {
        $errors.Add("manifest 不得包含专用 local_dev 配置,生产契约必须唯一: $relative")
    }
    if (-not $entry.PullByDigest) {
        $errors.Add("supply_chain.pull_by_digest 必须为 true: $relative")
    }
    $manifestCategory = Get-ChaimirTopLevelYamlValue -Lines $lines -Key "category"
    $manifestName = Get-ChaimirTopLevelYamlValue -Lines $lines -Key "name"
    if ($manifestCategory -ne $category -or $manifestName -ne $name) {
        $errors.Add("manifest category/name 与目录不一致: $relative")
    }
    $readmePath = Join-Path (Split-Path -Parent $entry.Manifest) "README.md"
    if (-not (Test-Path -LiteralPath $readmePath -PathType Leaf)) {
        $errors.Add("镜像目录缺少 README.md: $relative")
    }

    if ($entry.SourceType -in $buildSourceTypes) {
        $buildPaths = Resolve-ChaimirImageBuildPaths -RepoRoot $RepoRoot -ManifestPath $entry.Manifest
        $contextPath = $buildPaths.Context
        $dockerfilePath = $buildPaths.Dockerfile
        if (-not (Test-Path -LiteralPath $contextPath -PathType Container)) {
            $errors.Add("构建上下文不存在: $($entry.Image) -> $contextPath")
        }
        if (-not (Test-Path -LiteralPath $dockerfilePath -PathType Leaf)) {
            $errors.Add("Dockerfile 不存在: $($entry.Image) -> $dockerfilePath")
        } else {
            Test-DockerfileImmutableSources -Image $entry.Image -DockerfilePath $dockerfilePath -ManifestPath $entry.Manifest
        }
    } else {
        $unexpectedDockerfile = Join-Path (Split-Path -Parent $entry.Manifest) "Dockerfile"
        if (Test-Path -LiteralPath $unexpectedDockerfile -PathType Leaf) {
            $errors.Add("upstream-pinned 镜像不得维护 Dockerfile: $relative")
        }
    }

    if ($category -eq "runtime") {
        Test-RuntimeCapabilityDeclaration -Image $entry.Image -ManifestPath $entry.Manifest
    }
    Test-DeclaredChecksumFile -Image $entry.Image -ManifestPath $entry.Manifest
    $labels = Get-ChaimirYamlBlock -Path $entry.Manifest -BlockName "labels"
    $scope = Get-ChaimirYamlValue -Lines $labels -Key "chaimir.io/scope"
    Test-StructuredCapabilities -Image $entry.Image -Category $category -Scope $scope -ManifestPath $entry.Manifest
    Test-StructuredBindings -Image $entry.Image -Category $category -Scope $scope -ManifestPath $entry.Manifest

    if (-not $entry.Deployable -and $lock.ContainsKey($entry.Image)) {
        $errors.Add("已阻断镜像不得保留在 digest lock: $($entry.Image)")
    }
}

try {
    $null = @(Get-ChaimirImageBuildWaves -Dependencies $buildDependencies)
} catch {
    $errors.Add($_.Exception.Message)
}

foreach ($image in $lock.Keys) {
    if (-not $catalog.ContainsKey($image)) {
        $errors.Add("digest lock 包含未登记镜像: $image")
    }
    elseif (-not $catalog[$image].Deployable) {
        $errors.Add("digest lock 包含不可部署镜像: $image")
    } elseif ($catalog[$image].Upstream -and $lock[$image] -cne $catalog[$image].Upstream.Digest) {
        $errors.Add("digest lock 与 manifest.upstream.digest 不一致: $image")
    }
}
$unpromoted = @($deployableImages | Where-Object { -not $lock.ContainsKey($_) })
if (-not $AllowUnpromoted) {
    foreach ($image in $unpromoted) {
        $errors.Add("可部署镜像缺少正式 digest 期望值: $image")
    }
}

$attestations = $null
try {
    $document = Read-ChaimirProjectionDocument -Path (Resolve-Path -LiteralPath $deployConfigPath).ProviderPath
    $attestationEnv = Read-ChaimirAttestationEnv -Document $document
    $attestations = Read-ChaimirPlatformAttestations -Json $attestationEnv.Proof.Value -Registry $attestationEnv.Registry -Source "$deployConfigPath PLATFORM_IMAGE_ATTESTATIONS_JSON"
} catch {
    $errors.Add("${deployConfigPath}: $($_.Exception.Message)")
}
if ($null -ne $attestations) {
    foreach ($logical in $attestations.Keys) {
        $item = $attestations[$logical]
        if (-not $lock.ContainsKey($logical) -or $lock[$logical] -cne $item.Digest) {
            $errors.Add("PLATFORM_IMAGE_ATTESTATIONS_JSON 与正式 digest lock 不一致: $logical")
        }
        if (-not $catalog.ContainsKey($logical) -or -not $catalog[$logical].Deployable) {
            $errors.Add("PLATFORM_IMAGE_ATTESTATIONS_JSON 包含未登记或已阻断镜像: $logical")
        }
        if (-not $item.Passed) {
            $errors.Add("PLATFORM_IMAGE_ATTESTATIONS_JSON 包含未通过门禁的条目: $logical")
        }
    }
    foreach ($deployableImage in $deployableImages) {
        if (-not $attestations.ContainsKey($deployableImage) -and
            -not ($AllowUnpromoted -and -not $lock.ContainsKey($deployableImage))) {
            $errors.Add("PLATFORM_IMAGE_ATTESTATIONS_JSON 缺少可部署镜像证明: $deployableImage")
        }
    }
}

$goMod = Get-Content -LiteralPath (Join-Path $RepoRoot 'backend/go.mod') -Raw
if ($catalog.ContainsKey('base/go-builder')) {
    $goToolchain = [regex]::Match($goMod, '(?m)^toolchain[ \t]+go(\d+\.\d+\.\d+)[ \t]*\r?$')
    $builderDockerfile = Get-Content -LiteralPath (Join-Path $imagesRoot 'base/go-builder/Dockerfile') -Raw
    $builderSource = [regex]::Match($builderDockerfile, '(?m)^FROM golang:(\d+\.\d+\.\d+)-alpine@sha256:([a-f0-9]{64})[ \t]*\r?$')
    $builderUpstream = Get-ChaimirYamlBlock -Path (Join-Path $imagesRoot 'base/go-builder/manifest.yaml') -BlockName 'upstream'
    $builderFields = @($builderUpstream | Where-Object { $_ -cmatch '^  \S' })
    $builderTag = Get-ChaimirYamlValue -Lines $builderFields -Key 'version'
    $builderDigest = Get-ChaimirYamlValue -Lines $builderFields -Key 'sha256'
    if (-not $goToolchain.Success -or -not $builderSource.Success -or
        $builderSource.Groups[1].Value -cne $goToolchain.Groups[1].Value -or
        $builderTag -cne "go$($goToolchain.Groups[1].Value)" -or
        $builderDigest -cne $builderSource.Groups[2].Value) {
        $errors.Add('base/go-builder: Dockerfile 与 manifest 的上游版本和摘要必须一致，且版本须匹配 backend/go.mod 的 toolchain')
    }
}

if ($catalog.ContainsKey('infra/nats')) {
    $natsUpstream = Get-ChaimirYamlBlock -Path (Join-Path $imagesRoot 'infra/nats/manifest.yaml') -BlockName 'upstream'
    $natsTag = Get-ChaimirYamlValue -Lines $natsUpstream -Key 'version'
    $testVersion = [regex]::Match($goMod, '(?m)^[ \t]*github\.com/nats-io/nats-server/v2[ \t]+v(\d+\.\d+\.\d+)[ \t]*\r?$')
    if (-not $testVersion.Success -or $natsTag -cne "$($testVersion.Groups[1].Value)-alpine") {
        $errors.Add('infra/nats: upstream.version 与 backend/go.mod 的内嵌 NATS 测试版本必须一致')
    }
}

if ($errors.Count -gt 0) {
    Write-Error ("镜像元数据校验失败:`n" + ($errors -join "`n"))
    exit 1
}

if ($unpromoted.Count -gt 0) {
    Write-Output "Validated $($catalog.Count) manifests; $($unpromoted.Count) images await digest promotion."
} else {
    Write-Output "Validated $($catalog.Count) manifests and $($lock.Count) immutable digest entries."
}
