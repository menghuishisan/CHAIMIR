# 本脚本合并已验证镜像 digest 片段,并同步仓库内唯一的静态镜像引用。
param(
    [string]$RepoRoot = "",
    [Parameter(Mandatory = $true)]
    [string]$FragmentsPath,
    [string]$DigestLockPath = "",
    [string]$ExpectedDigestLockPath = "",
    [string[]]$KustomizePaths = @(),
    [string[]]$EnvPaths = @(),
    [string]$SimAdapterEnvKey = "SIM_BACKEND_STDIO_ADAPTERS_JSON",
    [string[]]$AttestationEnvPaths = @(),
    [string]$AttestationEnvKey = "PLATFORM_IMAGE_ATTESTATIONS_JSON",
    [string]$RegistryEnvKey = "IMAGE_REGISTRY"
)

$ErrorActionPreference = "Stop"
if ([string]::IsNullOrWhiteSpace($RepoRoot)) {
    $RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
}
Import-Module (Join-Path $PSScriptRoot "lib\ImageMetadata.psm1") -Force

if ([string]::IsNullOrWhiteSpace($DigestLockPath)) {
    $DigestLockPath = Join-Path $RepoRoot "images\image-digests.lock"
}
if ($KustomizePaths.Count -eq 0) {
    $KustomizePaths = @(
        (Join-Path $RepoRoot "deploy\base\kustomization.yaml"),
        (Join-Path $RepoRoot "deploy\components\middleware\kustomization.yaml")
    )
}
if ($EnvPaths.Count -eq 0) {
    $EnvPaths = @(
        (Join-Path $RepoRoot "backend\.env.example"),
        (Join-Path $RepoRoot "deploy\config\chaimir.env")
    )
}
if ($AttestationEnvPaths.Count -eq 0) {
    $AttestationEnvPaths = @(
        (Join-Path $RepoRoot "deploy\config\chaimir.env"),
        (Join-Path $RepoRoot "backend\.env")
    ) | Where-Object { Test-Path -LiteralPath $_ }
}

function Read-PromotionDocument {
    param([string]$Path)
    $bytes = [System.IO.File]::ReadAllBytes($Path)
    $hasUTF8BOM = $bytes.Length -ge 3 -and $bytes[0] -eq 0xEF -and $bytes[1] -eq 0xBB -and $bytes[2] -eq 0xBF
    $offset = if ($hasUTF8BOM) { 3 } else { 0 }
    $encoding = [System.Text.UTF8Encoding]::new($hasUTF8BOM, $true)
    $text = $encoding.GetString($bytes, $offset, $bytes.Length - $offset)
    $newline = if ($text.Contains("`r`n")) { "`r`n" } else { "`n" }
    $lines = [System.Collections.Generic.List[string]]::new()
    $reader = [System.IO.StringReader]::new($text)
    try {
        while ($null -ne ($line = $reader.ReadLine())) {
            $lines.Add($line)
        }
    } finally {
        $reader.Dispose()
    }
    return [pscustomobject]@{
        Path = $Path
        Encoding = $encoding
        Newline = $newline
        HasTrailingNewline = $text.EndsWith("`n")
        Lines = $lines
    }
}

# Get-KustomizeLogicalImage 将部署占位名映射到镜像治理目录的逻辑名。
function Get-KustomizeLogicalImage {
    param([string]$Name)
    if ($Name -notmatch "^chaimir/(.+)$") {
        return $null
    }
    $suffix = $Matches[1]
    if ($suffix -in @("backend", "frontend", "migrate", "cron")) {
        return "service/$suffix"
    }
    return $suffix
}

