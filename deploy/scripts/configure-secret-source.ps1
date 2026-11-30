# 将受控运维输入写入唯一 Kubernetes 密钥源,不在终端输出任何敏感值。
[CmdletBinding()]
param(
    [string]$Context = "",
    [string]$SecretEnvPath = "",
    [string]$SecretContractPath = "",
    [string]$PostgresCertificatePath = "",
    [string]$PostgresPrivateKeyPath = "",
    [ValidateRange(1, 600)][int]$TimeoutSeconds = 120
)

$ErrorActionPreference = "Stop"
$OutputEncoding = [Text.UTF8Encoding]::new($false)
$scriptDirectory = Split-Path -Parent $MyInvocation.MyCommand.Path
if ([string]::IsNullOrWhiteSpace($SecretEnvPath)) { $SecretEnvPath = Join-Path $scriptDirectory "..\config\secret.env" }
if ([string]::IsNullOrWhiteSpace($SecretContractPath)) { $SecretContractPath = Join-Path $scriptDirectory "..\config\secret.env.example" }
if ([string]::IsNullOrWhiteSpace($PostgresCertificatePath)) { $PostgresCertificatePath = Join-Path $scriptDirectory "..\config\chaimir-tls\postgres.crt" }
if ([string]::IsNullOrWhiteSpace($PostgresPrivateKeyPath)) { $PostgresPrivateKeyPath = Join-Path $scriptDirectory "..\config\chaimir-tls\postgres.key" }

function Read-EnvValues([string]$Path) {
    $values = @{}
    foreach ($line in Get-Content -LiteralPath (Resolve-Path $Path) -Encoding UTF8) {
        $trimmed = $line.Trim()
        if ($trimmed.Length -eq 0 -or $trimmed.StartsWith("#")) { continue }
        $separator = $trimmed.IndexOf("=")
        if ($separator -le 0) { throw "密钥文件包含无效行" }
        $name = $trimmed.Substring(0, $separator).Trim()
        $value = $trimmed.Substring($separator + 1)
        if ($values.ContainsKey($name)) { throw "密钥文件包含重复键: $name" }
        $values[$name] = $value
    }
    return $values
}

$contract = Read-EnvValues $SecretContractPath
$values = Read-EnvValues $SecretEnvPath
foreach ($name in $contract.Keys) {
    if (-not $values.ContainsKey($name) -or [string]::IsNullOrWhiteSpace($values[$name])) {
        throw "密钥文件缺少必填值: $name"
    }
    if ($values[$name] -match "^changeme") {
        throw "密钥文件仍包含模板占位值: $name"
    }
}
if (-not (Test-Path -LiteralPath $PostgresCertificatePath -PathType Leaf)) { throw "缺少 PostgreSQL TLS 证书" }
if (-not (Test-Path -LiteralPath $PostgresPrivateKeyPath -PathType Leaf)) { throw "缺少 PostgreSQL TLS 私钥" }


function Invoke-Kube([string[]]$Arguments, [string]$Failure, [string]$Manifest = "", [switch]$Json, [int]$RequestTimeoutSeconds = 10) {
    try {
        if ($Manifest) {
            $lines = $Manifest | & kubectl --context $Context "--request-timeout=$($RequestTimeoutSeconds)s" @Arguments 2>$null
        } else {
            $lines = & kubectl --context $Context "--request-timeout=$($RequestTimeoutSeconds)s" @Arguments 2>$null
        }
    } catch { throw $Failure }
    if ($LASTEXITCODE -ne 0) { throw $Failure }
    $text = $lines -join "`n"
    if (-not $Json) { return $text }
    if ([string]::IsNullOrWhiteSpace($text)) { return $null }
    try { return ConvertFrom-Json -InputObject $text -ErrorAction Stop }
    catch { throw "$Failure (响应不是有效 JSON)" }
}

