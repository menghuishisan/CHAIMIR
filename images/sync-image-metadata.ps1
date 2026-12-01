# 本脚本合并已验证镜像 digest 片段,并同步仓库内唯一的静态镜像引用。
[CmdletBinding(PositionalBinding = $false)]
param(
    [string]$RepoRoot = "",
    [Parameter(Mandatory = $true)]
    [string]$FragmentsPath,
    [ValidatePattern('\A(?-i:[0-9a-f]{40})\z')]
    [string]$SourceCommit,
    [ValidatePattern('\A(?-i:[0-9a-f]{40})\z')]
    [string]$TargetCommit,
    [ValidatePattern('\A(?-i:[0-9a-f]{40})\z')]
    [string]$PendingCommit
)

$ErrorActionPreference = "Stop"
if (($SourceCommit -and -not $TargetCommit) -or (-not $SourceCommit -and ($TargetCommit -or $PendingCommit))) {
    throw '托管晋升必须同时指定 SourceCommit 和 TargetCommit，且仅托管晋升可以指定 PendingCommit。'
}
if ([string]::IsNullOrWhiteSpace($RepoRoot)) {
    $RepoRoot = Join-Path $PSScriptRoot ".."
}
$RepoRoot = (Resolve-Path -LiteralPath $RepoRoot).ProviderPath
$metadataModule = Join-Path $PSScriptRoot "lib\ImageMetadata.psm1"
Import-Module $metadataModule -Force

$lockPath = Join-Path $RepoRoot "images\image-digests.lock"

function Read-PromotionGitValue {
    param([string[]]$Arguments)
    $result = Invoke-ChaimirProcess -FilePath 'git' -Arguments $Arguments -WorkingDirectory $RepoRoot -TimeoutSeconds 30
    if ($result.Code -ne 0) {
        throw "无法核对晋升提交 ($($Arguments -join ' ')): $($result.Text)"
    }
    return $result.Stdout
}

function Assert-PromotionBuildFile {
    param([string]$Commit, [string]$Path, [string]$SourcePath)
    $sourceBlob = (Read-PromotionGitValue -Arguments @('rev-parse', '--verify', "${Commit}:$SourcePath")).Trim()
    $targetBlob = (Read-PromotionGitValue -Arguments @('hash-object', '--no-filters', '--', $Path)).Trim()
    if ($sourceBlob -cne $targetBlob) {
        throw "构建定义与晋升依据 $Commit 不一致: $SourcePath；请从更新后的 main 重新发布。"
    }
}

function Read-PromotionLock {
    param([string]$Commit)
    $revision = "${Commit}:images/image-digests.lock"
    Read-ChaimirDigestLock -Path $revision -Lines ((Read-PromotionGitValue -Arguments @('show', $revision)) -split '\r?\n')
}

