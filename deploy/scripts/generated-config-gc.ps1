param(
    [string]$Context = "kind-chaimir-cilium"
)

$ErrorActionPreference = "Stop"

function Add-Reference {
    param(
        [System.Collections.Generic.HashSet[string]]$References,
        [string]$Namespace,
        [string]$Name
    )
    if (-not [string]::IsNullOrWhiteSpace($Name)) {
        [void]$References.Add("$Namespace/$Name")
    }
}

function Add-PodSpecReferences {
    param(
        [System.Collections.Generic.HashSet[string]]$References,
        [string]$Namespace,
        [object]$PodSpec
    )
    if ($null -eq $PodSpec) {
        return
    }
    foreach ($container in @($PodSpec.initContainers) + @($PodSpec.containers) + @($PodSpec.ephemeralContainers)) {
        foreach ($source in @($container.envFrom)) {
            Add-Reference -References $References -Namespace $Namespace -Name $source.configMapRef.name
        }
        foreach ($entry in @($container.env)) {
            Add-Reference -References $References -Namespace $Namespace -Name $entry.valueFrom.configMapKeyRef.name
        }
    }
    foreach ($volume in @($PodSpec.volumes)) {
        Add-Reference -References $References -Namespace $Namespace -Name $volume.configMap.name
        foreach ($source in @($volume.projected.sources)) {
            Add-Reference -References $References -Namespace $Namespace -Name $source.configMap.name
        }
    }
}

# Get-CurrentReferences 汇总当前控制器模板和真实 Pod 的配置引用,避免删除滚动中的旧版本。
function Get-CurrentReferences {
    $raw = & kubectl --context $Context --request-timeout=30s get 'deployment,statefulset,daemonset,job,cronjob,pod' -A -o json
    if ($LASTEXITCODE -ne 0) {
        throw "读取工作负载配置引用失败"
    }
    $references = [System.Collections.Generic.HashSet[string]]::new()
    foreach ($item in ($raw | ConvertFrom-Json).items) {
        $podSpec = switch ($item.kind) {
            "CronJob" { $item.spec.jobTemplate.spec.template.spec }
            "Pod" { $item.spec }
            default { $item.spec.template.spec }
        }
        Add-PodSpecReferences -References $references -Namespace $item.metadata.namespace -PodSpec $podSpec
    }
    return ,$references
}

$namespaces = @('chaimir-system', 'chaimir-data')
$candidates = @{}
foreach ($namespace in $namespaces) {
    $raw = & kubectl --context $Context --request-timeout=30s -n $namespace get configmap -l chaimir.io/generated-config=true -o json
    if ($LASTEXITCODE -ne 0) {
        throw "读取 $namespace 的生成配置失败"
    }
    $candidates[$namespace] = @((($raw | ConvertFrom-Json).items | ForEach-Object { $_.metadata.name }) |
        Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
}

# Validate both namespaces before deleting anything. A later-created config is not in the candidate snapshot.
$references = Get-CurrentReferences
foreach ($namespace in $namespaces) {
    if ($candidates[$namespace].Count -gt 0 -and
        -not ($candidates[$namespace] | Where-Object { $references.Contains("$namespace/$_") })) {
        throw "$namespace 未找到生成配置的当前引用，拒绝清理"
    }
}
foreach ($namespace in $namespaces) {
    foreach ($name in $candidates[$namespace]) {
        if ($references.Contains("$namespace/$name")) { continue }
        & kubectl --context $Context --request-timeout=30s -n $namespace delete configmap $name --wait=true --timeout=120s
        if ($LASTEXITCODE -ne 0) {
            throw "删除未引用配置 $namespace/$name 失败"
        }
    }
}
Write-Host "未引用的生成 ConfigMap 已清理。"