function Render-Resources([string]$Path) {
    $yaml = Invoke-Kube -Arguments @("kustomize", $Path) -Failure "渲染密钥同步配置失败"
    # create 对每个资源独立输出；显式要求 JSON Lines，避免把多个 JSON 对象当成单个对象。
    $jsonLines = Invoke-Kube -Arguments @("create", "--dry-run=client", "--validate=false", "-f", "-", "-o", "jsonpath={@}{'\n'}") -Manifest $yaml -Failure "解析密钥同步配置失败"
    try {
        foreach ($line in $jsonLines -split "\r?\n") {
            if (-not [string]::IsNullOrWhiteSpace($line)) { ConvertFrom-Json -InputObject $line -ErrorAction Stop }
        }
    } catch { throw "解析密钥同步配置失败 (响应不是有效 JSON Lines)" }
}

function Test-SecretData($Secret, [hashtable]$Expected) {
    if (-not $Secret -or -not $Secret.data) { return $false }
    $names = @($Secret.data.PSObject.Properties.Name)
    if ($names.Count -ne $Expected.Count) { return $false }
    foreach ($name in $Expected.Keys) {
        if ($names -cnotcontains $name -or [string]$Secret.data.$name -cne [string]$Expected[$name]) { return $false }
    }
    return $true
}

if ([string]::IsNullOrWhiteSpace($Context)) {
    $current = & kubectl config current-context 2>$null
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace(($current -join ""))) { throw "无法确定密钥同步的目标 context" }
    $Context = ($current -join "").Trim()
}
$deployRoot = Split-Path -Parent $scriptDirectory
$stores = @(Render-Resources (Join-Path $deployRoot "config/kubernetes-secret-store"))
$mappings = @(
    Render-Resources (Join-Path $deployRoot "config/external-secret")
    Render-Resources (Join-Path $deployRoot "config/external-secret-middleware")
)
# 只有正式映射声明的字段进入目标；预期值只从本次受控输入推导。
$secretData = @{}
foreach ($name in $contract.Keys) {
    $secretData[$name] = [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes([string]$values[$name]))
}
$secretData["POSTGRES_TLS_CERTIFICATE"] = [Convert]::ToBase64String([IO.File]::ReadAllBytes((Resolve-Path $PostgresCertificatePath)))
$secretData["POSTGRES_TLS_PRIVATE_KEY"] = [Convert]::ToBase64String([IO.File]::ReadAllBytes((Resolve-Path $PostgresPrivateKeyPath)))
$plans = @()
foreach ($mapping in $mappings) {
    if ($mapping.kind -ne "ExternalSecret" -or -not $mapping.spec.data -or $mapping.spec.dataFrom -or $mapping.spec.target.template.data -or $mapping.spec.target.template.templateFrom) {
        throw "受控密钥源必须使用显式字段映射"
    }
    $store = @($stores | Where-Object { $_.kind -eq "SecretStore" -and $_.metadata.namespace -ceq $mapping.metadata.namespace -and $_.metadata.name -ceq $mapping.spec.secretStoreRef.name })
    if ($store.Count -ne 1 -or $mapping.spec.secretStoreRef.kind -cne "SecretStore" -or $store[0].spec.provider.kubernetes.remoteNamespace -cne "chaimir-secrets" -or $mapping.spec.target.creationPolicy -cne "Owner") {
        throw "密钥映射必须属于本次受控 Kubernetes 密钥源"
    }
    $expected = @{}
    foreach ($field in $mapping.spec.data) {
        $property = [string]$field.remoteRef.property
        if ($field.remoteRef.key -cne "chaimir" -or $secretData.Keys -cnotcontains $property -or ($field.remoteRef.decodingStrategy -and $field.remoteRef.decodingStrategy -cne "None")) {
            throw "密钥映射无法从本次输入推导"
        }
        $expected[[string]$field.secretKey] = $secretData[$property]
    }
    $targetType = "Opaque"
    if ($mapping.spec.target.template.type) { $targetType = [string]$mapping.spec.target.template.type }
    $plans += @{ Mapping = $mapping; Expected = $expected; Type = $targetType }
}
if ($plans.Count -eq 0) { throw "没有受控密钥映射" }

