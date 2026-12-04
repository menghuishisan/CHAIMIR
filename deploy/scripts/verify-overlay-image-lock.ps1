# 读取本次发布或晋升已解码的资源（每行一个 JSON 对象），校验容器镜像。
[CmdletBinding(PositionalBinding = $false)]
param(
    [Parameter(Mandatory = $true)]
    [string]$OverlayPath,
    [switch]$CheckProjection,
    [switch]$ReleaseImages
)

$ErrorActionPreference = "Stop"
$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
$resolvedOverlayPath = (Resolve-Path -LiteralPath $OverlayPath).Path
$overlayKustomization = Join-Path $resolvedOverlayPath "kustomization.yaml"
if (-not (Test-Path -LiteralPath $overlayKustomization)) {
    throw "缺少 overlay kustomization.yaml: $resolvedOverlayPath"
}
if (Get-Content -LiteralPath $overlayKustomization | Where-Object { $_ -match "^images\s*:" }) {
    throw "overlay 不得声明 images,镜像引用必须归 base 或资源所属 component"
}

Import-Module (Join-Path $RepoRoot "images\lib\ImageMetadata.psm1") -Force
$digests = Read-ChaimirDigestLock -Path (Join-Path $RepoRoot "images\image-digests.lock") -Required

$config = Read-ChaimirEnvFile -Path (Join-Path $RepoRoot "deploy\config\chaimir.env") -RequiredKeys @(
    "SUPPLY_CHAIN_REGISTRY", "SUPPLY_CHAIN_REGISTRY_ENDPOINT", "SUPPLY_CHAIN_HARBOR_EXTERNAL_URL", "IMAGE_REGISTRY"
)
$registry = Get-ChaimirCanonicalRegistry -Config $config
$services = @("service/backend", "service/frontend", "service/migrate", "service/cron")
$catalog = Get-ChaimirImageCatalog -ImagesRoot (Join-Path $RepoRoot "images")

$seen = @{}
$releaseConfig = $null
$referencePattern = "^$([regex]::Escape($registry))/([a-z0-9-]+/[a-z0-9._-]+)(?:@sha256:[0-9a-f]{64}|:placeholder)$"
[Console]::InputEncoding = [System.Text.Encoding]::UTF8
while ($null -ne ($line = [Console]::ReadLine())) {
    $resource = ConvertFrom-Json -InputObject $line
    if ($ReleaseImages -and $resource.kind -ceq 'ConfigMap' -and $resource.metadata.namespace -ceq 'chaimir-system' -and
        $resource.metadata.labels.'chaimir.io/generated-config' -ceq 'true') {
        if ($null -ne $releaseConfig) { throw 'ambiguous system configuration' }
        $releaseConfig = $resource.data
    }
    if ($resource.kind -cin @('Deployment', 'StatefulSet', 'Job')) {
        $podSpec = $resource.spec.template.spec
    } elseif ($resource.kind -ceq 'CronJob') {
        $podSpec = $resource.spec.jobTemplate.spec.template.spec
    } else {
        continue
    }
    $workload = "$($resource.kind)/$($resource.metadata.name)"
    if (-not $podSpec.containers) {
        throw "overlay 工作负载缺少容器: $workload"
    }
    foreach ($field in @('containers', 'initContainers', 'ephemeralContainers')) {
        foreach ($container in $podSpec.$field) {
            $reference = [string]$container.image
            if ($reference -cnotmatch $referencePattern) {
                throw "overlay 镜像引用无效: $workload/$($container.name): $reference"
            }
            $logicalImage = $Matches[1]
            $entry = $catalog[$logicalImage]
            if (-not $entry -or -not $entry.Deployable) {
                throw "overlay 镜像未登记或不可部署: $workload/$($container.name): $logicalImage"
            }
            if ($digests.ContainsKey($logicalImage)) {
                $digest = $digests[$logicalImage]
                if ($entry.Upstream -and $digest -cne $entry.Upstream.Digest) {
                    throw "overlay 镜像锁与 manifest.upstream.digest 不一致: $workload/$($container.name): $logicalImage"
                }
                if ($reference -cne "$registry/$logicalImage@$digest") {
                    throw "overlay 镜像与权威锁不一致: $workload/$($container.name): $logicalImage"
                }
            } elseif (-not ($CheckProjection -and $reference.EndsWith(':placeholder'))) {
                throw "overlay 镜像缺少权威 digest: $workload/$($container.name): $logicalImage"
            }
            $seen[$logicalImage] = $true
        }
    }
}
foreach ($logicalImage in $services) {
    if (-not $seen.ContainsKey($logicalImage)) {
        throw "overlay 缺少平台服务镜像: $logicalImage"
    }
}

if ($ReleaseImages) {
    if ($CheckProjection -or $null -eq $releaseConfig) { throw 'release requires a resolved system configuration' }
    $proofs = Read-ChaimirPlatformAttestations -Json $releaseConfig.PLATFORM_IMAGE_ATTESTATIONS_JSON -Registry $registry -Source 'school release'
    $refs = foreach ($name in $digests.Keys) {
        if (-not $catalog[$name].Deployable -or -not $proofs[$name].Passed -or $digests[$name] -cne $proofs[$name].Digest) {
            throw "missing catalog admission or verified promotion for $name"
        }
        "$registry/$name@$($digests[$name])"
    }
    if ($proofs.Count -ne $digests.Count) { throw 'school configuration includes an unlocked image proof' }
    $adapters = @(ConvertFrom-Json -InputObject $releaseConfig.SIM_BACKEND_STDIO_ADAPTERS_JSON)
    if ($adapters.Count -eq 0) { throw 'school configuration requires a simulation adapter' }
    foreach ($adapter in $adapters) {
        if ($adapter.image -cnotin $refs) { throw "unlocked simulation adapter image: $($adapter.code)" }
    }
    ConvertTo-Json -InputObject @($refs | Sort-Object) -Compress
} else {
    Write-Output "Overlay image lock verified: $resolvedOverlayPath"
}
