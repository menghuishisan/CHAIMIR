# 本脚本按 manifest 与构建产物 digest 锁顺序拉取 Chaimir 镜像。
param(
    [string]$Root = (Split-Path -Parent $MyInvocation.MyCommand.Path),
    [ValidateSet("all", "upstream-pinned", "built")]
    [string]$Scope = "all",
    [string]$Registry = $env:CHAIMIR_IMAGE_REGISTRY,
    [string]$DockerConfig = $env:DOCKER_CONFIG,
    [string]$DigestLock = "",
    [string[]]$Images = @(),
    [int]$MaxAttempts = 3,
    [int]$RetryDelaySeconds = 5,
    [ValidateRange(1, 2147483)]
    [int]$DockerTimeoutSeconds = 120
)

$ErrorActionPreference = "Stop"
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
if ([string]::IsNullOrWhiteSpace($DigestLock)) {
    $DigestLock = Join-Path $Root "image-digests.lock"
}
if ($MaxAttempts -lt 1) {
    throw "MaxAttempts 必须大于等于 1"
}
if ($RetryDelaySeconds -lt 0) {
    throw "RetryDelaySeconds 不能小于 0"
}
# Read-Components 解析 manifest upstream.components 列表,供多组件上游按 digest 拉取。
function Read-Components {
    param([string[]]$Upstream)
    $components = @()
    $current = $null
    foreach ($line in $Upstream) {
        if ($line -match "^\s*-\s+image:\s*(.+?)\s*$") {
            if ($current) {
                $components += $current
            }
            $current = [ordered]@{ image = $Matches[1].Trim().Trim('"').Trim("'") }
            continue
        }
        if ($current -and $line -match "^\s+registry:\s*(.+?)\s*$") {
            $current.registry = $Matches[1].Trim().Trim('"').Trim("'")
            continue
        }
        if ($current -and $line -match "^\s+version:\s*(.+?)\s*$") {
            $current.version = $Matches[1].Trim().Trim('"').Trim("'")
            continue
        }
        if ($current -and $line -match "^\s+digest:\s*(sha256:[0-9a-f]{64})\s*$") {
            $current.digest = $Matches[1]
        }
    }
    if ($current) {
        $components += $current
    }
    return $components
}

# Add-ImageRef 将去重后的镜像引用加入待处理集合。
function Add-ImageRef {
    param(
        [System.Collections.Generic.List[object]]$Items,
        [hashtable]$Seen,
        [string]$Ref,
        [string]$Manifest
    )
    if ($Seen.ContainsKey($Ref)) {
        return
    }
    $Seen[$Ref] = $true
    $Items.Add([pscustomobject]@{ Ref = $Ref; Manifest = $Manifest })
}

# Add-UpstreamRefs 收集单一或多组件上游的不可变镜像引用并记录缺失项。
function Add-UpstreamRefs {
    param(
        [string]$ManifestPath,
        [System.Collections.Generic.List[object]]$Items,
        [hashtable]$Seen,
        [System.Collections.Generic.List[string]]$Missing
    )
    $upstream = Get-ChaimirYamlBlock -Path $ManifestPath -BlockName "upstream"
    $registry = Get-ChaimirYamlValue -Lines $upstream -Key "registry"
    $image = Get-ChaimirYamlValue -Lines $upstream -Key "image"
    $digest = Get-ChaimirYamlValue -Lines $upstream -Key "digest"
    $components = Read-Components -Upstream $upstream

    if ($components.Count -gt 0) {
        foreach ($component in $components) {
            if (-not $component.digest) {
                $Missing.Add(("{0}: component {1}:{2} 缺少 digest" -f $ManifestPath, $component.image, $component.version))
                continue
            }
            $componentRegistry = $component.registry
            if ([string]::IsNullOrWhiteSpace($componentRegistry)) {
                $componentRegistry = $registry
            }
            if ([string]::IsNullOrWhiteSpace($componentRegistry)) {
                $componentRegistry = "docker.io"
            }
            Add-ImageRef -Items $Items -Seen $Seen -Ref "$componentRegistry/$($component.image)@$($component.digest)" -Manifest $ManifestPath
        }
        return
    }

    if ([string]::IsNullOrWhiteSpace($registry) -or [string]::IsNullOrWhiteSpace($image) -or [string]::IsNullOrWhiteSpace($digest)) {
        $Missing.Add(("{0}: upstream registry/image/digest 缺失" -f $ManifestPath))
        return
    }
    Add-ImageRef -Items $Items -Seen $Seen -Ref "$registry/$image@$digest" -Manifest $ManifestPath
}