# Update-KustomizeDigests 更新资源所属 Kustomize 层的 images 条目,overlay 不复制 digest。
function Update-KustomizeDigests {
    param(
        $Document,
        [hashtable]$Digests
    )
    $source = $Document.Lines
    $output = [System.Collections.Generic.List[string]]::new()
    $index = 0
    while ($index -lt $source.Count) {
        if ($source[$index] -notmatch "^\s+-\s+name:\s+([^#\s]+)\s*$") {
            $output.Add($source[$index])
            $index++
            continue
        }

        $logical = Get-KustomizeLogicalImage -Name $Matches[1]
        $end = $index + 1
        while ($end -lt $source.Count -and $source[$end] -notmatch "^\s+-\s+name:\s+") {
            $end++
        }
        $block = [System.Collections.Generic.List[string]]::new()
        for ($blockIndex = $index; $blockIndex -lt $end; $blockIndex++) {
            $block.Add($source[$blockIndex])
        }

        if (-not [string]::IsNullOrWhiteSpace($logical) -and $Digests.ContainsKey($logical)) {
            $digestIndex = -1
            $tagIndex = -1
            $newNameIndex = -1
            for ($blockIndex = 1; $blockIndex -lt $block.Count; $blockIndex++) {
                if ($block[$blockIndex] -match "^\s+newName:\s+") {
                    $newNameIndex = $blockIndex
                }
                elseif ($block[$blockIndex] -match "^\s+digest:\s+") {
                    $digestIndex = $blockIndex
                }
                elseif ($block[$blockIndex] -match "^\s+newTag:\s+") {
                    $tagIndex = $blockIndex
                }
            }
            $digestLine = "    digest: $($Digests[$logical])"
            if ($digestIndex -ge 0) {
                $block[$digestIndex] = $digestLine
            }
            elseif ($tagIndex -ge 0) {
                $block[$tagIndex] = $digestLine
            }
            elseif ($newNameIndex -ge 0) {
                $block.Insert($newNameIndex + 1, $digestLine)
            }
            else {
                throw "$($Document.Path) 中镜像 $logical 缺少 newName"
            }
        }

        foreach ($line in $block) {
            $output.Add($line)
        }
        $index = $end
    }
    $Document.Lines = $output
}

# Update-SimAdapterDigests 解析 env 中的 JSON 能力目录并替换已晋升镜像的 digest。
function Update-SimAdapterDigests {
    param(
        $Document,
        [string]$Key,
        [hashtable]$Digests
    )
    $path = $Document.Path
    $lines = $Document.Lines
    $matched = $false
    for ($index = 0; $index -lt $lines.Count; $index++) {
        if ($lines[$index] -notmatch "^$([regex]::Escape($Key))=(.*)$") {
            continue
        }
        if ($matched) {
            throw "$Path 中 $Key 重复"
        }
        $matched = $true
        $jsonValue = $Matches[1]
        $parsedProfiles = ConvertFrom-Json -InputObject $jsonValue
        # Windows PowerShell 5.1 将 JSON 数组解码为带 value/Count 属性的包装对象;
        # 统一解包后再遍历,避免只处理包装对象导致配置数组被截断。
        if ($parsedProfiles.PSObject.Properties.Name -contains "value" -and $parsedProfiles.PSObject.Properties.Name -contains "Count") {
            $parsedProfiles = @($parsedProfiles.value)
        } else {
            $parsedProfiles = @($parsedProfiles)
        }
        $profiles = [System.Collections.Generic.List[object]]::new()
        foreach ($parsedProfile in $parsedProfiles) {
            $profiles.Add($parsedProfile)
        }
        if ($profiles.Count -eq 0) {
            throw "$Path 中 $Key 不能为空数组"
        }
        foreach ($profile in $profiles) {
            $imageRef = [string]$profile.image
            if ($imageRef -notmatch "^(.+/)([^/]+/[^/@]+)@sha256:[0-9a-f]{64}$") {
                throw "$Path 中 $Key 包含非法镜像引用"
            }
            $prefix = $Matches[1]
            $logical = $Matches[2]
            if ($Digests.ContainsKey($logical)) {
                $profile.image = "$prefix$logical@$($Digests[$logical])"
            }
        }
        $json = ConvertTo-Json -InputObject $profiles.ToArray() -Compress -Depth 32
        $lines[$index] = "$Key=$json"
    }
    if (-not $matched) {
        throw "$Path 缺少 $Key"
    }
}

