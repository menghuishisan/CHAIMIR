# 读取本次发布或晋升已解码的资源（每行一个 JSON 对象），校验容器镜像。
param(
    [string]$RepoRoot = "",
    [Parameter(Mandatory = $true)]
    [string]$OverlayPath,
    [string]$DigestLockPath = "",
    [switch]$CheckProjection
)

$ErrorActionPreference = "Stop"
if ([string]::IsNullOrWhiteSpace($RepoRoot)) {
    $RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path
}
if ([string]::IsNullOrWhiteSpace($DigestLockPath)) {
    $DigestLockPath = Join-Path $RepoRoot "images\image-digests.lock"
}
$resolvedOverlayPath = (Resolve-Path -LiteralPath $OverlayPath).Path
$overlayKustomization = Join-Path $resolvedOverlayPath "kustomization.yaml"
if (-not (Test-Path -LiteralPath $overlayKustomization)) {
    throw "缺少 overlay kustomization.yaml: $resolvedOverlayPath"
}
if (Get-Content -LiteralPath $overlayKustomization | Where-Object { $_ -match "^images\s*:" }) {
    throw "overlay 不得声明 images,镜像引用必须归 base 或资源所属 component"
}

Import-Module (Join-Path $RepoRoot "images\lib\ImageMetadata.psm1") -Force
$digests = Read-ChaimirDigestLock -Path $DigestLockPath -Required

$config = Read-ChaimirEnvFile -Path (Join-Path $RepoRoot "deploy\config\chaimir.env") -RequiredKeys @(
    "SUPPLY_CHAIN_REGISTRY", "SUPPLY_CHAIN_REGISTRY_ENDPOINT", "SUPPLY_CHAIN_HARBOR_EXTERNAL_URL", "IMAGE_REGISTRY"
)
$registry = Get-ChaimirCanonicalRegistry -Config $config
$services = @("service/backend", "service/frontend", "service/migrate", "service/cron")
$catalog = Get-ChaimirImageCatalog -ImagesRoot (Join-Path $RepoRoot "images")

$seen = @{}
$referencePattern = "^$([regex]::Escape($registry))/([a-z0-9-]+/[a-z0-9._-]+)(?:@sha256:[0-9a-f]{64}|:placeholder)$"
[Console]::InputEncoding = [System.Text.Encoding]::UTF8
while ($null -ne ($line = [Console]::ReadLine())) {
    $resource = ConvertFrom-Json -InputObject $line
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

Write-Output "Overlay image lock verified: $resolvedOverlayPath"
