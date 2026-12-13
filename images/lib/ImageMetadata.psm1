# ImageMetadata 提供镜像 manifest 与 digest 锁的共享读取、校验和写入能力。
Set-StrictMode -Version Latest
$registryHost = '[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?(?::[0-9]+)?'
$logicalImage = '(?<Image>[a-z0-9-]+/[a-z0-9-]+)'
$imageDigest = '(?<Digest>sha256:[0-9a-f]{64})'
$script:RegistryHostPattern = "\A$registryHost\z"
$script:LogicalImagePattern = "\A$logicalImage\z"
$script:ImageReferencePattern = "\A(?<Registry>$registryHost)/$logicalImage@$imageDigest\z"
$script:DigestLockEntryPattern = "\A$logicalImage $imageDigest\z"

# Get-ChaimirYamlValue 从简单 YAML 行集合读取指定键值。
function Get-ChaimirYamlValue {
    param(
        [string[]]$Lines,
        [string]$Key
    )
    foreach ($line in $Lines) {
        if ($line -match "^\s*$([regex]::Escape($Key)):\s*(.+?)\s*$") {
            return $Matches[1].Trim().Trim('"').Trim("'")
        }
    }
    return $null
}

# Get-ChaimirTopLevelYamlValue 只读取 YAML 顶层键值。
function Get-ChaimirTopLevelYamlValue {
    param(
        [string[]]$Lines,
        [string]$Key
    )
    foreach ($line in $Lines) {
        if ($line -match "^$([regex]::Escape($Key)):\s*(.+?)\s*$") {
            return $Matches[1].Trim().Trim('"').Trim("'")
        }
    }
    return $null
}

# Get-ChaimirYamlBlock 读取指定 YAML 顶层块的原始行。
function Get-ChaimirYamlBlock {
    param(
        [string]$Path,
        [string]$BlockName
    )
    $lines = Get-Content -LiteralPath $Path
    $block = [System.Collections.Generic.List[string]]::new()
    $inside = $false
    foreach ($line in $lines) {
        if ($line -match "^$([regex]::Escape($BlockName)):\s*$") {
            $inside = $true
            continue
        }
        if ($inside -and $line -match "^[A-Za-z_][A-Za-z0-9_]*:\s*") {
            break
        }
        if ($inside) {
            $block.Add($line)
        }
    }
    return ,$block.ToArray()
}

# Get-ChaimirImageSourceType 读取 manifest 的 source.type。
function Get-ChaimirImageSourceType {
    param([string]$Path)
    $source = Get-ChaimirYamlBlock -Path $Path -BlockName "source"
    return Get-ChaimirYamlValue -Lines $source -Key "type"
}

function Read-ChaimirImageSupplyChain {
    param([Parameter(Mandatory = $true)][string]$ManifestPath)

    $files = [System.Collections.Generic.List[string]]::new()
    $fields = @{}
    $seenBlock = $inside = $false
    $insideFiles = $false
    foreach ($line in (Get-Content -LiteralPath $ManifestPath -Encoding UTF8 -ErrorAction Stop)) {
        if ($line -match '^\s*(?:#.*)?$') { continue }
        if ($line -cmatch '^(?:supply_chain|"supply_chain"|''supply_chain'')[ \t]*:') {
            if ($seenBlock -or $line -cnotmatch '^supply_chain:[ \t]*$') {
                throw "${ManifestPath}: expected exactly one plain supply_chain block"
            }
            $seenBlock = $inside = $true
            continue
        }
        if ($line -match '^\S') { $inside = $false }
        if (-not $inside) { continue }

        if ($line -cmatch '^  ([a-z_]+):(.*)$') {
            $key = $Matches[1]
            $value = $Matches[2].Trim()
            if ($fields.ContainsKey($key)) { throw "${ManifestPath}: duplicate supply_chain field $key" }
            $fields[$key] = $value
            $insideFiles = $key -ceq 'trivy_skip_files'
            if ($insideFiles -and $value) { throw "${ManifestPath}: trivy_skip_files must be a block list" }
            if ($key -ceq 'trivy_skip_reason' -and (
                $value -cnotmatch '^(?:"[^"\\]+"|''[^''\\]+'')$' -or
                [string]::IsNullOrWhiteSpace($value.Substring(1, $value.Length - 2))
            )) {
                throw "${ManifestPath}: trivy_skip_reason must be one nonempty quoted line without escapes"
            }
            continue
        }
        if (-not $insideFiles) { throw "${ManifestPath}: expected a plain supply_chain field" }
        if ($line -cnotmatch '^    - ((?:/[A-Za-z0-9._+@-]+)+)\s*$') {
            throw "${ManifestPath}: trivy_skip_files requires literal absolute file paths"
        }
        $file = $Matches[1]
        if ($file -match '/\.\.?(?:/|$)' -or $files.Contains($file)) {
            throw "${ManifestPath}: invalid or duplicate Trivy file exception: $file"
        }
        $files.Add($file)
    }
    if (-not $seenBlock) { throw "${ManifestPath}: missing supply_chain block" }
    $hasReason = $fields.ContainsKey('trivy_skip_reason')
    if (($fields.ContainsKey('trivy_skip_files') -or $hasReason) -and (-not $hasReason -or $files.Count -eq 0)) {
        throw "${ManifestPath}: trivy_skip_files and trivy_skip_reason must both be present and nonempty"
    }
    $deployable = ([string]$fields['deployable']).Trim('"').Trim("'") -ne 'false'
    $blockReason = ([string]$fields['block_reason']).Trim('"').Trim("'")
    if (-not $deployable -and [string]::IsNullOrWhiteSpace($blockReason)) {
        throw "${ManifestPath}: supply_chain.deployable=false requires block_reason"
    }
    $preloadInventory = ''
    if ($fields.ContainsKey('preload_inventory')) {
        $preloadInventory = [string]$fields['preload_inventory']
        if ($preloadInventory -cnotmatch '\A(?:/[A-Za-z0-9._+-]+)+\z' -or $preloadInventory -match '/\.\.?(?:/|$)') {
            throw "${ManifestPath}: preload_inventory requires a literal absolute file path"
        }
    }
    return [pscustomobject]@{
        Deployable     = $deployable
        BlockReason    = $blockReason
        PullByDigest   = ([string]$fields['pull_by_digest']).Trim('"').Trim("'") -eq 'true'
        TrivySkipFiles = $files.ToArray()
        PreloadInventory = $preloadInventory
    }
}