# Update-ImageAttestations 只用已验证片段更新证明,并清除已离开权威锁的旧项。
function Update-ImageAttestations {
    param(
        $Document,
        [string]$Key,
        [string]$RegistryKey,
        [hashtable]$Digests,
        [hashtable]$VerifiedDigests
    )
    $path = $Document.Path
    $lines = $Document.Lines
    $keyIndex = -1
    $registry = ""
    for ($index = 0; $index -lt $lines.Count; $index++) {
        if ($lines[$index] -match "^$([regex]::Escape($Key))=(.*)$") {
            if ($keyIndex -ge 0) {
                throw "$Path 中 $Key 重复"
            }
            $keyIndex = $index
            $jsonValue = $Matches[1]
        }
        if ($lines[$index] -match "^$([regex]::Escape($RegistryKey))=(.+)$") {
            $registry = $Matches[1].Trim().TrimEnd("/")
        }
    }
    if ($keyIndex -lt 0) {
        throw "$Path 缺少 $Key"
    }
    if ([string]::IsNullOrWhiteSpace($registry) -or $registry.Contains("://") -or $registry.Contains("/")) {
        throw "$Path 中 $RegistryKey 必须是 registry host 或 host:port"
    }

    $byLogical = @{}
    $parsedAttestations = ConvertFrom-Json -InputObject $jsonValue
    # Windows PowerShell 5.1 的 JSON 数组包装对象必须先解包,否则 foreach 只会看到空 image_url。
    if ($parsedAttestations.PSObject.Properties.Name -contains "value" -and $parsedAttestations.PSObject.Properties.Name -contains "Count") {
        $parsedAttestations = @($parsedAttestations.value)
    } else {
        $parsedAttestations = @($parsedAttestations)
    }
    foreach ($item in $parsedAttestations) {
        $imageURL = [string]$item.image_url
        $canonicalPrefix = "^$([regex]::Escape($registry))/"
        if ($imageURL -notmatch "$canonicalPrefix([^/]+/[^/@]+)@(sha256:[0-9a-f]{64})$") {
            throw "$Path 中 $Key 必须使用 canonical registry $registry"
        }
        $prefix = "$registry/"
        $logical = $Matches[1]
        $digest = $Matches[2]
        if ($byLogical.ContainsKey($logical)) {
            throw "$Path 中 $Key 重复登记 $logical"
        }
        # 未选镜像的既有证明必须保留，但只能保留仍在权威锁中且 digest 未漂移的通过项。
        # 本轮已验证片段优先覆盖同一逻辑镜像，避免旧证明遮蔽新 digest。
        if (-not $Digests.ContainsKey($logical) -or $Digests[$logical] -ne $digest) {
            continue
        }
        if ($VerifiedDigests.ContainsKey($logical)) {
            $digest = $VerifiedDigests[$logical]
            $byLogical[$logical] = [pscustomobject][ordered]@{
                image_url       = "$prefix$logical@$digest"
                digest          = $digest
                cosign_verified = $true
                trivy_status    = "passed"
            }
            continue
        } elseif (-not [bool]$item.cosign_verified -or -not [string]::Equals(([string]$item.trivy_status), "passed", [System.StringComparison]::OrdinalIgnoreCase)) {
            continue
        }
        # Runtime config accepts only the four attestation contract fields;
        # evidence paths remain in the evidence directory, never in env JSON.
        $byLogical[$logical] = [pscustomobject][ordered]@{
            image_url       = "$prefix$logical@$digest"
            digest          = $digest
            cosign_verified = $true
            trivy_status    = "passed"
        }
    }

    foreach ($logical in $VerifiedDigests.Keys) {
        if ($byLogical.ContainsKey($logical)) {
            continue
        }
        $digest = $VerifiedDigests[$logical]
        $byLogical[$logical] = [pscustomobject][ordered]@{
            image_url       = "$registry/$logical@$digest"
            digest          = $digest
            cosign_verified = $true
            trivy_status    = "passed"
        }
    }
    $attestations = @($byLogical.Values | Sort-Object image_url)
    # 显式转换为数组再序列化，确保单项和多项结果都保持 JSON 数组。
    $json = ConvertTo-Json -InputObject ([array]$attestations) -Compress -Depth 8
    $lines[$keyIndex] = "$Key=$json"
}