# Add-BuiltRef 将平台构建镜像按正式 digest lock 加入待处理集合。
function Add-BuiltRef {
    param(
        [string]$ImageName,
        [string]$ManifestPath,
        [hashtable]$DigestLockItems,
        [System.Collections.Generic.List[object]]$Items,
        [hashtable]$Seen,
        [System.Collections.Generic.List[string]]$Missing
    )
    $digest = $DigestLockItems[$ImageName]
    if ([string]::IsNullOrWhiteSpace($digest)) {
        $Missing.Add(("{0}: 缺少构建产物 digest,请在 image-digests.lock 中声明 {1} 的不可变 digest" -f $ManifestPath, $ImageName))
        return
    }
    Add-ImageRef -Items $Items -Seen $Seen -Ref "$Registry/$ImageName@$digest" -Manifest $ManifestPath
}

# Invoke-DockerCli 统一注入可选 Docker 凭据目录后调用 Docker CLI。
function Invoke-DockerCli {
    param([string[]]$Arguments)
    $baseArguments = @()
    if (-not [string]::IsNullOrWhiteSpace($DockerConfig)) {
        $baseArguments += @("--config", $DockerConfig)
    }
    Invoke-ChaimirDocker -Arguments ($baseArguments + $Arguments) -TimeoutSeconds $DockerTimeoutSeconds
}

# Get-LocalImageRefSet 一次性读取本地不可变引用,避免为每个镜像重复启动 Docker CLI。
function Get-LocalImageRefSet {
    $result = Invoke-DockerCli -Arguments @('image', 'ls', '--digests', '--no-trunc', '--format', '{{.Repository}}|{{.Digest}}')
    if ($result.Code -ne 0) {
        if ($result.Text) { Write-Warning $result.Text }
        throw "读取本地镜像 digest 集合失败, exit=$($result.Code)"
    }

    $refs = @{}
    foreach ($line in ($result.Stdout -split "`r?`n")) {
        $parts = ([string]$line).Split("|", 2)
        if ($parts.Count -ne 2) {
            continue
        }
        $repository = $parts[0].Trim()
        $digest = $parts[1].Trim()
        if ($repository -eq "<none>" -or $digest -notmatch "^sha256:[0-9a-f]{64}$") {
            continue
        }

        $refs["$repository@$digest"] = $true
        $firstSegment = $repository.Split("/", 2)[0]
        if (-not $repository.Contains("/")) {
            $refs["docker.io/library/$repository@$digest"] = $true
        } elseif (-not $firstSegment.Contains(".") -and -not $firstSegment.Contains(":") -and $firstSegment -ne "localhost") {
            $refs["docker.io/$repository@$digest"] = $true
        }
    }
    return $refs
}