function Export-ChaimirImagePreloads {
    param(
        [Parameter(Mandatory = $true)][string]$Image,
        [Parameter(Mandatory = $true)][string]$Inventory,
        [Parameter(Mandatory = $true)][string]$Directory,
        [hashtable]$Environment = @{}
    )
    if ($Inventory -cnotmatch '\A(?:/[A-Za-z0-9._+-]+)+\z' -or $Inventory -match '/\.\.?(?:/|$)') {
        throw '预载镜像清单必须是镜内绝对路径'
    }
    $directoryPath = [IO.Path]::GetFullPath($Directory)
    if (Test-Path -LiteralPath $directoryPath) { throw "预载导出目录必须是新路径: $directoryPath" }
    [void][IO.Directory]::CreateDirectory($directoryPath)
    $name = 'chaimir-image-preloads-' + [guid]::NewGuid().ToString('N')
    $exportFailure = $null
    try {
        $result = Invoke-ChaimirDocker -Arguments @(
            'run', '--name', $name, '--label', 'chaimir.io/purpose=image-preload-export',
            '--network', 'none', '--cap-drop', 'ALL', '--security-opt', 'no-new-privileges=true',
            '--entrypoint', '/bin/sh', $Image, '-ec',
            'mkdir /output && exec /kind/bin/export-preloads "$1" /output', 'export-preloads', $Inventory
        ) -TimeoutSeconds 600 -Environment $Environment
        if ($result.Code -ne 0) { throw "预载镜像导出失败: $($result.Text)" }
        $copy = Invoke-ChaimirDocker -Arguments @('cp', ($name + ':/output/.'), $directoryPath) -TimeoutSeconds 600 -Environment $Environment
        if ($copy.Code -ne 0) { throw "预载镜像取回失败: $($copy.Text)" }
    } catch {
        $exportFailure = $_.Exception
    } finally {
        $cleanup = Invoke-ChaimirDocker -Arguments @('rm', '--force', '--volumes', $name) -TimeoutSeconds 60 -Environment $Environment
        if ($cleanup.Code -ne 0 -and $cleanup.Text -notmatch 'No such container') {
            if ($exportFailure) { throw "$($exportFailure.Message); 预载导出容器清理失败: $($cleanup.Text)" }
            throw "预载导出容器清理失败: $($cleanup.Text)"
        }
    }
    if ($exportFailure) { throw $exportFailure }
    $inventoryPath = Join-Path $directoryPath 'preload-images.lock'
    $inventoryFile = [IO.FileInfo]::new($inventoryPath)
    if (-not $inventoryFile.Exists -or $inventoryFile.Length -eq 0 -or ($inventoryFile.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
        throw '预载导出缺少本次非空镜像清单'
    }
    $seen = @{}
    $index = 0
    $archives = @(foreach ($line in [IO.File]::ReadAllLines($inventoryPath)) {
        if ($line -cnotmatch '\A([a-z0-9][a-z0-9./:_-]+) (sha256:[0-9a-f]{64})\z' -or $seen.ContainsKey($Matches[1])) {
            throw "无效或重复的预载镜像: $line"
        }
        $reference, $digest = $Matches[1], $Matches[2]
        $seen[$reference] = $true
        $index++
        $archive = [IO.FileInfo]::new((Join-Path $directoryPath "$index.tar"))
        if (-not $archive.Exists -or $archive.Length -eq 0 -or ($archive.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
            throw "预载镜像缺少本次非空 OCI: $reference"
        }
        [pscustomobject]@{ Reference = $reference; Digest = $digest; Archive = $archive.FullName }
    })
    if (-not $archives.Count -or @(Get-ChildItem -LiteralPath $directoryPath).Count -ne ($archives.Count + 1)) {
        throw '预载镜像导出闭包为空或包含未登记文件'
    }
    return $archives
}

function Read-ChaimirPinnedUpstream {
    param([string]$ManifestPath, [string[]]$Lines)

    $fields = @{}
    $seen = $inside = $false
    foreach ($line in $Lines) {
        if ($line -cmatch '^(?:upstream|"upstream"|''upstream'')[ \t]*:') {
            if ($seen -or $line -cnotmatch '^upstream:[ \t]*$') {
                throw "${ManifestPath}: expected exactly one plain upstream block"
            }
            $seen = $inside = $true
            continue
        }
        if ($line -match '^[^\s#]') { $inside = $false }
        if (-not $inside -or $line -cnotmatch '^  (registry|image|digest):[ \t]*(.*)$') { continue }
        $key = $Matches[1]
        $value = $Matches[2].Trim()
        if ($fields.ContainsKey($key)) { throw "${ManifestPath}: duplicate upstream.$key" }
        if ($value -cmatch '^(?:"([^"\\]+)"|''([^''\\]+)'')$') {
            $value = if ($Matches[1]) { $Matches[1] } else { $Matches[2] }
        }
        $fields[$key] = $value
    }
    $registry = $fields['registry']
    $image = $fields['image']
    $digest = $fields['digest']
    $pathPart = '[a-z0-9]+(?:(?:\.|_{1,2}|-+)[a-z0-9]+)*'
    $hostLabel = '[a-z0-9](?:[a-z0-9-]*[a-z0-9])?'
    if ($registry -cnotmatch "\A$hostLabel(?:\.$hostLabel)*(?::[0-9]+)?\z" -or
        ($registry -cne 'localhost' -and $registry -notmatch '[.:]') -or
        $image -cnotmatch "\A$pathPart(?:/$pathPart)*\z" -or $digest -cnotmatch '\Asha256:[0-9a-f]{64}\z') {
        throw "${ManifestPath}: upstream requires direct registry, untagged image and lowercase sha256 digest"
    }
    return [pscustomobject]@{
        Digest    = $digest
        Reference = "$registry/$image@$digest"
    }
}

# Get-ChaimirImageCatalog 读取全部 manifest,统一返回逻辑名、来源类型与部署准入状态。
function Get-ChaimirImageCatalog {
    param([string]$ImagesRoot)
    if (-not (Test-Path -LiteralPath $ImagesRoot)) {
        throw "镜像目录不存在: $ImagesRoot"
    }
    $catalog = @{}
    foreach ($manifest in Get-ChildItem -LiteralPath $ImagesRoot -Recurse -File -Filter "manifest.yaml") {
        $lines = Get-Content -LiteralPath $manifest.FullName
        $image = Get-ChaimirTopLevelYamlValue -Lines $lines -Key "image"
        if ([string]::IsNullOrWhiteSpace($image)) {
            throw "manifest 缺少顶层 image: $($manifest.FullName)"
        }
        if ($catalog.ContainsKey($image)) {
            throw "逻辑镜像名重复: $image"
        }
        $sourceType = Get-ChaimirImageSourceType -Path $manifest.FullName
        if ($sourceType -notin @("platform-built", "thin-wrapper", "build-base", "upstream-pinned")) {
            throw "$($manifest.FullName): source.type 非法或缺失"
        }
        $supplyChain = Read-ChaimirImageSupplyChain -ManifestPath $manifest.FullName
        $upstream = if ($sourceType -eq 'upstream-pinned') {
            Read-ChaimirPinnedUpstream -ManifestPath $manifest.FullName -Lines $lines
        }
        $catalog[$image] = [pscustomobject]@{
            Image          = $image
            Manifest       = $manifest.FullName
            SourceType     = $sourceType
            Deployable     = $supplyChain.Deployable
            BlockReason    = $supplyChain.BlockReason
            PullByDigest   = $supplyChain.PullByDigest
            TrivySkipFiles = $supplyChain.TrivySkipFiles
            PreloadInventory = $supplyChain.PreloadInventory
            Upstream       = $upstream
        }
    }
    return $catalog
}

function Get-ChaimirImagePromotionPaths {
    [ordered]@{
        DigestLock = 'images/image-digests.lock'
        Kustomizations = @('deploy/base/kustomization.yaml', 'deploy/components/middleware/kustomization.yaml')
        BackendExample = 'backend/.env.example'
        DeployEnv = 'deploy/config/chaimir.env'
    }
}

function Invoke-ChaimirImageMetadataWrite {
    param([string]$RepoRoot, [scriptblock]$Operation)
    $ErrorActionPreference = 'Stop'

    $directory = [IO.Directory]::CreateDirectory((Join-Path $RepoRoot '.tmp'))
    $path = Join-Path $directory.FullName 'image-metadata.write.lock'
    try {
        $lease = [IO.File]::Open($path, [IO.FileMode]::OpenOrCreate, [IO.FileAccess]::ReadWrite, [IO.FileShare]::None)
    } catch [IO.IOException] {
        throw [IO.IOException]::new("Cannot acquire image metadata write lease: $path. Wait for the active write to finish before retrying.", $_.Exception)
    }
    # Keep the lock file: removing it could let Unix writers lock different inodes.
    try {
        & $Operation
    } catch {
        # Preserve a terminating failure across the module's scriptblock boundary.
        throw
    } finally {
        $lease.Dispose()
    }
}

# 先在内存完成投影，写回时保留 UTF-8 BOM、换行和末尾换行约定。
function Read-ChaimirProjectionDocument {
    param([string]$Path)
    $ErrorActionPreference = 'Stop'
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

function Write-ChaimirProjectionDocument {
    param($Document)
    $ErrorActionPreference = 'Stop'
    $contents = [string]::Join($Document.Newline, $Document.Lines)
    if ($Document.HasTrailingNewline) {
        $contents += $Document.Newline
    }
    [System.IO.File]::WriteAllText($Document.Path, $contents, $Document.Encoding)
}

function Read-ChaimirAttestationEnv {
    param($Document, [switch]$AllowMissingProof, [string]$ExpectedRegistry)
    $entries = @{}
    for ($i = 0; $i -lt $Document.Lines.Count; $i++) {
        if ($Document.Lines[$i] -notmatch '^\s*(?<Key>IMAGE_REGISTRY|PLATFORM_IMAGE_ATTESTATIONS_JSON)\s*=(?<Value>.*)$') {
            continue
        }
        $key = $Matches.Key
        if ($key -cnotin @('IMAGE_REGISTRY', 'PLATFORM_IMAGE_ATTESTATIONS_JSON') -or $entries.ContainsKey($key)) {
            throw "$($Document.Path): noncanonical or duplicate key $key"
        }
        $entries[$key] = @{ Index = $i; Value = $Matches.Value }
    }
    $registry = ([string]$entries['IMAGE_REGISTRY'].Value).Trim()
    if ($registry -cnotmatch $script:RegistryHostPattern) {
        throw "$($Document.Path): IMAGE_REGISTRY must be a canonical registry host or host:port"
    }
    if ($ExpectedRegistry -and $registry -cne $ExpectedRegistry) {
        throw "$($Document.Path): IMAGE_REGISTRY does not match the verified registry $ExpectedRegistry"
    }
    $proof = $entries['PLATFORM_IMAGE_ATTESTATIONS_JSON']
    if ($null -eq $proof -and -not $AllowMissingProof) {
        throw "$($Document.Path): missing PLATFORM_IMAGE_ATTESTATIONS_JSON"
    }
    return @{ Registry = $registry; Proof = $proof }
}

function Write-ChaimirAttestationProjection {
    param($Document, $Env, [string]$Json)
    $line = "PLATFORM_IMAGE_ATTESTATIONS_JSON=$Json"
    if ($null -eq $Env.Proof) {
        $Document.Lines.Add($line)
    } else {
        $Document.Lines[$Env.Proof.Index] = $line
    }
}

function Read-ChaimirPlatformAttestations {
    param([string]$Json, [string]$Registry, [string]$Source)
    # Windows PowerShell returns the array intact; pwsh requires -NoEnumerate.
    if ($PSVersionTable.PSEdition -eq 'Desktop') {
        $records = ConvertFrom-Json -InputObject $Json
    } else {
        $records = ConvertFrom-Json -InputObject $Json -NoEnumerate
    }
    if ($records -isnot [array]) {
        throw "$Source must be a JSON array"
    }
    $index = @{}
    $fields = 'image_url', 'digest', 'cosign_verified', 'trivy_status'
    foreach ($proof in $records) {
        if ($proof -isnot [pscustomobject] -or $proof.image_url -isnot [string] -or
            $proof.image_url -cnotmatch $script:ImageReferencePattern -or $Matches.Registry -cne $Registry) {
            throw "$Source contains an invalid image reference for registry $Registry"
        }
        $logical = $Matches.Image
        $digest = $Matches.Digest
        if ($index.ContainsKey($logical)) {
            throw "$Source contains duplicate proofs for $logical"
        }
        $names = @($proof.PSObject.Properties.Name)
        if ($names.Count -ne $fields.Count -or ($names | Where-Object { $_ -cnotin $fields })) {
            throw "$Source contains invalid proof fields for $logical"
        }
        $index[$logical] = [pscustomobject]@{
            Digest = $digest
            Passed = ($proof.digest -is [string] -and $proof.digest -ceq $digest -and
                $proof.cosign_verified -is [bool] -and $proof.cosign_verified -and
                $proof.trivy_status -is [string] -and $proof.trivy_status -ieq 'passed')
            Proof = $proof
        }
    }
    return $index
}

# Read-ChaimirEnvFile 严格读取项目 KEY=VALUE 配置,拒绝非法行、重复键和必填空值。
function Read-ChaimirEnvFile {
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [string[]]$RequiredKeys = @()
    )
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) {
        throw "缺少项目配置文件: $Path"
    }
    $values = @{}
    $lineNumber = 0
    foreach ($line in Get-Content -LiteralPath $Path) {
        $lineNumber++
        $trimmed = ([string]$line).Trim()
        if ($trimmed.Length -eq 0 -or $trimmed.StartsWith("#")) {
            continue
        }
        if ($trimmed -notmatch '^([A-Za-z_][A-Za-z0-9_]*)=(.*)$') {
            throw "项目配置包含非法行: ${Path}:$lineNumber"
        }
        $name = $Matches[1]
        $value = $Matches[2]
        if ($values.ContainsKey($name)) {
            throw ("项目配置包含重复键: {0}:{1}:{2}" -f $Path, $lineNumber, $name)
        }
        $values[$name] = $value
    }
    foreach ($name in $RequiredKeys) {
        if (-not $values.ContainsKey($name) -or [string]::IsNullOrWhiteSpace([string]$values[$name])) {
            throw "项目配置缺少必填值: $name"
        }
    }
    return $values
}

function Assert-ChaimirTrivySbom {
    param([string]$Path, [string]$ConfigDigest)
    $bom = [IO.File]::ReadAllText($Path) | ConvertFrom-Json
    $ids = @($bom.metadata.component.properties | Where-Object { $_.name -ceq 'aquasecurity:trivy:ImageID' })
    if ($bom.bomFormat -cne 'CycloneDX' -or $bom.components -isnot [array] -or $bom.components.Count -eq 0 -or
        $ids.Count -ne 1 -or $ids[0].value -cne $ConfigDigest) {
        throw "Invalid CycloneDX SBOM or mismatched image config: $Path"
    }
}

function Get-ChaimirTrivyPolicyFailure {
    param([string]$Path, [string]$Image, [string]$ConfigDigest)
    $report = [IO.File]::ReadAllText($Path) | ConvertFrom-Json
    if ($ConfigDigest -cnotmatch '\Asha256:[0-9a-f]{64}\z' -or $report.Metadata.ImageID -cne $ConfigDigest) {
        throw "Trivy image config mismatch for ${Image}: $Path"
    }
    if ($report.Results -isnot [array] -or $report.Results.Count -eq 0) {
        throw "Invalid Trivy report for ${Image}: $Path"
    }
    $high = $critical = $secrets = 0
    foreach ($result in $report.Results) {
        if ($null -eq $result -or [string]::IsNullOrWhiteSpace($result.Target)) {
            throw "Invalid Trivy result for ${Image}: $Path"
        }
        if ($result.PSObject.Properties['Vulnerabilities']) {
            foreach ($finding in $result.Vulnerabilities) {
                if ($finding.Severity -eq 'HIGH') { $high++ }
                if ($finding.Severity -eq 'CRITICAL') { $critical++ }
            }
        }
        if ($result.PSObject.Properties['Secrets']) {
            foreach ($finding in $result.Secrets) { if ($null -ne $finding) { $secrets++ } }
        }
    }
    if ($high -or $critical -or $secrets) {
        return "Trivy rejected image=$Image HIGH=$high CRITICAL=$critical SECRETS=$secrets report=$Path"
    }
}

function Read-ChaimirTrivyLock {
    param([Parameter(Mandatory = $true)][string]$RepoRoot)

    return Read-ChaimirToolImageLock -Path (Join-Path $RepoRoot 'deploy/ci/trivy.env') -Keys @(
        'SUPPLY_CHAIN_TRIVY_IMAGE', 'SUPPLY_CHAIN_TRIVY_DB_REPOSITORY', 'SUPPLY_CHAIN_TRIVY_JAVA_DB_REPOSITORY'
    )
}

function Read-ChaimirDeploymentToolLock {
    param([Parameter(Mandatory = $true)][string]$RepoRoot)

    return Read-ChaimirToolImageLock -Path (Join-Path $RepoRoot 'deploy/config/supply-chain-tools.env') -Keys @(
        'SUPPLY_CHAIN_COSIGN_IMAGE', 'SUPPLY_CHAIN_HELM_IMAGE', 'SUPPLY_CHAIN_SKOPEO_IMAGE'
    )
}

function Read-ChaimirComposeToolLocks {
    param([Parameter(Mandatory = $true)][string]$RepoRoot)

    return (Read-ChaimirDeploymentToolLock -RepoRoot $RepoRoot) + (Read-ChaimirTrivyLock -RepoRoot $RepoRoot)
}

function Read-ChaimirToolImageLock {
    param([string]$Path, [string[]]$Keys)

    $lock = Read-ChaimirEnvFile -Path $Path -RequiredKeys $Keys
    if ($lock.Count -ne $keys.Count) { throw "Unexpected keys in $path" }
    foreach ($key in $keys) {
        if ($lock.Keys -cnotcontains $key) { throw "${path}: expected exact key $key" }
        if ($lock[$key] -cnotmatch '^[a-z0-9._/-]+(?::[0-9]+/[a-z0-9._/-]+)?@sha256:[0-9a-f]{64}$') {
            throw "${path}: $key must be an immutable image@sha256 reference"
        }
    }
    return $lock
}

# Get-ChaimirCanonicalRegistry 校验镜像、供应链端点和 Harbor 外部 URL 为同一 HTTPS 入口。
function Get-ChaimirCanonicalRegistry {
    param([Parameter(Mandatory = $true)][hashtable]$Config)

    foreach ($name in @("SUPPLY_CHAIN_REGISTRY", "SUPPLY_CHAIN_REGISTRY_ENDPOINT", "SUPPLY_CHAIN_HARBOR_EXTERNAL_URL", "IMAGE_REGISTRY")) {
        if (-not $Config.ContainsKey($name) -or [string]::IsNullOrWhiteSpace([string]$Config[$name])) {
            throw "统一配置缺少 $name"
        }
    }
    $registry = ([string]$Config["SUPPLY_CHAIN_REGISTRY"]).TrimEnd("/").ToLowerInvariant()
    $endpoint = ([string]$Config["SUPPLY_CHAIN_REGISTRY_ENDPOINT"]).TrimEnd("/").ToLowerInvariant()
    $imageRegistry = ([string]$Config["IMAGE_REGISTRY"]).TrimEnd("/").ToLowerInvariant()
    if ($registry -notmatch '^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$' -or
        $endpoint -notmatch '^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$' -or
        $imageRegistry -notmatch '^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$') {
        throw "统一 Registry 必须是无协议、无端口的 DNS 主机名"
    }
    $externalUrl = [Uri]([string]$Config["SUPPLY_CHAIN_HARBOR_EXTERNAL_URL"])
    if ($externalUrl.Scheme -ne "https" -or -not $externalUrl.IsDefaultPort -or
        $externalUrl.AbsolutePath -ne "/" -or $externalUrl.Query.Length -ne 0 -or $externalUrl.Fragment.Length -ne 0) {
        throw "SUPPLY_CHAIN_HARBOR_EXTERNAL_URL 必须是标准 HTTPS 443 根地址"
    }
    $externalHost = $externalUrl.Host.TrimEnd(".").ToLowerInvariant()
    if ($registry -ne $endpoint -or $registry -ne $imageRegistry -or $registry -ne $externalHost) {
        throw "镜像 Registry、供应链端点、Harbor 外部 URL 必须统一为同一主机"
    }
    return $registry
}

# ConvertTo-ChaimirProcessArgument 将参数安全编码为 Windows 原生进程参数。
function ConvertTo-ChaimirProcessArgument {
    param([AllowNull()][string]$Value)
    if ($null -eq $Value -or $Value.Length -eq 0) { return '""' }
    if ($Value -notmatch '[\s"]') { return $Value }
    $builder = [Text.StringBuilder]::new()
    [void]$builder.Append('"')
    $slashes = 0
    foreach ($character in $Value.ToCharArray()) {
        if ($character -eq '\') { $slashes++; continue }
        if ($character -eq '"') {
            if ($slashes -gt 0) { [void]$builder.Append(('\' * ($slashes * 2)) -join '') }
            [void]$builder.Append('\').Append('"')
            $slashes = 0
            continue
        }
        if ($slashes -gt 0) { [void]$builder.Append(('\' * $slashes) -join '') }
        [void]$builder.Append($character)
        $slashes = 0
    }
    if ($slashes -gt 0) { [void]$builder.Append(('\' * ($slashes * 2)) -join '') }
    [void]$builder.Append('"')
    return $builder.ToString()
}

# Invoke-ChaimirProcess 按退出码执行原生工具,区分正常stderr和失败,并限制等待时间。
function Invoke-ChaimirProcess {
    param(
        [Parameter(Mandatory = $true)][string]$FilePath,
        [Parameter(Mandatory = $true)][AllowEmptyString()][string[]]$Arguments,
        [int]$TimeoutSeconds = 300,
        [string]$WorkingDirectory,
        [Text.Encoding]$OutputEncoding = [Text.Encoding]::UTF8,
        [hashtable]$Environment = @{}
    )
    if ($TimeoutSeconds -lt 1 -or $TimeoutSeconds -gt 2147483) { throw "原生工具超时必须为1..2147483秒" }
    $process = [Diagnostics.Process]::new()
    $process.StartInfo = [Diagnostics.ProcessStartInfo]::new()
    $process.StartInfo.FileName = $FilePath
    if ($WorkingDirectory) { $process.StartInfo.WorkingDirectory = $WorkingDirectory }
    $process.StartInfo.Arguments = (($Arguments | ForEach-Object { ConvertTo-ChaimirProcessArgument ([string]$_) }) -join " ")
    $process.StartInfo.UseShellExecute = $false
    foreach ($key in $Environment.Keys) {
        $process.StartInfo.EnvironmentVariables[$key] = [string]$Environment[$key]
    }
    $process.StartInfo.CreateNoWindow = $true
    $process.StartInfo.RedirectStandardOutput = $true
    $process.StartInfo.RedirectStandardError = $true
    $process.StartInfo.StandardOutputEncoding = $OutputEncoding
    $process.StartInfo.StandardErrorEncoding = $OutputEncoding
    try {
        if (-not $process.Start()) { throw "原生工具启动失败: $FilePath" }
        $clock = [Diagnostics.Stopwatch]::StartNew()
        $budget = $TimeoutSeconds * 1000
        $stdoutTask = $process.StandardOutput.ReadToEndAsync()
        $stderrTask = $process.StandardError.ReadToEndAsync()
        $streams = [Threading.Tasks.Task[]]@($stdoutTask, $stderrTask)
        $processExited = $process.WaitForExit($budget)
        # 子进程可能继承输出管道；父进程退出后仍须遵守原期限。
        $remaining = [int][Math]::Max(0, $budget - $clock.ElapsedMilliseconds)
        $timedOut = -not $processExited -or -not [Threading.Tasks.Task]::WaitAll($streams, $remaining)
        if ($timedOut -and -not $process.HasExited) {
            try {
                if ([Environment]::OSVersion.Platform -eq [PlatformID]::Win32NT) {
                    $termination = [Diagnostics.ProcessStartInfo]::new()
                    $termination.FileName = 'taskkill.exe'
                    $termination.Arguments = "/PID $($process.Id) /T /F"
                    $termination.UseShellExecute = $false
                    $termination.CreateNoWindow = $true
                    $terminator = [Diagnostics.Process]::Start($termination)
                    try {
                        if (-not $terminator.WaitForExit(5000)) { throw 'taskkill未在5秒内结束' }
                        if ($terminator.ExitCode -ne 0 -and -not $process.HasExited) { throw "taskkill退出码$($terminator.ExitCode)" }
                    } finally { $terminator.Dispose() }
                } else {
                    $process.Kill($true)
                }
            } catch {
                Write-Warning ("原生工具超时后的进程树终止失败: {0}" -f $_.Exception.Message)
            }
            if (-not $process.HasExited) { $process.Kill() }
            if (-not $process.WaitForExit(5000)) { throw "超时进程未能终止: $FilePath" }
            [void][Threading.Tasks.Task]::WaitAll($streams, 5000)
        }
        $stdout = if ($stdoutTask.IsCompleted) { $stdoutTask.GetAwaiter().GetResult() } else { '' }
        $stderr = if ($stderrTask.IsCompleted) { $stderrTask.GetAwaiter().GetResult() } else { '' }
        $timeoutMessage = if ($timedOut) { "原生工具超时（${TimeoutSeconds} 秒）: $FilePath" } else { '' }
        return [pscustomobject]@{
            Code = if ($timedOut) { 124 } else { $process.ExitCode }
            Stdout = $stdout
            Stderr = $stderr
            TimedOut = $timedOut
            Text = ((@($timeoutMessage, $stdout, $stderr) | Where-Object { $_ }) -join [Environment]::NewLine).Trim()
        }
    } finally {
        $process.Dispose()
    }
}

# Invoke-ChaimirDocker 使用共享进程边界执行Docker,保持镜像脚本的统一结果契约。
function Invoke-ChaimirDocker {
    param(
        [Parameter(Mandatory = $true)][AllowEmptyString()][string[]]$Arguments,
        [int]$TimeoutSeconds = 300,
        [string]$WorkingDirectory,
        [hashtable]$Environment = @{}
    )
    $docker = if ([Environment]::OSVersion.Platform -eq [PlatformID]::Win32NT) { 'docker.exe' } else { 'docker' }
    return Invoke-ChaimirProcess -FilePath $docker -Arguments $Arguments -TimeoutSeconds $TimeoutSeconds `
        -WorkingDirectory $WorkingDirectory -Environment $Environment
}

function Read-ChaimirImageBuild {
    param([string]$ManifestPath)
    $build = @{ sources = [ordered]@{} }
    $fields = @{}
    $seen = $inside = $inSources = $false
    $part = '[a-z0-9]+(?:(?:\.|_{1,2}|-+)[a-z0-9]+)*'
    $external = "\A(?:$registryHost/)?$part(?:/$part)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?@$imageDigest\z"
    foreach ($line in (Get-Content -LiteralPath $ManifestPath -Encoding UTF8 -ErrorAction Stop)) {
        if ($line -match '^\s*(?:#.*)?$') { continue }
        if ($line -cmatch '^(?:build|"build"|''build'')[ \t]*:') {
            if ($seen -or $line -cnotmatch '^build:[ \t]*$') { throw "${ManifestPath}: duplicate or invalid build block" }
            $seen = $inside = $true
            continue
        }
        if ($line -match '^\S') { $inside = $false }
        if (-not $inside) { continue }
        if ($line -cmatch '^  (context|dockerfile|sources):[ \t]*(.*)$') {
            $key = $Matches[1]
            $value = $Matches[2].Trim()
            if ($fields.ContainsKey($key)) { throw "${ManifestPath}: duplicate build.$key" }
            $fields[$key] = $true
            $inSources = $key -ceq 'sources'
            if ($inSources) {
                if ($value) { throw "${ManifestPath}: build.sources requires a block mapping" }
            } else {
                if (-not $value) { throw "${ManifestPath}: empty build.$key" }
                $build[$key] = $value.Trim('"').Trim("'")
            }
            continue
        }
        if (-not $inSources -or $line -cnotmatch '^    ([A-Z][A-Z0-9_]*_IMAGE):[ \t]+(\S+)[ \t]*$') {
            throw "${ManifestPath}: invalid build field: $($line.Trim())"
        }
        $argName = $Matches[1]
        $source = $Matches[2]
        if ($build.sources.Contains($argName) -or ($source -cnotmatch $script:LogicalImagePattern -and $source -cnotmatch $external)) {
            throw "${ManifestPath}: invalid or duplicate build.sources.$argName -> $source"
        }
        $build.sources[$argName] = $source
    }
    if ($fields.ContainsKey('sources') -and $build.sources.Count -eq 0) { throw "${ManifestPath}: empty build.sources" }
    return $build
}

function Get-ChaimirImageBuildSources {
    param([string]$ManifestPath, [string]$DockerfileText)
    $sources = (Read-ChaimirImageBuild -ManifestPath $ManifestPath).sources
    $declared = @{}
    foreach ($declaration in [regex]::Matches($DockerfileText, '(?im)^[ \t]*ARG[ \t]+([A-Z0-9_]+_IMAGE)\b')) {
        $argument = $declaration.Groups[1].Value
        if (-not $sources.Contains($argument) -or $declared.ContainsKey($argument) -or $argument -cne $argument.ToUpperInvariant()) {
            throw "${ManifestPath}: missing or duplicate image argument $argument"
        }
        $declared[$argument] = $true
    }
    foreach ($argument in $sources.Keys) {
        if (-not $declared.ContainsKey($argument)) { throw "${ManifestPath}: undeclared build.sources.$argument" }
    }
    $upstream = Get-ChaimirYamlBlock -Path $ManifestPath -BlockName 'upstream'
    $builderImage = Get-ChaimirYamlValue -Lines $upstream -Key 'builder_image'
    if ($builderImage) {
        foreach ($source in $sources.Values) {
            if (-not $source.Contains('@') -and ($builderImage -ceq $source -or $builderImage.EndsWith("/$source", [StringComparison]::Ordinal))) {
                throw "${ManifestPath}: upstream.builder_image 不得重复声明内部基座 $source"
            }
        }
    }
    return $sources
}

function Resolve-ChaimirCIPublishTarget {
    param([string]$Registry, [string]$LogicalImage, [string]$Commit)
    if ($Registry -cnotmatch $script:RegistryHostPattern) { throw '发布 Registry 必须是规范的 host 或 host:port' }
    if ($LogicalImage -cnotmatch $script:LogicalImagePattern) { throw "无效的逻辑镜像名: $LogicalImage" }
    if ($Commit -cnotmatch '\A[0-9a-f]{40}\z') { throw '发布标签必须来自本次提交 SHA' }
    return "$Registry/${LogicalImage}:$Commit"
}

function Resolve-ChaimirImageBuildArguments {
    param([System.Collections.IDictionary]$Sources, [string]$Registry, [hashtable]$DigestLock)
    $arguments = [ordered]@{}
    foreach ($argument in $Sources.Keys) {
        $source = $Sources[$argument]
        if ($source.Contains('@')) {
            $arguments[$argument] = $source
            continue
        }
        $digest = $DigestLock[$source]
        if ($digest -cnotmatch '^sha256:[0-9a-f]{64}$') {
            throw "digest 锁缺少合法的 $source，无法注入 $argument"
        }
        $arguments[$argument] = "$Registry/$source@$digest"
    }
    return $arguments
}

# 返回本批候选间的直接依赖。定向构建只读取可达镜像，增量 CI 额外提供反向依赖。
function Get-ChaimirCandidateBuildGraph {
    param([string[]]$Images, [hashtable]$DigestLock, [scriptblock]$ReadDependencies, [hashtable]$Consumers = @{})
    $pending = [Collections.Generic.Queue[string]]::new()
    foreach ($name in $Images) { $pending.Enqueue($name) }
    $graph = @{}
    while ($pending.Count) {
        $name = $pending.Dequeue()
        if ($graph.ContainsKey($name)) { continue }
        $graph[$name] = @(& $ReadDependencies $name | Sort-Object -Unique)
        foreach ($parent in $graph[$name]) {
            if (-not $DigestLock.ContainsKey($parent)) { $pending.Enqueue($parent) }
        }
        foreach ($consumer in $Consumers[$name]) { $pending.Enqueue($consumer) }
    }
    foreach ($name in @($graph.Keys)) {
        $graph[$name] = @($graph[$name] | Where-Object { $graph.ContainsKey($_) })
    }
    return $graph
}

# Get-ChaimirImageBuildWaves 为选中的镜像分批。未选中的依赖从 digest 锁消费。
function Get-ChaimirImageBuildWaves {
    param([hashtable]$Dependencies)
    $remaining = @{}
    foreach ($image in $Dependencies.Keys) { $remaining[$image] = $true }
    while ($remaining.Count) {
        $ready = @($remaining.Keys | Sort-Object | Where-Object {
            -not ($Dependencies[$_] | Where-Object { $remaining.ContainsKey($_) })
        })
        if (-not $ready.Count) {
            throw "镜像内部构建依赖存在循环: $(($remaining.Keys | Sort-Object) -join ', ')"
        }
        [pscustomobject]@{ Images = $ready }
        foreach ($image in $ready) { $remaining.Remove($image) }
    }
}

# Resolve-ChaimirImageBuildPaths 按 manifest 规则统一解析构建上下文与 Dockerfile 绝对路径。
function Resolve-ChaimirImageBuildPaths {
    param(
        [string]$RepoRoot,
        [string]$ManifestPath
    )
    $build = Read-ChaimirImageBuild -ManifestPath $ManifestPath
    $contextValue = $build['context']
    $dockerfileValue = $build['dockerfile']
    $manifestDir = Split-Path -Parent $ManifestPath
    if ([string]::IsNullOrWhiteSpace($ContextValue)) {
        $ContextValue = "."
    }
    if ([string]::IsNullOrWhiteSpace($DockerfileValue)) {
        $DockerfileValue = "Dockerfile"
    }
    $contextPath = if ($ContextValue -match "^images[\\/]") {
        [System.IO.Path]::GetFullPath((Join-Path $RepoRoot $ContextValue))
    } else {
        [System.IO.Path]::GetFullPath((Join-Path $manifestDir $ContextValue))
    }
    $dockerfilePath = if ($DockerfileValue -match "^images[\\/]") {
        [System.IO.Path]::GetFullPath((Join-Path $RepoRoot $DockerfileValue))
    } else {
        [System.IO.Path]::GetFullPath((Join-Path $contextPath $DockerfileValue))
    }
    return [pscustomobject]@{
        Context    = $contextPath
        Dockerfile = $dockerfilePath
    }
}

function Get-ChaimirImageInputChanges {
    param([string]$RepoRoot, [string]$FromCommit, [hashtable]$Manifests)
    $changes = @{}
    if (-not $Manifests.Count) { return $changes }
    $tool = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '../../deploy/ci/image-inputs'))
    $names = @($Manifests.Keys | Sort-Object)
    $arguments = @('run', '-mod=readonly', '.', $RepoRoot, $FromCommit) + @(
        foreach ($name in $names) {
            $manifest = $Manifests[$name]
            $build = Resolve-ChaimirImageBuildPaths -RepoRoot $RepoRoot -ManifestPath $manifest
            $build.Context, $build.Dockerfile, $manifest
        }
    )
    $result = Invoke-ChaimirProcess -FilePath 'go' -WorkingDirectory $tool -TimeoutSeconds 180 -Arguments $arguments
    if ($result.Code -ne 0) { throw "Cannot compare image inputs against ${FromCommit}: $($result.Text)" }
    $paths = @(ConvertFrom-Json -InputObject $result.Stdout | ForEach-Object { $_ })
    if ($paths.Count -ne $names.Count) { throw 'Image input comparison returned an incomplete result' }
    for ($i = 0; $i -lt $names.Count; $i++) {
        if ($paths[$i]) { $changes[$names[$i]] = $paths[$i] }
    }
    return $changes
}

# Assert-ChaimirImageSelection enforces the single image-selection contract for build, pull, and admission scripts.
function Assert-ChaimirImageSelection {
    param([string[]]$Images)
    foreach ($image in $Images) {
        if ([string]::IsNullOrWhiteSpace($image)) {
            throw "-Images 不能包含空值"
        }
        if ($image.Contains(',')) {
            throw "-Images 必须传入 PowerShell 数组元素,不能把多个镜像拼成逗号字符串: $image"
        }
    }
}
function Read-ChaimirDigestFragments {
    param([string]$Directory, [string]$Registry)
    if ($Registry -cnotmatch $script:RegistryHostPattern) { throw 'Digest fragment reader requires a canonical registry' }
    if (-not (Test-Path -LiteralPath $Directory -PathType Container)) {
        throw "缺少 digest 片段目录: $Directory"
    }
    $files = @(Get-ChildItem -LiteralPath $Directory -Force -ErrorAction Stop)
    if (-not $files.Count) { throw "digest 目录没有锁片段: $Directory" }
    $items = @{}
    foreach ($file in $files) {
        if ($file.PSIsContainer -or ($file.Attributes -band [IO.FileAttributes]::ReparsePoint) -or $file.Name.StartsWith('.') -or $file.Extension -cne '.lock') {
            throw "digest 目录包含非片段条目: $($file.Name)"
        }
        $lines = @(Get-Content -LiteralPath $file.FullName -ErrorAction Stop)
        if ($lines.Count -ne 1 -or $lines[0] -cnotmatch $script:ImageReferencePattern) {
            throw "Expected one verified image reference: $($file.Name)"
        }
        if ($Matches.Registry -cne $Registry) { throw "Verified registry does not match $Registry`: $($file.Name)" }
        $image = $Matches.Image
        if ($items.ContainsKey($image)) { throw "digest 锁片段重复声明 $image" }
        $items[$image] = $Matches.Digest
    }
    return $items
}

function Write-ChaimirDigestFragment {
    param([string]$Directory, [string]$Reference)
    $ErrorActionPreference = 'Stop'
    if ($Reference -cnotmatch $script:ImageReferencePattern) { throw 'Expected a verified image reference' }
    $name = $Matches.Image.Replace('/', '_') + '.lock'
    $absoluteDirectory = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Directory)
    [void][IO.Directory]::CreateDirectory($absoluteDirectory)
    $path = Join-Path $Directory $name
    [IO.File]::WriteAllText((Join-Path $absoluteDirectory $name), "$Reference`n", [Text.Encoding]::ASCII)
    return $path
}

# Read-ChaimirDigestLock 读取并严格校验 logical-image sha256:digest 锁。
function Read-ChaimirDigestLock {
    param(
        [string]$Path,
        [switch]$Required,
        [string[]]$Lines
    )
    $items = @{}
    if (-not $PSBoundParameters.ContainsKey('Lines')) {
        if (-not (Test-Path -LiteralPath $Path)) {
            if ($Required) {
                throw "缺少 digest 锁: $Path"
            }
            return $items
        }
        $Lines = Get-Content -LiteralPath $Path
    }
    foreach ($line in $Lines) {
        if ([string]::IsNullOrWhiteSpace($line) -or $line.TrimStart().StartsWith('#')) {
            continue
        }
        if ($line -cnotmatch $script:DigestLockEntryPattern) {
            throw "digest 锁格式非法: $Path -> $line"
        }
        $image = $Matches.Image
        if ($items.ContainsKey($image)) {
            throw "digest 锁重复声明镜像 ${image}: $Path"
        }
        $items[$image] = $Matches.Digest
    }
    return $items
}

# Lock is the validated result of Read-ChaimirDigestLock.
function Resolve-ChaimirLockedImageReference([hashtable]$Lock, [string]$Registry, [string]$LogicalImage) {
    if ($LogicalImage -cnotmatch $script:LogicalImagePattern) {
        throw "非法镜像逻辑名: $LogicalImage"
    }
    if (-not $Lock.ContainsKey($LogicalImage)) {
        throw "镜像锁缺少 $LogicalImage"
    }
    return "$Registry/$LogicalImage@$($Lock[$LogicalImage])"
}

# Write-ChaimirDigestLock 按镜像逻辑名排序写入无 BOM、LF 结尾的 ASCII 锁文件。
function Write-ChaimirDigestLock {
    param(
        [string]$Path,
        [hashtable]$Items
    )
    $lines = [System.Collections.Generic.List[string]]::new()
    foreach ($key in ($Items.Keys | Sort-Object)) {
        $entry = "$key $($Items[$key])"
        if ($entry -cnotmatch $script:DigestLockEntryPattern) {
            throw "拒绝写入非法 digest 锁项: $entry"
        }
        $lines.Add($entry)
    }
    $parent = Split-Path -Parent $Path
    if (-not [string]::IsNullOrWhiteSpace($parent) -and -not (Test-Path -LiteralPath $parent)) {
        New-Item -ItemType Directory -Path $parent | Out-Null
    }
    $contents = [string]::Join("`n", $lines) + "`n"
    [System.IO.File]::WriteAllText($Path, $contents, [System.Text.ASCIIEncoding]::new())
}

Export-ModuleMember -Function Get-ChaimirYamlValue, Get-ChaimirTopLevelYamlValue, Get-ChaimirYamlBlock, Get-ChaimirImageSourceType, Get-ChaimirImageCatalog, Read-ChaimirImageSupplyChain, Invoke-ChaimirImageMetadataWrite, Read-ChaimirProjectionDocument, Write-ChaimirProjectionDocument, Read-ChaimirAttestationEnv, Write-ChaimirAttestationProjection, Read-ChaimirPlatformAttestations, Read-ChaimirEnvFile, Assert-ChaimirTrivySbom, Get-ChaimirTrivyPolicyFailure, Read-ChaimirTrivyLock, Read-ChaimirDeploymentToolLock, Read-ChaimirComposeToolLocks, Get-ChaimirCanonicalRegistry, Invoke-ChaimirProcess, Invoke-ChaimirDocker, Get-ChaimirImageBuildSources, Resolve-ChaimirCIPublishTarget, Resolve-ChaimirImageBuildArguments, Get-ChaimirCandidateBuildGraph, Get-ChaimirImageBuildWaves, Resolve-ChaimirImageBuildPaths, Assert-ChaimirImageSelection, Read-ChaimirDigestFragments, Write-ChaimirDigestFragment, Read-ChaimirDigestLock, Resolve-ChaimirLockedImageReference, Write-ChaimirDigestLock
Export-ModuleMember -Function Get-ChaimirImageInputChanges, Get-ChaimirImagePromotionPaths
Export-ModuleMember -Function Export-ChaimirImagePreloads