$fragments = Read-ChaimirDigestFragments -Directory $FragmentsPath
$catalog = Get-ChaimirImageCatalog -ImagesRoot (Join-Path $RepoRoot "images")
foreach ($image in $fragments.Keys) {
    if (-not $catalog.ContainsKey($image)) {
        throw "digest 片段引用未登记镜像: $image"
    }
    if (-not $catalog[$image].Deployable) {
        throw "digest 片段不能晋升 manifest 已阻断的镜像: $image"
    }
}

$merged = Read-ChaimirDigestLock -Path $DigestLockPath -Required
if ($ExpectedDigestLockPath) {
    $expected = Read-ChaimirDigestLock -Path $ExpectedDigestLockPath -Required
    foreach ($image in $fragments.Keys) {
        if ($merged[$image] -ne $expected[$image] -and $merged[$image] -ne $fragments[$image]) {
            throw "镜像 $image 已在发布后发生变化；拒绝覆盖当前 digest，请从更新后的 main 重新发布。"
        }
    }
}
# 正式锁只保留当前 catalog 中仍允许部署的镜像,避免旧 manifest 状态与部署引用并存。
foreach ($image in @($merged.Keys)) {
    if (-not $catalog.ContainsKey($image) -or -not $catalog[$image].Deployable) {
        $merged.Remove($image)
    }
}
foreach ($image in $fragments.Keys) {
    $merged[$image] = $fragments[$image]
}
foreach ($image in $merged.Keys) {
    $upstream = $catalog[$image].Upstream
    if ($upstream -and $merged[$image] -cne $upstream.Digest) {
        throw "晋升后的 digest 锁与 manifest.upstream.digest 不一致: $image"
    }
}

$pathComparer = if ([System.IO.Path]::DirectorySeparatorChar -eq '\') {
    [System.StringComparer]::OrdinalIgnoreCase
} else {
    [System.StringComparer]::Ordinal
}
$documents = [System.Collections.Generic.Dictionary[string, object]]::new($pathComparer)
$lockPath = (Resolve-Path -LiteralPath $DigestLockPath).ProviderPath
$KustomizePaths = @(foreach ($path in $KustomizePaths) { (Resolve-Path -LiteralPath $path).ProviderPath })
$EnvPaths = @(foreach ($path in $EnvPaths) { (Resolve-Path -LiteralPath $path).ProviderPath })
$AttestationEnvPaths = @(foreach ($path in $AttestationEnvPaths) { (Resolve-Path -LiteralPath $path).ProviderPath })
foreach ($path in ($KustomizePaths + $EnvPaths + $AttestationEnvPaths)) {
    if ($pathComparer.Equals($path, $lockPath)) {
        throw "投影目标不能与正式摘要锁相同: $path"
    }
    if (-not $documents.ContainsKey($path)) {
        $documents.Add($path, (Read-PromotionDocument -Path $path))
    }
}
foreach ($kustomizePath in $KustomizePaths) {
    Update-KustomizeDigests -Document $documents[$kustomizePath] -Digests $merged
}
foreach ($envPath in $EnvPaths) {
    Update-SimAdapterDigests -Document $documents[$envPath] -Key $SimAdapterEnvKey -Digests $merged
}
foreach ($envPath in $AttestationEnvPaths) {
    Update-ImageAttestations -Document $documents[$envPath] -Key $AttestationEnvKey -RegistryKey $RegistryEnvKey -Digests $merged -VerifiedDigests $fragments
}

Write-ChaimirDigestLock -Path $lockPath -Items $merged
foreach ($document in $documents.Values) {
    $contents = [string]::Join($document.Newline, $document.Lines)
    if ($document.HasTrailingNewline) {
        $contents += $document.Newline
    }
    [System.IO.File]::WriteAllText($document.Path, $contents, $document.Encoding)
}

Write-Host "Promoted $($fragments.Count) verified image digests; authoritative lock contains $($merged.Count) entries."
