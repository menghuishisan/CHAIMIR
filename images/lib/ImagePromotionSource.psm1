Import-Module (Join-Path $PSScriptRoot 'ImageMetadata.psm1')

function Get-ChaimirImagePromotionBranch { 'automation/image-metadata' }

function Read-PromotionGitValue {
    param([string]$RepoRoot, [string[]]$Arguments)
    $result = Invoke-ChaimirProcess -FilePath 'git' -Arguments $Arguments -WorkingDirectory $RepoRoot -TimeoutSeconds 30
    if ($result.Code -ne 0) {
        throw "无法核对晋升提交 ($($Arguments -join ' ')): $($result.Text)"
    }
    return $result.Stdout
}

function Assert-PromotionBuildFile {
    param([string]$RepoRoot, [string]$Commit, [string]$Path, [string]$SourcePath)
    $sourceBlob = (Read-PromotionGitValue -RepoRoot $RepoRoot -Arguments @('rev-parse', '--verify', "${Commit}:$SourcePath")).Trim()
    $targetBlob = (Read-PromotionGitValue -RepoRoot $RepoRoot -Arguments @('hash-object', '--no-filters', '--', $Path)).Trim()
    if ($sourceBlob -cne $targetBlob) {
        throw "构建定义与晋升依据 $Commit 不一致: $SourcePath；请从更新后的 main 重新发布。"
    }
}

function Read-PromotionLock {
    param([string]$RepoRoot, [string]$Commit)
    $revision = "${Commit}:$((Get-ChaimirImagePromotionPaths).DigestLock)"
    Read-ChaimirDigestLock -Path $revision -Lines ((Read-PromotionGitValue -RepoRoot $RepoRoot -Arguments @('show', $revision)) -split '\r?\n')
}