# Invoke-DockerPullWithRetry 按配置重试拉取,并只清理由本次失败产生的新引用。
function Invoke-DockerPullWithRetry {
    param([object]$Item)
    for ($attempt = 1; $attempt -le $MaxAttempts; $attempt++) {
        Write-Host "Pulling [$attempt/$MaxAttempts] $($Item.Ref)"
        $result = Invoke-DockerCli -Arguments @('pull', $Item.Ref)
        if ($result.Code -eq 0) {
            if ($result.Text) { Write-Host $result.Text }
            return $true
        }

        if ($result.Text) { Write-Warning $result.Text }
        Write-Warning "镜像拉取失败: $($Item.Ref), attempt=$attempt, exit=$($result.Code)"
        # 远端明确返回 manifest 不存在时属于确定性清单错误，不重复消耗网络重试窗口；
        # 其余 502、TLS、超时等暂态错误继续按 MaxAttempts 重试。
        $deterministicMissing = -not $result.TimedOut -and $result.Text -match '(?i)(manifest unknown|not found|name unknown|repository does not exist)'
        $cleanup = Invoke-DockerCli -Arguments @('image', 'rm', $Item.Ref)
        if ($cleanup.Code -ne 0) {
            Write-Warning "清理失败镜像引用未完成: $($Item.Ref), exit=$($cleanup.Code)"
        }
        if ($deterministicMissing) {
            Write-Warning "远端未找到精确 digest，停止该镜像重试并继续收集其他镜像: $($Item.Ref)"
            break
        }
        if ($attempt -lt $MaxAttempts -and $RetryDelaySeconds -gt 0) {
            Start-Sleep -Seconds $RetryDelaySeconds
        }
    }
    return $false
}

$rootPath = (Resolve-Path -LiteralPath $Root).Path
$catalog = Get-ChaimirImageCatalog -ImagesRoot $rootPath
$selected = @($catalog.Values | Where-Object {
    $entryScope = if ($_.SourceType -eq 'upstream-pinned') { 'upstream-pinned' } else { 'built' }
    $_.Deployable -and ($Images.Count -eq 0 -or $_.Image -cin $Images) -and
        ($Scope -eq 'all' -or $Scope -eq $entryScope)
} | Sort-Object Manifest)
$selectedNames = $selected.Image
foreach ($image in $Images) {
    if ($image -cnotin $selectedNames) {
        if (-not $catalog.ContainsKey($image) -or $catalog[$image].Image -cne $image) {
            throw "所选镜像未登记: $image"
        }
        if (-not $catalog[$image].Deployable) {
            throw "所选镜像不可部署: $image ($($catalog[$image].BlockReason))"
        }
        throw "所选镜像不属于 ${Scope} 范围: $image"
    }
}

$digestLockItems = Read-ChaimirDigestLock -Path $DigestLock
$items = New-Object System.Collections.Generic.List[object]
$seen = @{}
$missing = New-Object System.Collections.Generic.List[string]

foreach ($entry in $selected) {
    if ($entry.SourceType -eq 'upstream-pinned') {
        Add-UpstreamRefs -ManifestPath $entry.Manifest -Items $items -Seen $seen -Missing $missing
    } else {
        Add-BuiltRef -ImageName $entry.Image -ManifestPath $entry.Manifest -DigestLockItems $digestLockItems -Items $items -Seen $seen -Missing $missing
    }
}

if ($missing.Count -gt 0) {
    Write-Error ("Refusing to pull images because immutable digests are missing or invalid:`n" + ($missing -join "`n"))
    exit 1
}

if ($items.Count -gt 0) {
    $localImageRefs = Get-LocalImageRefSet
}
$failures = New-Object System.Collections.Generic.List[string]
$existingCount = 0
$pulledCount = 0
foreach ($item in $items) {
    if ($localImageRefs.ContainsKey($item.Ref)) {
        Write-Host "Skipping existing image $($item.Ref)"
        $existingCount++
        continue
    }
    if (-not (Invoke-DockerPullWithRetry -Item $item)) {
        $failures.Add("$($item.Ref) ($($item.Manifest))")
        # 网络或仓库瞬态失败只记录当前镜像，继续处理剩余闭包，避免首个失败掩盖后续问题。
        continue
    }
    $pulledCount++
}

if ($failures.Count -gt 0) {
    Write-Error ("Image pull failed after retries:`n" + ($failures -join "`n"))
    exit 1
}

Write-Host "Prepared $($items.Count) image references successfully. existing=$existingCount pulled=$pulledCount scope=$Scope registry=$Registry"
