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

function Get-ConfigMapReferences {
    param([string[]]$Namespaces)

    $raw = & kubectl --context $Context --request-timeout=30s get 'deployment,statefulset,daemonset,job,cronjob,pod,replicaset,controllerrevision' -A -o json
    if ($LASTEXITCODE -ne 0) {
        throw "读取工作负载及修订的配置引用失败"
    }
    $snapshot = $raw | ConvertFrom-Json
    if ($snapshot.items -isnot [array]) {
        throw "工作负载及修订列表不完整，拒绝清理"
    }
    $references = @{
        Active = [System.Collections.Generic.HashSet[string]]::new()
        Retained = [System.Collections.Generic.HashSet[string]]::new()
    }
    foreach ($item in $snapshot.items) {
        $namespace = $item.metadata.namespace
        if ($namespace -cnotin $Namespaces) { continue }
        $referenceSet = 'Active'
        $podSpec = switch ($item.kind) {
            "CronJob" { $item.spec.jobTemplate.spec.template.spec }
            "Pod" { $item.spec }
            "ReplicaSet" {
                $referenceSet = 'Retained'
                $item.spec.template.spec
            }
            "ControllerRevision" {
                # Built-in controllers save the replacement Pod template in the revision patch.
                $referenceSet = 'Retained'
                $item.data.spec.template.spec
            }
            default { $item.spec.template.spec }
        }
        if (-not $podSpec.containers) {
            throw "$($item.kind) $namespace/$($item.metadata.name) 缺少可识别的 Pod 模板，拒绝清理"
        }
        Add-PodSpecReferences -References $references[$referenceSet] -Namespace $namespace -PodSpec $podSpec
    }
    return $references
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
$references = Get-ConfigMapReferences -Namespaces $namespaces
foreach ($namespace in $namespaces) {
    if ($candidates[$namespace].Count -gt 0 -and
        -not ($candidates[$namespace] | Where-Object { $references.Active.Contains("$namespace/$_") })) {
        throw "$namespace 未找到生成配置的当前引用，拒绝清理"
    }
}
foreach ($namespace in $namespaces) {
    foreach ($name in $candidates[$namespace]) {
        if ($references.Active.Contains("$namespace/$name") -or $references.Retained.Contains("$namespace/$name")) { continue }
        & kubectl --context $Context --request-timeout=30s -n $namespace delete configmap $name --wait=true --timeout=120s
        if ($LASTEXITCODE -ne 0) {
            throw "删除未引用配置 $namespace/$name 失败"
        }
    }
}
Write-Host "未引用的生成 ConfigMap 已清理。"