function Assert-PromotionCandidates {
    param([string]$RepoRoot, [hashtable]$Catalog, [string[]]$Images, [string]$Commit, [hashtable]$BuildDigests, [hashtable]$Proposed)

    $manifests = @{}
    foreach ($image in $Images) {
        $entry = $Catalog[$image]
        if (-not $entry -or -not $entry.Deployable) { throw "Image $image is not a deployable promotion candidate" }
        if (-not $entry.Upstream) { $manifests[$image] = $entry.Manifest }
    }
    $changes = Get-ChaimirImageInputChanges -RepoRoot $RepoRoot -FromCommit $Commit -Manifests $manifests
    foreach ($image in $Images) {
        $entry = $Catalog[$image]
        if ($entry.Upstream) {
            Assert-PromotionBuildFile -RepoRoot $RepoRoot -Commit $Commit -Path $entry.Manifest -SourcePath "images/$image/manifest.yaml"
            continue
        }
        if ($changes.ContainsKey($image)) { throw "镜像 $image 的构建输入与晋升依据 $Commit 不一致: $($changes[$image])；请从更新后的 main 重新发布。" }
        $paths = Resolve-ChaimirImageBuildPaths -RepoRoot $RepoRoot -ManifestPath $entry.Manifest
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

function Assert-ChaimirHostedPromotionSource {
    param([string]$RepoRoot, [hashtable]$Catalog, [hashtable]$Fragments, [hashtable]$Current, [hashtable]$Proposed,
          [string]$SourceCommit, [string]$TargetCommit, [string]$PendingCommit)

    $source = Read-PromotionLock -RepoRoot $RepoRoot -Commit $SourceCommit
    $target = Read-PromotionLock -RepoRoot $RepoRoot -Commit $TargetCommit
    $pending = if ($PendingCommit) { Read-PromotionLock -RepoRoot $RepoRoot -Commit $PendingCommit }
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
    Assert-PromotionCandidates -RepoRoot $RepoRoot -Catalog $Catalog -Images @($Fragments.Keys) -Commit $SourceCommit -BuildDigests $source -Proposed $Proposed
    if ($retained.Count) {
        Assert-PromotionCandidates -RepoRoot $RepoRoot -Catalog $Catalog -Images $retained -Commit $PendingCommit -BuildDigests $pending -Proposed $Proposed
    }
}

function Assert-ChaimirImagePromotionMerge {
    [CmdletBinding()]
    param(
        [string]$RepoRoot,
        [ValidateSet('pull_request', 'merge_group')][string]$EventName,
        [string]$EventFile,
        [ValidatePattern('\A(?-i:[0-9a-f]{40})\z')][string]$HeadCommit
    )
    $ErrorActionPreference = 'Stop'
    $event = Get-Content -LiteralPath $EventFile -Raw | ConvertFrom-Json
    $checkout = (Read-PromotionGitValue -RepoRoot $RepoRoot -Arguments @('rev-parse', 'HEAD')).Trim()
    if ($checkout -cne $HeadCommit) { throw 'Checked-out commit differs from the merge candidate' }
    if ($EventName -eq 'pull_request') {
        # The event base may move independently of the synthetic merge ref; use its actual parents.
        $parents = (Read-PromotionGitValue -RepoRoot $RepoRoot -Arguments @('show', '-s', '--format=%P', $checkout)).Trim() -split ' '
        if ($parents.Count -ne 2 -or $parents[1] -cne $event.pull_request.head.sha) {
            throw 'The pull request event does not match the checked-out merge commit'
        }
        $target = $parents[0]
    } else {
        $target = [string]$event.merge_group.base_sha
        if ($target -cnotmatch '\A[0-9a-f]{40}\z' -or $event.merge_group.head_sha -cne $checkout) {
            throw 'The merge group event does not match the checked-out merge commit'
        }
        $null = Read-PromotionGitValue -RepoRoot $RepoRoot -Arguments @('merge-base', '--is-ancestor', $target, $checkout)
    }

    $paths = Get-ChaimirImagePromotionPaths
    $proposed = Read-ChaimirDigestLock -Path (Join-Path $RepoRoot $paths.DigestLock) -Required
    $current = Read-PromotionLock -RepoRoot $RepoRoot -Commit $target
    $changed = @($proposed.Keys | Sort-Object | Where-Object { $proposed[$_] -cne $current[$_] })
    if (-not $changed.Count) { return }

    $branch = Get-ChaimirImagePromotionBranch
    $trusted = (Read-PromotionGitValue -RepoRoot $RepoRoot -Arguments @('rev-parse', '--verify', "refs/remotes/origin/${branch}^{commit}")).Trim()
    if ($EventName -eq 'pull_request' -and ($trusted -cne $event.pull_request.head.sha -or
        -not $event.pull_request.head.repo.id -or $event.pull_request.head.repo.id -ne $event.pull_request.base.repo.id)) {
        throw "Image digest changes must come from the same-repository promotion head: $($changed -join ', ')"
    }
    $ancestor = (Read-PromotionGitValue -RepoRoot $RepoRoot -Arguments @('merge-base', $target, $trusted)).Trim()
    $original = Read-PromotionLock -RepoRoot $RepoRoot -Commit $ancestor
    $candidates = Read-PromotionLock -RepoRoot $RepoRoot -Commit $trusted
    foreach ($image in $changed) {
        if ($proposed[$image] -cne $candidates[$image] -or $current[$image] -cne $original[$image]) {
            throw "Image $image does not match an outstanding promotion candidate; rebuild from current main"
        }
    }
    $configRevision = "${trusted}:$($paths.DeployEnv)"
    $configLines = (Read-PromotionGitValue -RepoRoot $RepoRoot -Arguments @('show', $configRevision)) -split '\r?\n'
    $proof = Read-ChaimirAttestationEnv -Document @{ Path = $configRevision; Lines = $configLines }
    $null = Read-ChaimirAttestationEnv -Document (Read-ChaimirProjectionDocument -Path (Join-Path $RepoRoot $paths.DeployEnv)) `
        -ExpectedRegistry $proof.Registry

    $catalog = Get-ChaimirImageCatalog -ImagesRoot (Join-Path $RepoRoot 'images')
    Assert-PromotionCandidates -RepoRoot $RepoRoot -Catalog $catalog -Images $changed -Commit $trusted -BuildDigests $candidates -Proposed $proposed
}

Export-ModuleMember -Function Get-ChaimirImagePromotionBranch, Assert-ChaimirHostedPromotionSource, Assert-ChaimirImagePromotionMerge