Invoke-Kube -Arguments @("apply", "-f", (Join-Path $deployRoot "base/namespaces/namespaces.yaml")) -Failure "创建工作负载命名空间失败" | Out-Null
$storeManifest = @{ apiVersion = "v1"; kind = "List"; items = $stores } | ConvertTo-Json -Depth 30 -Compress
Invoke-Kube -Arguments @("apply", "-f", "-") -Manifest $storeManifest -Failure "更新密钥存储配置失败" | Out-Null
$source = @{
    apiVersion = "v1"; kind = "Secret"
    metadata = @{ name = "chaimir"; namespace = "chaimir-secrets" }
    type = "Opaque"; data = $secretData
} | ConvertTo-Json -Depth 10 -Compress
Invoke-Kube -Arguments @("apply", "-f", "-") -Manifest $source -Failure "更新密钥源失败" | Out-Null
foreach ($store in $stores | Where-Object kind -eq "SecretStore") {
    Invoke-Kube -Arguments @("-n", $store.metadata.namespace, "wait", "--for=condition=Ready", "secretstore/$($store.metadata.name)", "--timeout=120s") -RequestTimeoutSeconds 130 -Failure "密钥存储未就绪" | Out-Null
}
$mappingManifest = @{ apiVersion = "v1"; kind = "List"; items = $mappings } | ConvertTo-Json -Depth 30 -Compress
Invoke-Kube -Arguments @("apply", "-f", "-") -Manifest $mappingManifest -Failure "更新密钥映射失败" | Out-Null
$trigger = [DateTime]::UtcNow.Ticks.ToString([Globalization.CultureInfo]::InvariantCulture)
foreach ($plan in $plans) {
    $mapping = $plan.Mapping
    Invoke-Kube -Arguments @("-n", $mapping.metadata.namespace, "annotate", "externalsecret/$($mapping.metadata.name)", "force-sync=$trigger", "--overwrite") -Failure "触发密钥同步失败" | Out-Null
}
$timer = [Diagnostics.Stopwatch]::StartNew()
$pending = $plans
while ($timer.Elapsed.TotalSeconds -lt $TimeoutSeconds) {
    $remaining = @()
    foreach ($plan in $pending) {
        if ($timer.Elapsed.TotalSeconds -ge $TimeoutSeconds) { throw "等待本次密钥同步超时" }
        $mapping = $plan.Mapping
        $external = Invoke-Kube -Arguments @("-n", $mapping.metadata.namespace, "get", "externalsecret", $mapping.metadata.name, "--ignore-not-found", "-o", "json") -Json -Failure "读取密钥同步状态失败"
        $ready = @($external.status.conditions | Where-Object { $_.type -ceq "Ready" -and $_.status -ceq "True" }).Count -gt 0
        $target = Invoke-Kube -Arguments @("-n", $mapping.metadata.namespace, "get", "secret", $mapping.spec.target.name, "--ignore-not-found", "-o", "json") -Json -Failure "读取目标密钥失败"
        $owned = $external.metadata.uid -and @($target.metadata.ownerReferences | Where-Object { $_.uid -ceq $external.metadata.uid -and $_.controller -eq $true }).Count -gt 0
        if (-not ($ready -and $owned -and $target.type -ceq $plan.Type -and (Test-SecretData $target $plan.Expected))) { $remaining += $plan }
    }
    $pending = $remaining
    if ($pending.Count -eq 0) {
        $currentSource = Invoke-Kube -Arguments @("-n", "chaimir-secrets", "get", "secret", "chaimir", "-o", "json") -Json -Failure "复核密钥源失败"
        if (-not (Test-SecretData $currentSource $secretData)) { throw "密钥源在同步期间发生变化" }
        if ($timer.Elapsed.TotalSeconds -ge $TimeoutSeconds) { throw "等待本次密钥同步超时" }
        Write-Output "本次密钥源与全部目标已同步;敏感值未输出"
        return
    }
    Start-Sleep -Seconds 2
}
throw "等待本次密钥同步超时"