function Assert-PromotionCandidates {
    param([hashtable]$Catalog, [string[]]$Images, [string]$Commit, [hashtable]$BuildDigests, [hashtable]$Proposed)

    if ($Images | Where-Object { -not $Catalog[$_].Upstream } | Select-Object -First 1) {
        $action = 'deploy/ci/build-scan-sign-push/action.yml'
        Assert-PromotionBuildFile -Commit $Commit -Path $metadataModule -SourcePath 'images/lib/ImageMetadata.psm1'
        Assert-PromotionBuildFile -Commit $Commit -Path (Join-Path $RepoRoot $action) -SourcePath $action
    }
    foreach ($image in $Images) {
        $entry = $Catalog[$image]
        $manifest = "images/$image/manifest.yaml"
        Assert-PromotionBuildFile -Commit $Commit -Path $entry.Manifest -SourcePath $manifest
        if ($entry.Upstream) { continue }
        $paths = Resolve-ChaimirImageBuildPaths -RepoRoot $RepoRoot -ManifestPath $entry.Manifest
        $prefix = $RepoRoot.TrimEnd([char[]]@('/', '\')) + [IO.Path]::DirectorySeparatorChar
        if (-not $paths.Dockerfile.StartsWith($prefix, [StringComparison]::Ordinal)) {
            throw "镜像 $image 的 Dockerfile 不在发布仓库内"
        }
        $dockerfile = $paths.Dockerfile.Substring($prefix.Length).Replace('\', '/')
        Assert-PromotionBuildFile -Commit $Commit -Path $paths.Dockerfile -SourcePath $dockerfile
        $sources = Get-ChaimirImageBuildSources -ManifestPath $entry.Manifest -DockerfileText (Get-Content -LiteralPath $paths.Dockerfile -Raw)
        foreach ($base in $sources.Values) {
            if ($base.Contains('@')) { continue }
            if (-not $Catalog.ContainsKey($base) -or -not $Catalog[$base].Deployable) {
                throw "镜像 $image 的直接基座未登记或已退役: $base"
            }
            if (-not $BuildDigests.ContainsKey($base) -or $Proposed[$base] -cne $BuildDigests[$base]) {
                throw "镜像 $image 的直接基座 $base 缺少有效摘要或与晋升依据 $Commit 不一致；请先处理现有晋升 PR，再从更新后的 main 重新发布。"
            }
        }
    }
}

function Assert-HostedPromotionSource {
    param([hashtable]$Catalog, [hashtable]$Fragments, [hashtable]$Current, [hashtable]$Proposed)

    $source = Read-PromotionLock -Commit $SourceCommit
    $target = Read-PromotionLock -Commit $TargetCommit
    $pending = if ($PendingCommit) { Read-PromotionLock -Commit $PendingCommit }
    foreach ($image in $Fragments.Keys) {
        if ($Current[$image] -cne $source[$image] -and $Current[$image] -cne $Fragments[$image]) {
            throw "镜像 $image 已在发布后发生变化；拒绝覆盖当前 digest，请从更新后的 main 重新发布。"
        }
        # 同批上游由构建波次注入，并接受与其他候选相同的自身冲突检查。
        $source[$image] = $Fragments[$image]
    }
    $retained = @(
        foreach ($image in $Current.Keys) {
            if ($Current[$image] -ceq $target[$image] -or -not $Proposed.ContainsKey($image)) { continue }
            if (-not $PendingCommit -or $Current[$image] -cne $pending[$image]) {
                throw "镜像 $image 的待合并摘要与重放前 PR head 不一致。"
            }
            if (-not $Fragments.ContainsKey($image)) { $image }
        }
    )
    Assert-PromotionCandidates -Catalog $Catalog -Images @($Fragments.Keys) -Commit $SourceCommit -BuildDigests $source -Proposed $Proposed
    if ($retained.Count) {
        Assert-PromotionCandidates -Catalog $Catalog -Images $retained -Commit $PendingCommit -BuildDigests $pending -Proposed $Proposed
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
        [hashtable]$Digests
    )
    $key = 'SIM_BACKEND_STDIO_ADAPTERS_JSON'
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
        $AttestationEnv,
        [hashtable]$Digests,
        [hashtable]$VerifiedDigests
    )
    $registry = $attestationEnv.Registry
    $source = "$($Document.Path) PLATFORM_IMAGE_ATTESTATIONS_JSON"
    $existing = Read-ChaimirPlatformAttestations -Json $attestationEnv.Proof.Value -Registry $registry -Source $source
    $byLogical = @{}
    foreach ($logical in $existing.Keys) {
        $item = $existing[$logical]
        if ($VerifiedDigests.ContainsKey($logical) -or $Digests[$logical] -cne $item.Digest) {
            continue
        }
        if (-not $item.Passed) {
            throw "$source cannot retain an unverified proof for $logical"
        }
        $byLogical[$logical] = $item.Proof
    }

    foreach ($logical in $VerifiedDigests.Keys) {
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
    Write-ChaimirAttestationProjection -Document $Document -Env $attestationEnv -Json $json
}

Invoke-ChaimirImageMetadataWrite -RepoRoot $RepoRoot -Operation {
    $deployEnv = Read-ChaimirProjectionDocument -Path (Join-Path $RepoRoot "deploy\config\chaimir.env")
    $deployProof = Read-ChaimirAttestationEnv -Document $deployEnv
    $fragments = Read-ChaimirDigestFragments -Directory $FragmentsPath -Registry $deployProof.Registry
    $catalog = Get-ChaimirImageCatalog -ImagesRoot (Join-Path $RepoRoot "images")
    foreach ($image in $fragments.Keys) {
        if (-not $catalog.ContainsKey($image)) {
            throw "digest 片段引用未登记镜像: $image"
        }
        if (-not $catalog[$image].Deployable) {
            throw "digest 片段不能晋升 manifest 已阻断的镜像: $image"
        }
    }

    $current = Read-ChaimirDigestLock -Path $lockPath -Required
    $merged = $current.Clone()
    # 正式锁只保留当前 catalog 中仍允许部署的镜像,避免旧 manifest 状态与部署引用并存。
    foreach ($image in @($merged.Keys)) {
        if (-not $catalog.ContainsKey($image) -or -not $catalog[$image].Deployable) {
            $merged.Remove($image)
        }
    }
    foreach ($image in $fragments.Keys) {
        $merged[$image] = $fragments[$image]
    }
    if ($SourceCommit) {
        Assert-HostedPromotionSource -Catalog $catalog -Fragments $fragments -Current $current -Proposed $merged
    }
    foreach ($image in $merged.Keys) {
        $upstream = $catalog[$image].Upstream
        if ($upstream -and $merged[$image] -cne $upstream.Digest) {
            throw "晋升后的 digest 锁与 manifest.upstream.digest 不一致: $image"
        }
    }

    $kustomizations = @(
        (Read-ChaimirProjectionDocument -Path (Join-Path $RepoRoot "deploy\base\kustomization.yaml"))
        (Read-ChaimirProjectionDocument -Path (Join-Path $RepoRoot "deploy\components\middleware\kustomization.yaml"))
    )
    $backendExample = Read-ChaimirProjectionDocument -Path (Join-Path $RepoRoot "backend\.env.example")
    $backendEnvPath = Join-Path $RepoRoot "backend\.env"
    $documents = $kustomizations + @($backendExample, $deployEnv)
    if (Test-Path -LiteralPath $backendEnvPath) {
        $backendEnv = Read-ChaimirProjectionDocument -Path $backendEnvPath
        $backendProof = Read-ChaimirAttestationEnv -Document $backendEnv -ExpectedRegistry $deployProof.Registry
        $documents += $backendEnv
    } else {
        $backendEnv = $null
    }

    foreach ($document in $kustomizations) {
        Update-KustomizeDigests -Document $document -Digests $merged
    }
    foreach ($document in @($backendExample, $deployEnv)) {
        Update-SimAdapterDigests -Document $document -Digests $merged
    }
    Update-ImageAttestations -Document $deployEnv -AttestationEnv $deployProof -Digests $merged -VerifiedDigests $fragments
    if ($null -ne $backendEnv) {
        Update-ImageAttestations -Document $backendEnv -AttestationEnv $backendProof -Digests $merged -VerifiedDigests $fragments
    }

    Write-ChaimirDigestLock -Path $lockPath -Items $merged
    foreach ($document in $documents) {
        Write-ChaimirProjectionDocument -Document $document
    }

    Write-Host "Promoted $($fragments.Count) verified image digests; authoritative lock contains $($merged.Count) entries."
}
