# 本文件负责创建无默认 CNI 的 Kind 集群、安装正式 Cilium、执行网络数据面验收并维护外部 HTTPS 入口。
[CmdletBinding()]
param(
    [ValidateSet("Up", "Start", "Check", "Edge", "Gvisor", "GvisorCheck", "HarborTls", "RuntimeTls", "Stop", "Down")]
    [string]$Action = "Up",
    [string]$DependencyContext = "docker-desktop",
    [string]$HarborKubeconfigPath
)

$ErrorActionPreference = "Stop"

$kindVersion = "v0.33.0"
$kindSha256 = "4b22adaa135368c5a465d56bbd8e520cbea87272a06ca00b6078e7b81515c9fc"
$kindDownloadUrl = "https://github.com/kubernetes-sigs/kind/releases/download/$kindVersion/kind-windows-amd64"
$ciliumChart = "oci://quay.io/cilium/charts/cilium@sha256:906ce40d35daad838d12add8a5ba7033e767767f51799a93c7eace2cec9cdc05"
$ClusterName = "chaimir-cilium"
$runtimeContext = "kind-$ClusterName"
$imagePullSecret = "chaimir-harbor-pull"

$deployRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$repoRoot = (Resolve-Path (Join-Path $deployRoot "..")).Path
$kindConfigPath = Join-Path $deployRoot "clusters\cilium-kind\kind.yaml"
$ciliumValuesPath = Join-Path $deployRoot "charts\cilium\values.yaml"
$trustedPolicyPath = Join-Path $deployRoot "components\cilium\trusted-control-plane-network-policies.yaml"
$healthPolicyPath = Join-Path $deployRoot "components\cilium\health-network-policy.yaml"
$ingressNamespacePath = Join-Path $deployRoot "charts\ingress-nginx\namespace.yaml"
$ingressPolicyPath = Join-Path $deployRoot "components\cilium\ingress-control-plane-network-policy.yaml"
$edgeManifestPath = Join-Path $deployRoot "clusters\cilium-kind\external-edge-gateway.yaml"
$digestLockPath = Join-Path $repoRoot "images\image-digests.lock"
$registryCAPath = Join-Path $deployRoot "config\chaimir-tls\tls.crt"
$registryKeyPath = Join-Path $deployRoot "config\chaimir-tls\tls.key"
$composePath = Join-Path $deployRoot "image-supply-chain.compose.yaml"
$helmComposePath = Join-Path $deployRoot "image-supply-chain.helm.compose.yaml"
$composeEnvPath = Join-Path $deployRoot "config\chaimir.env"
$runtimeKubeconfigPath = Join-Path $deployRoot "config\supply-chain.kubeconfig"
$runtimeKubectlArgs = @('--kubeconfig', $runtimeKubeconfigPath, '--context', $runtimeContext)
$tmpRoot = Join-Path $repoRoot ".tmp\cilium-cluster"
$kindPath = Join-Path $repoRoot ".tmp\tools\kind\$kindVersion\kind.exe"
Import-Module (Join-Path $repoRoot "images\lib\ImageMetadata.psm1") -Force
Import-Module (Join-Path $PSScriptRoot "lib\CiliumEndpointState.psm1") -Force
Import-Module (Join-Path $PSScriptRoot "lib\HarborPullSecret.psm1")
Import-Module (Join-Path $PSScriptRoot 'lib/KindNodeImage.psm1') -ErrorAction Stop
Import-Module (Join-Path $PSScriptRoot 'lib/GvisorRuntime.psm1') -ErrorAction Stop

# Invoke-Native 执行外部命令并把非零退出码转换为明确错误。
function Invoke-Native {
    param(
        [Parameter(Mandatory = $true)][string]$FilePath,
        [Parameter(Mandatory = $true)][string[]]$Arguments
    )

    & $FilePath @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "命令执行失败($LASTEXITCODE): $FilePath $($Arguments -join ' ')"
    }
}

# Write-Utf8NoBom 写入供 kubectl、containerd 消费的临时结构化文件,避免 Windows BOM 干扰解析。
function Write-Utf8NoBom {
    param(
        [Parameter(Mandatory = $true)][string]$Path,
        [Parameter(Mandatory = $true)][string]$Content
    )

    $encoding = New-Object System.Text.UTF8Encoding($false)
    [System.IO.File]::WriteAllText($Path, $Content, $encoding)
}

function Read-CiliumTlsBinding([string[]]$Manifest) {
    # Empty local patch decodes YAML without discovery before the runtime cluster exists.
    $OutputEncoding = [Text.UTF8Encoding]::new($false)
    $objects = $Manifest | kubectl patch --local -f - --type merge -p '{}' -o json
    if ($LASTEXITCODE -ne 0) { throw '解析本地 Ingress 清单失败' }
    $binding = $objects | jq -ces --argjson requireClusterIssuer false -f (Join-Path $PSScriptRoot 'ingress-tls-binding.jq')
    if ($LASTEXITCODE -ne 0) { throw '校验本地 Ingress TLS 绑定失败' }
    return ($binding | ConvertFrom-Json)
}

function Invoke-CanonicalTlsTool([string[]]$Hosts, [switch]$CheckOnly) {
    $tlsDirectory = Split-Path -Parent $registryCAPath
    $mount = "type=bind,source=$tlsDirectory,target=/out"
    if ($CheckOnly) {
        if (-not (Test-Path -LiteralPath $registryCAPath -PathType Leaf) -or
            -not (Test-Path -LiteralPath $registryKeyPath -PathType Leaf)) {
            throw '缺少本地 TLS 证书或私钥'
        }
        $mount += ',readonly'
        $tool = @('/scripts/check-tls-certificate.sh', '/out/tls.crt', '/out/tls.key')
    } else {
        New-Item -ItemType Directory -Force -Path $tlsDirectory | Out-Null
        $tool = @('/scripts/ensure-local-tls-certificate.sh', '/out')
    }
    $arguments = @(
        'run', '--rm', '--pull', 'never', '--network', 'none', '--entrypoint', 'bash',
        '--mount', $mount,
        '--mount', "type=bind,source=$PSScriptRoot,target=/scripts,readonly",
        $chainToolsImage
    ) + $tool + $Hosts
    Invoke-Native -FilePath 'docker' -Arguments $arguments
}

# Sync-CanonicalTlsSecret 将同一份 canonical 证书写入显式目标 Secret,不产生第二份证书材料。
function Sync-CanonicalTlsSecret {
    param(
        [Parameter(Mandatory = $true)][string]$Context,
        [Parameter(Mandatory = $true)][string]$Namespace,
        [Parameter(Mandatory = $true)][string]$Name,
        [string]$KubeconfigPath,
        [switch]$CreateNamespace
    )

    $OutputEncoding = [Text.UTF8Encoding]::new($false)
    $kubeArgs = @('--context', $Context, '--request-timeout=30s')
    if ($KubeconfigPath) { $kubeArgs = @('--kubeconfig', $KubeconfigPath) + $kubeArgs }
    if ($CreateNamespace) {
        $namespaceYaml = & kubectl @kubeArgs create namespace $Namespace --dry-run=client -o yaml
        if ($LASTEXITCODE -ne 0) {
            throw "生成 TLS 目标 namespace YAML 失败: $Context/$Namespace"
        }
        $namespaceYaml | kubectl @kubeArgs apply -f -
        if ($LASTEXITCODE -ne 0) { throw "写入 TLS 目标 namespace 失败: $Context/$Namespace" }
    }

    $secretYaml = & kubectl @kubeArgs -n $Namespace create secret tls $Name --cert=$registryCAPath --key=$registryKeyPath --dry-run=client -o yaml
    if ($LASTEXITCODE -ne 0) {
        throw "生成 canonical TLS Secret YAML 失败: $Context/$Namespace/$Name"
    }
    $secretYaml | kubectl @kubeArgs apply -f -
    if ($LASTEXITCODE -ne 0) { throw "写入 canonical TLS Secret 失败: $Context/$Namespace/$Name" }
}

# Get-Kind 确保使用项目固定并经过 SHA256 校验的 Kind 二进制。
function Get-Kind {
    $kindDirectory = Split-Path -Parent $kindPath
    New-Item -ItemType Directory -Force -Path $kindDirectory | Out-Null

    $valid = $false
    if (Test-Path -LiteralPath $kindPath) {
        $valid = (Get-FileHash -LiteralPath $kindPath -Algorithm SHA256).Hash.ToLowerInvariant() -eq $kindSha256
    }
    if (-not $valid) {
        $downloadPath = "$kindPath.download"
        Invoke-Native -FilePath "curl.exe" -Arguments @(
            "-fL", "--retry", "5", "--retry-delay", "2", "--retry-all-errors",
            "--connect-timeout", "30", "--max-time", "600", "--continue-at", "-",
            "--output", $downloadPath, $kindDownloadUrl
        )
        $actual = (Get-FileHash -LiteralPath $downloadPath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actual -ne $kindSha256) {
            Remove-Item -LiteralPath $downloadPath -Force
            throw "Kind SHA256 校验失败: expected=$kindSha256 actual=$actual"
        }
        Move-Item -LiteralPath $downloadPath -Destination $kindPath -Force
    }
    return $kindPath
}

# Assert-RequiredFiles 在改变集群前确认镜像认证、TLS 与固定配置完整。
function Assert-RequiredFiles {
    foreach ($path in @($kindConfigPath, $ciliumValuesPath, $trustedPolicyPath, $healthPolicyPath, $ingressNamespacePath, $ingressPolicyPath, $edgeManifestPath, $digestLockPath, $registryCAPath, $registryKeyPath, $composeEnvPath)) {
        if (-not (Test-Path -LiteralPath $path)) {
            throw "缺少 Cilium 集群前置文件: $path"
        }
    }
    Invoke-Native -FilePath "docker" -Arguments @("info", "--format", "{{.ServerVersion}}")
    Invoke-Native -FilePath "kubectl" -Arguments @("version", "--client")
}

# Assert-DependencyRegistry 确认外部 Harbor 的工作负载和 canonical HTTPS 入口可用。
function Assert-DependencyRegistry {
    Invoke-Native -FilePath "kubectl" -Arguments @("--context", $DependencyContext, "-n", "harbor", "rollout", "status", "deployment/harbor-core", "--timeout=120s")
    Invoke-Native -FilePath "kubectl" -Arguments @("--context", $DependencyContext, "-n", "harbor", "rollout", "status", "deployment/harbor-registry", "--timeout=120s")

    # Harbor Ingress 在 Pod 滚动完成后还可能需要短暂时间恢复本机 443 转发；
    # 使用直连和有界重试，避免把一次瞬时 503 当成永久依赖故障。
    $deadline = (Get-Date).AddSeconds(180)
    $statusCode = ""
    do {
        # PowerShell 7 may promote native stderr to a terminating error even when
        # the process exit code is handled; keep the bounded retry loop intact.
        try {
            $statusCode = [string](& curl.exe --noproxy "*" --cacert $registryCAPath -sS -o NUL -w "%{http_code}" --connect-timeout 3 --max-time 10 "https://$registryHost/v2/" 2>$null)
            $curlExitCode = $LASTEXITCODE
        }
        catch {
            $statusCode = ""
            $curlExitCode = 1
        }
        if ($curlExitCode -eq 0 -and $statusCode.Trim() -eq "401") {
            return
        }
        if ((Get-Date) -ge $deadline) {
            throw "外部 Harbor 健康检查失败: http=$($statusCode.Trim()) curl_exit=$curlExitCode"
        }
        Start-Sleep -Seconds 2
    } while ($true)
}

# Resume-ClusterNodes 固定 Kind 节点的 Docker 重启策略,并恢复仍存在但已停止的节点。
function Resume-ClusterNodes {
    $nodes = @(& docker ps -a --filter "label=io.x-k8s.kind.cluster=$ClusterName" --format "{{.Names}}")
    if ($LASTEXITCODE -ne 0 -or $nodes.Count -eq 0) {
        throw "无法读取 Kind 集群 $ClusterName 的节点容器"
    }

    foreach ($node in $nodes) {
        Invoke-Native -FilePath "docker" -Arguments @("update", "--restart", "unless-stopped", $node)
        $stateRaw = [string](& docker inspect --format "{{json .State}}" $node)
        if ($LASTEXITCODE -ne 0) {
            throw "读取 Kind 节点 $node 状态失败"
        }
        try {
            $state = $stateRaw | ConvertFrom-Json
        } catch {
            throw "解析 Kind 节点 $node 状态失败: $($_.Exception.Message)"
        }
        if ($state.Paused) {
            Invoke-Native -FilePath "docker" -Arguments @("unpause", $node)
        } elseif (-not $state.Running) {
            Invoke-Native -FilePath "docker" -Arguments @("start", $node)
        }
    }
}

function Assert-ClusterNodeImages {
    param([switch]$AllowMissing)

    $kind = Get-Kind
    if ($AllowMissing) {
        $clusters = @(& $kind get clusters)
        if ($LASTEXITCODE -ne 0) { throw 'Could not read existing Kind clusters' }
        if ($clusters -notcontains $ClusterName) { return }
    }
    $nodes = @(& $kind get nodes --name $ClusterName)
    if ($LASTEXITCODE -ne 0 -or $nodes.Count -eq 0) { throw 'Could not read the selected Kind cluster nodes' }
    Assert-ChaimirKindNodeImage -Image $nodeImage -Nodes $nodes -ClusterName $ClusterName
}

# Invoke-GvisorRuntimeReconcile is the single lifecycle owner for node runtime readiness.
function Invoke-GvisorRuntimeReconcile {
    param([switch]$CheckOnly, [switch]$RunPodProbe)

    if ($CheckOnly) {
        $nodeStates = @(Get-ChaimirGvisorNodeState -KubectlArguments $runtimeKubectlArgs)
        Assert-ChaimirGvisorRuntimeClass -KubectlArguments $runtimeKubectlArgs
        foreach ($nodeState in $nodeStates) {
            if ($nodeState.Labels.'chaimir.io/runtime-gvisor' -cne 'true') {
                throw "$($nodeState.Name) is not marked as a verified gVisor node"
            }
            Invoke-Native -FilePath 'powershell.exe' -Arguments @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File',
                (Join-Path $deployRoot 'scripts/gvisor-runtime.ps1'), '-Node', $nodeState.Name, '-ClusterName', $ClusterName, '-CheckOnly')
        }
        if ($RunPodProbe) {
            $workspaceImage = Resolve-ChaimirLockedImageReference $digestItems $registryHost 'tool/workspace'
            Invoke-ChaimirGvisorKernelProbe -KubectlArguments $runtimeKubectlArgs -Nodes @($nodeStates | ForEach-Object Name) -WorkspaceImage $workspaceImage
        }
        return
    }

    Invoke-Native -FilePath 'kubectl' -Arguments ($runtimeKubectlArgs + @('label', 'node', '--all', 'chaimir.io/runtime-gvisor-'))
    try {
        $nodeStates = @(Get-ChaimirGvisorNodeState -KubectlArguments $runtimeKubectlArgs)
        foreach ($nodeState in $nodeStates) {
            $scriptArgs = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', (Join-Path $deployRoot 'scripts/gvisor-runtime.ps1'), '-Node', $nodeState.Name, '-ClusterName', $ClusterName)
            Invoke-Native -FilePath 'powershell.exe' -Arguments $scriptArgs
        }
        Invoke-Native -FilePath 'kubectl' -Arguments ($runtimeKubectlArgs + @('apply', '-k', (Join-Path $deployRoot 'components/gvisor')))
        Assert-ChaimirGvisorRuntimeClass -KubectlArguments $runtimeKubectlArgs
        $workspaceImage = Resolve-ChaimirLockedImageReference $digestItems $registryHost 'tool/workspace'
        Invoke-ChaimirGvisorKernelProbe -KubectlArguments $runtimeKubectlArgs -Nodes @($nodeStates | ForEach-Object Name) -WorkspaceImage $workspaceImage
        foreach ($nodeState in $nodeStates) {
            Invoke-Native -FilePath 'kubectl' -Arguments ($runtimeKubectlArgs + @('label', 'node', $nodeState.Name, 'chaimir.io/runtime-gvisor=true', '--overwrite'))
        }
    } catch {
        $repairFailure = $_.Exception.Message
        try {
            Invoke-Native -FilePath 'kubectl' -Arguments ($runtimeKubectlArgs + @('label', 'node', '--all', 'chaimir.io/runtime-gvisor-'))
        } catch {
            throw "$repairFailure; gVisor readiness-label cleanup failed: $($_.Exception.Message)"
        }
        throw
    }
}

function New-ClusterNodes([string]$Kind) {
    $engine = $env:DOCKER_HOST
    if ([string]::IsNullOrWhiteSpace($engine)) {
        $result = Invoke-ChaimirDocker -Arguments @('context', 'inspect', '--format', '{{.Endpoints.docker.Host}}') -TimeoutSeconds 30
        if ($result.Code -ne 0 -or [string]::IsNullOrWhiteSpace($result.Text)) { throw 'Could not resolve the Kind Docker engine' }
        $engine = $result.Text.Trim()
    }
    $originalHost = $env:DOCKER_HOST
    $originalConfig = $env:DOCKER_CONFIG
    $originalContext = $env:DOCKER_CONTEXT
    try {
        $env:DOCKER_HOST = $engine
        $env:DOCKER_CONFIG = Split-Path -Parent $dockerConfigPath
        $env:DOCKER_CONTEXT = $null
        Invoke-Native -FilePath 'docker' -Arguments @('pull', $nodeImage)
        Invoke-Native -FilePath $Kind -Arguments @('create', 'cluster', '--name', $ClusterName, '--config', $kindConfigPath, '--image', $nodeImage, '--kubeconfig', $runtimeKubeconfigPath)
    } finally {
        $env:DOCKER_HOST = $originalHost
        $env:DOCKER_CONFIG = $originalConfig
        $env:DOCKER_CONTEXT = $originalContext
    }
}

# Ensure-Cluster 在恢复或修改节点前确认正式镜像身份;不迁移旧节点数据。
function Ensure-Cluster {
    param([switch]$RequireExisting)

    $kind = Get-Kind
    $clusters = @(& $kind get clusters)
    if ($LASTEXITCODE -ne 0) {
        throw "读取 Kind 集群失败"
    }
    $existing = $clusters -contains $ClusterName
    if (-not $existing) {
        if ($RequireExisting) {
            throw "Kind 集群 $ClusterName 不存在;请先执行 make dev-up 完成首次引导"
        }
        New-ClusterNodes -Kind $kind
    }
    Assert-ClusterNodeImages
    Resume-ClusterNodes
    if ($existing) {
        Invoke-Native -FilePath $kind -Arguments @("export", "kubeconfig", "--name", $ClusterName, "--kubeconfig", $runtimeKubeconfigPath)
    }
    Wait-KubernetesApi
}

# Wait-KubernetesApi 在节点运行时重启后等待控制面恢复,避免后续步骤与 API 重连竞争。
function Wait-KubernetesApi {
    $deadline = (Get-Date).AddSeconds(120)
    do {
        $previousErrorActionPreference = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        & kubectl @runtimeKubectlArgs --request-timeout=30s get --raw=/readyz 2>$null | Out-Null
        $readyExitCode = $LASTEXITCODE
        $ErrorActionPreference = $previousErrorActionPreference
        if ($readyExitCode -eq 0) {
            return
        }
        Start-Sleep -Seconds 2
    } while ((Get-Date) -lt $deadline)

    throw "Kubernetes API 在节点运行时重启后未恢复"
}

# Approve-KubeletServingCertificates 仅批准受控 Kind 节点提交且 SAN 匹配的 kubelet 服务证书。
# Docker 重启后 Kind 节点可能重新分配 InternalIP;身份正确但 SAN 仍指向旧地址的未批准 CSR
# 可以安全清理,而主体或组不匹配的请求必须继续拒绝。
function Approve-KubeletServingCertificates {
    $kind = Get-Kind
    $nodes = @(& $kind get nodes --name $ClusterName)
    if ($LASTEXITCODE -ne 0 -or $nodes.Count -eq 0) {
        throw "无法读取 kubelet 服务证书的目标节点"
    }

    New-Item -ItemType Directory -Force -Path $tmpRoot | Out-Null
    $controlPlane = "$ClusterName-control-plane"
    $approvedNodes = [System.Collections.Generic.HashSet[string]]::new()
    $staleCsrNames = [System.Collections.Generic.List[string]]::new()
    $nodeIPs = @{}
    foreach ($node in $nodes) {
        $nodeRaw = & kubectl @runtimeKubectlArgs --request-timeout=30s get node $node -o json
        if ($LASTEXITCODE -ne 0) {
            throw "读取 $node 失败"
        }
        $nodeState = $nodeRaw | ConvertFrom-Json
        $nodeIP = [string]($nodeState.status.addresses | Where-Object { $_.type -eq "InternalIP" } | Select-Object -First 1 -ExpandProperty address)
        if ($nodeIP -notmatch '^([0-9]{1,3}\.){3}[0-9]{1,3}$') {
            throw "无法读取 $node 的 InternalIP"
        }
        $nodeIPs[$node] = $nodeIP
    }

    $deadline = (Get-Date).AddSeconds(180)
    do {
        $csrRaw = & kubectl @runtimeKubectlArgs --request-timeout=30s get certificatesigningrequests -o json
        if ($LASTEXITCODE -ne 0) {
            throw "读取 kubelet 服务证书请求失败"
        }
        $csrList = $csrRaw | ConvertFrom-Json
        foreach ($csr in $csrList.items) {
            # 期限覆盖积压请求的遍历,不等整批处理完后才检查超时。
            if ((Get-Date) -ge $deadline) { break }
            $conditions = @($csr.status.conditions | Where-Object { $null -ne $_ })
            if ($csr.spec.signerName -ne "kubernetes.io/kubelet-serving" -or $conditions.Count -gt 0) {
                continue
            }

            $node = [string]$csr.spec.username -replace '^system:node:', ''
            if ($csr.spec.username -ne "system:node:$node" -or $nodes -notcontains $node -or $csr.spec.groups -notcontains "system:nodes") {
                throw "拒绝身份不匹配的 kubelet 服务证书请求: csr=$($csr.metadata.name) user=$($csr.spec.username)"
            }

            $nodeIP = $nodeIPs[$node]

            $csrPath = Join-Path $tmpRoot "$($csr.metadata.name).pem"
            [System.IO.File]::WriteAllBytes($csrPath, [Convert]::FromBase64String([string]$csr.spec.request))
            $requestDetails = @()
            $requestCopied = $false
            try {
                Invoke-Native -FilePath "docker" -Arguments @("cp", $csrPath, "${controlPlane}:/root/kubelet-serving.pem")
                $requestCopied = $true
                $requestDetails = @(& docker exec $controlPlane openssl req -in /root/kubelet-serving.pem -noout -subject -text)
                if ($LASTEXITCODE -ne 0) {
                    throw "解析 $node 的 kubelet 服务证书请求失败"
                }
            } finally {
                if ($requestCopied) {
                    Invoke-Native -FilePath "docker" -Arguments @("exec", $controlPlane, "rm", "-f", "/root/kubelet-serving.pem")
                }
            }

            $details = $requestDetails -join "`n"
            $subjectMatches = $details -match "CN\s*=\s*system:node:$([Regex]::Escape($node))(?=\s|,|$)"
            $organizationMatches = $details -match 'O\s*=\s*system:nodes(?=\s|,|$)'
            $dnsNames = @([Regex]::Matches($details, 'DNS:([^,\s]+)') | ForEach-Object { $_.Groups[1].Value })
            $ipAddresses = @([Regex]::Matches($details, 'IP Address:([0-9A-Fa-f:.]+)') | ForEach-Object { $_.Groups[1].Value })
            $canonicalSan = $subjectMatches -and $organizationMatches -and
                $dnsNames.Count -eq 1 -and $dnsNames[0] -eq $node -and
                $ipAddresses.Count -eq 1 -and $ipAddresses[0] -eq $nodeIP
            $allIpv4 = $ipAddresses.Count -gt 0 -and
                @($ipAddresses | Where-Object { $_ -match '^([0-9]{1,3}\.){3}[0-9]{1,3}$' }).Count -eq $ipAddresses.Count
            $staleSan = $subjectMatches -and $organizationMatches -and
                $dnsNames.Count -eq 1 -and $dnsNames[0] -eq $node -and
                $allIpv4 -and -not $canonicalSan

            if ($canonicalSan) {
                Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("certificate", "approve", $csr.metadata.name))
                continue
            }
            if ($staleSan) {
                [void]$staleCsrNames.Add([string]$csr.metadata.name)
                Write-Output "清理 SAN 已过期的 kubelet 服务证书请求: csr=$($csr.metadata.name) node=$node old_san_ip=$($ipAddresses -join ',') current_ip=$nodeIP"
                continue
            }

            throw "拒绝 SAN 或主体不匹配的 kubelet 服务证书请求: csr=$($csr.metadata.name) node=$node ip=$nodeIP"
        }

        if ($staleCsrNames.Count -gt 0) {
            # 分批传递已核验的名称,避免积压证书请求超过 Windows 原生命令行长度。
            for ($csrOffset = 0; $csrOffset -lt $staleCsrNames.Count; $csrOffset += 20) {
                $csrLast = [Math]::Min($csrOffset + 19, $staleCsrNames.Count - 1)
                $deleteArgs = $runtimeKubectlArgs + @("delete", "certificatesigningrequests") + @($staleCsrNames[$csrOffset..$csrLast]) + @("--ignore-not-found=true")
                Invoke-Native -FilePath "kubectl" -Arguments $deleteArgs
            }
            $staleCsrNames.Clear()
        }

        # 批准请求不等于节点安装了新证书,就绪仅来自本轮实际证书验证。
        $approvedNodes.Clear()
        foreach ($node in $nodes) {
            $certDetails = @(& docker exec $node openssl x509 -in /var/lib/kubelet/pki/kubelet-server-current.pem -noout -subject -text -checkend 0 2>$null)
            $certExitCode = $LASTEXITCODE
            if ($certExitCode -eq 0) {
                $certText = $certDetails -join "`n"
                $certDnsNames = @([Regex]::Matches($certText, 'DNS:([^,\s]+)') | ForEach-Object { $_.Groups[1].Value })
                $certIpAddresses = @([Regex]::Matches($certText, 'IP Address:([0-9A-Fa-f:.]+)') | ForEach-Object { $_.Groups[1].Value })
                $certSubjectMatches = $certText -match "CN\s*=\s*system:node:$([Regex]::Escape($node))(?=\s|,|$)"
                $certOrganizationMatches = $certText -match 'O\s*=\s*system:nodes(?=\s|,|$)'
                $certCanonical = $certSubjectMatches -and $certOrganizationMatches -and
                    $certDnsNames.Count -eq 1 -and $certDnsNames[0] -eq $node -and
                    $certIpAddresses.Count -eq 1 -and $certIpAddresses[0] -eq $nodeIPs[$node]
            } else {
                $certCanonical = $false
            }
            if ($certCanonical) {
                [void]$approvedNodes.Add($node)
            }
        }
        if ($approvedNodes.Count -eq $nodes.Count) {
            return
        }
        Start-Sleep -Seconds 2
    } while ((Get-Date) -lt $deadline)

    throw "kubelet 服务证书未覆盖全部节点: expected=$($nodes.Count) actual=$($approvedNodes.Count)"
}

function Assert-RegistryNodeConfig([string]$Node) {
    $result = Invoke-ChaimirDocker -Arguments @('exec', $Node, 'containerd', 'config', 'dump')
    $registry = [regex]::Match($result.Text,
        '(?ms)^[ \t]*\[plugins\.[''""]io\.containerd\.cri\.v1\.images[''""]\.registry\]\r?\n(?<settings>.*?)(?=^[ \t]*\[|\z)')
    $path = [regex]::Match($registry.Groups['settings'].Value,
        '(?m)^[ \t]*config_path[ \t]*=[ \t]*[''""](?<path>[^''""]+)[''""][ \t]*\r?$')
    if ($result.Code -ne 0 -or -not $path.Success -or $path.Groups['path'].Value -cne '/etc/containerd/certs.d') {
        throw "$Node 的 CRI registry config_path 必须显式为 /etc/containerd/certs.d；请核对 Kind 节点配置"
    }
}

# Configure-RegistryOnNodes 为每个 Kind 节点配置 canonical Harbor 的 split-DNS、CA 与 containerd hosts。
function Configure-RegistryOnNodes {
    $kind = Get-Kind
    $nodes = @(& $kind get nodes --name $ClusterName)
    if ($LASTEXITCODE -ne 0 -or $nodes.Count -eq 0) {
        throw "未找到 Kind 节点"
    }

    New-Item -ItemType Directory -Force -Path $tmpRoot | Out-Null
    $hostsPath = Join-Path $tmpRoot "registry-hosts.toml"
    $hostsContent = @"
server = "https://$registryHost"

[host."https://$registryHost"]
  capabilities = ["pull", "resolve"]
  ca = ["/etc/containerd/certs.d/$registryHost/ca.crt"]
"@
    Write-Utf8NoBom -Path $hostsPath -Content $hostsContent

    # Docker 会在 Kind 节点容器重启时重建 /etc/hosts,因此由 containerd 每次启动前恢复 canonical Harbor 映射。
    $registryHostsScriptPath = Join-Path $tmpRoot "chaimir-registry-hosts"
    $registryHostsScriptContent = @'
#!/bin/sh
set -eu

gateway="$(getent ahostsv4 host.docker.internal | awk 'NR == 1 { print $1 }')"
case "$gateway" in
    ''|*[!0-9.]*)
        echo "无法解析有效的 host.docker.internal IPv4 地址" >&2
        exit 1
        ;;
esac

temporary_hosts="$(mktemp)"
trap 'rm -f "$temporary_hosts"' EXIT
awk '!/[[:space:]]__REGISTRY_HOST__([[:space:]]|$)/' /etc/hosts >"$temporary_hosts"
printf '%s\t%s\n' "$gateway" '__REGISTRY_HOST__' >>"$temporary_hosts"
cat "$temporary_hosts" >/etc/hosts
'@
    Write-Utf8NoBom -Path $registryHostsScriptPath -Content ($registryHostsScriptContent.Replace("__REGISTRY_HOST__", $registryHost))

    foreach ($node in $nodes) {
        Assert-RegistryNodeConfig $node
        $gatewayLines = @(& docker exec $node getent ahostsv4 host.docker.internal)
        if ($LASTEXITCODE -ne 0 -or $gatewayLines.Count -eq 0) {
            throw "$node 无法解析 host.docker.internal"
        }
        $gateway = (($gatewayLines[0] -split '\s+')[0]).Trim()
        if ($gateway -notmatch '^([0-9]{1,3}\.){3}[0-9]{1,3}$') {
            throw "$node 返回了非法宿主机网关: $gateway"
        }

        Invoke-Native -FilePath "docker" -Arguments @("exec", $node, "mkdir", "-p", "/etc/containerd/certs.d/$registryHost")
        Invoke-Native -FilePath "docker" -Arguments @("cp", $registryCAPath, "${node}:/etc/containerd/certs.d/$registryHost/ca.crt")
        Invoke-Native -FilePath "docker" -Arguments @("cp", $hostsPath, "${node}:/etc/containerd/certs.d/$registryHost/hosts.toml")
        Invoke-Native -FilePath "docker" -Arguments @("cp", $registryHostsScriptPath, "${node}:/usr/local/sbin/chaimir-registry-hosts")
        Invoke-Native -FilePath "docker" -Arguments @("exec", $node, "chmod", "0755", "/usr/local/sbin/chaimir-registry-hosts")

        $nodeEnvironment = @(& docker inspect $node --format '{{range .Config.Env}}{{println .}}{{end}}')
        if ($LASTEXITCODE -ne 0) {
            throw "读取 $node 的代理环境失败"
        }
        $noProxyLine = [string]($nodeEnvironment | Where-Object { $_ -like "NO_PROXY=*" } | Select-Object -First 1)
        $noProxyEntries = [System.Collections.Generic.List[string]]::new()
        foreach ($entry in @((($noProxyLine -replace '^NO_PROXY=', '') -split ','))) {
            if (-not [string]::IsNullOrWhiteSpace($entry) -and -not $noProxyEntries.Contains($entry.Trim())) {
                $noProxyEntries.Add($entry.Trim())
            }
        }
        # canonical Harbor 由节点 split-DNS 直连宿主入口,不能经过宿主公网代理。
        foreach ($entry in @($registryHost, ".chaimir.io")) {
            if (-not $noProxyEntries.Contains($entry)) {
                $noProxyEntries.Add($entry)
            }
        }

        # Kind 节点继承的 127.0.0.1/localhost 代理指向节点自身,必须改写为 Docker 的宿主网关名称。
        # 非回环代理保持原值;未配置代理时让节点直接访问固定上游仓库。
        $serviceProxyValues = [ordered]@{}
        foreach ($proxyName in @("HTTP_PROXY", "HTTPS_PROXY")) {
            $proxyLine = [string]($nodeEnvironment | Where-Object { $_ -like "$proxyName=*" } | Select-Object -First 1)
            if ([string]::IsNullOrWhiteSpace($proxyLine)) {
                continue
            }
            $proxyValue = ($proxyLine -replace "^$proxyName=", '').Trim()
            if ([string]::IsNullOrWhiteSpace($proxyValue)) {
                continue
            }
            try {
                $proxyBuilder = [System.UriBuilder]::new($proxyValue)
            } catch {
                throw "$node 继承了非法 $proxyName 地址: $proxyValue"
            }
            if ($proxyBuilder.Host -in @("127.0.0.1", "localhost", "::1")) {
                $proxyBuilder.Host = "host.docker.internal"
                $proxyValue = $proxyBuilder.Uri.AbsoluteUri.TrimEnd('/')
            }
            $serviceProxyValues[$proxyName] = $proxyValue
        }

        $noProxy = $noProxyEntries -join ','
        $dropInPath = Join-Path $tmpRoot "${node}-containerd-registry.conf"
        $dropInLines = [System.Collections.Generic.List[string]]::new()
        $dropInLines.Add("[Service]")
        $dropInLines.Add("ExecStartPre=/usr/local/sbin/chaimir-registry-hosts")
        $dropInLines.Add("Environment=`"NO_PROXY=$noProxy`"")
        $dropInLines.Add("Environment=`"no_proxy=$noProxy`"")
        foreach ($proxyName in $serviceProxyValues.Keys) {
            $proxyValue = $serviceProxyValues[$proxyName]
            $dropInLines.Add("Environment=`"$proxyName=$proxyValue`"")
            $dropInLines.Add("Environment=`"$($proxyName.ToLowerInvariant())=$proxyValue`"")
        }
        $dropInContent = ($dropInLines -join "`n") + "`n"
        Write-Utf8NoBom -Path $dropInPath -Content $dropInContent
        Invoke-Native -FilePath "docker" -Arguments @("exec", $node, "mkdir", "-p", "/etc/systemd/system/containerd.service.d")
        Invoke-Native -FilePath "docker" -Arguments @("cp", $dropInPath, "${node}:/etc/systemd/system/containerd.service.d/chaimir-registry.conf")
        Invoke-Native -FilePath "docker" -Arguments @("exec", $node, "systemctl", "daemon-reload")
        Invoke-Native -FilePath "docker" -Arguments @("exec", $node, "systemctl", "restart", "containerd")

        $resolved = @(& docker exec $node getent ahostsv4 $registryHost)
        if ($LASTEXITCODE -ne 0 -or $resolved.Count -eq 0 -or (($resolved[0] -split '\s+')[0]).Trim() -ne $gateway) {
            throw "$node 的 $registryHost split-DNS 未指向宿主机网关"
        }
        $serviceEnvironment = @(& docker exec $node systemctl show containerd --property=Environment)
        if ($LASTEXITCODE -ne 0 -or ($serviceEnvironment -join "`n") -notmatch [Regex]::Escape($registryHost)) {
            throw "$node 的 containerd 未配置 Harbor 代理旁路"
        }
        if (($serviceEnvironment -join "`n") -match '(?i)(?:HTTP|HTTPS)_PROXY=https?://(?:127\.0\.0\.1|localhost|\[?::1\]?):') {
            throw "$node 的 containerd 仍引用节点回环代理"
        }
    }

    Sync-RegistryPullSecrets
}

# Sync-RegistryPullSecrets 将当前受控 Harbor 凭据同步到所有运行集群工具命名空间。
function Sync-RegistryPullSecrets {
    Wait-KubernetesApi
    foreach ($namespace in @("kube-system", "ingress-nginx", "cosign-system")) {
        # 使用 kubectl 原生忽略 NotFound,按资源输出判断是否需要创建,避免 Windows PowerShell 的原生 stderr/退出码差异。
        $namespaceResource = @(& kubectl @runtimeKubectlArgs --request-timeout=30s get namespace $namespace --ignore-not-found=true -o name)
        if ($LASTEXITCODE -ne 0) {
            throw "探测 namespace $namespace 失败"
        }
        $projection = @{}
        if ($namespaceResource.Count -eq 0) {
            if ($namespace -eq 'ingress-nginx') {
                $projection.NamespaceManifestPath = $ingressNamespacePath
            } else {
                Invoke-Native -FilePath 'kubectl' -Arguments ($runtimeKubectlArgs + @('create', 'namespace', $namespace))
            }
        }
        Sync-HarborPullSecrets -CredentialPath $dockerConfigPath -Context $runtimeContext -KubeconfigPath $runtimeKubeconfigPath -Namespaces $namespace @projection
    }
}

# Restore-RegistryOnNodes 恢复节点重启后动态 hosts 映射,不改配置也不重启 containerd。
function Restore-RegistryOnNodes {
    $kind = Get-Kind
    $nodes = @(& $kind get nodes --name $ClusterName)
    if ($LASTEXITCODE -ne 0 -or $nodes.Count -eq 0) {
        throw "未找到可恢复的 Kind 节点"
    }

    $canonicalCaHash = (Get-FileHash -LiteralPath $registryCAPath -Algorithm SHA256).Hash.ToLowerInvariant()

    foreach ($node in $nodes) {
        Assert-RegistryNodeConfig $node
        foreach ($requiredPath in @(
            "/etc/containerd/certs.d/$registryHost/ca.crt",
            "/etc/containerd/certs.d/$registryHost/hosts.toml",
            "/usr/local/sbin/chaimir-registry-hosts",
            "/etc/systemd/system/containerd.service.d/chaimir-registry.conf"
        )) {
            & docker exec $node test -s $requiredPath 2>$null
            if ($LASTEXITCODE -ne 0) {
                throw "$node 缺少已引导的 registry 配置 $requiredPath;请执行 make dev-up 修复集群基线"
            }
        }

        $nodeCaHash = ((& docker exec $node sha256sum "/etc/containerd/certs.d/$registryHost/ca.crt") -split '\s+')[0].Trim().ToLowerInvariant()
        if ($LASTEXITCODE -ne 0 -or $nodeCaHash -notmatch '^[0-9a-f]{64}$') {
            throw "$node 无法读取 registry canonical CA 摘要"
        }
        if ($nodeCaHash -ne $canonicalCaHash) {
            # 节点证书文件可能在宿主 TLS 轮换后仍保留旧内容;同步受控证书并重启 containerd 使新 CA 立即生效。
            Invoke-Native -FilePath "docker" -Arguments @("cp", $registryCAPath, "${node}:/etc/containerd/certs.d/$registryHost/ca.crt")
            Invoke-Native -FilePath "docker" -Arguments @("exec", $node, "systemctl", "restart", "containerd")
        }

        Invoke-Native -FilePath "docker" -Arguments @("exec", $node, "/usr/local/sbin/chaimir-registry-hosts")
        & docker exec $node systemctl is-active --quiet containerd
        if ($LASTEXITCODE -ne 0) {
            throw "$node 的 containerd 未运行"
        }

        $gatewayLines = @(& docker exec $node getent ahostsv4 host.docker.internal)
        $gatewayExitCode = $LASTEXITCODE
        $resolvedLines = @(& docker exec $node getent ahostsv4 $registryHost)
        $resolvedExitCode = $LASTEXITCODE
        if ($gatewayExitCode -ne 0 -or $resolvedExitCode -ne 0 -or $gatewayLines.Count -eq 0 -or $resolvedLines.Count -eq 0) {
            throw "$node 无法解析 canonical Harbor 或宿主机网关"
        }
        $gateway = (($gatewayLines[0] -split '\s+')[0]).Trim()
        $resolved = (($resolvedLines[0] -split '\s+')[0]).Trim()
        if ($gateway -notmatch '^([0-9]{1,3}\.){3}[0-9]{1,3}$' -or $resolved -ne $gateway) {
            throw "$node 的 $registryHost 未解析到当前宿主机网关"
        }

        $serviceEnvironment = @(& docker exec $node systemctl show containerd --property=Environment)
        if ($LASTEXITCODE -ne 0 -or ($serviceEnvironment -join "`n") -notmatch [Regex]::Escape($registryHost)) {
            throw "$node 的 containerd 未保留 Harbor 代理旁路"
        }
        if (($serviceEnvironment -join "`n") -match '(?i)(?:HTTP|HTTPS)_PROXY=https?://(?:127\.0\.0\.1|localhost|\[?::1\]?):') {
            throw "$node 的 containerd 仍引用节点回环代理"
        }
    }

    Sync-RegistryPullSecrets
}

# Configure-RegistryPodDns 为集群 Pod 配置 canonical Harbor split-DNS,并用真实 Pod 解析验证结果。
function Configure-RegistryPodDns {
    $kind = Get-Kind
    $nodes = @(& $kind get nodes --name $ClusterName)
    if ($LASTEXITCODE -ne 0 -or $nodes.Count -eq 0) {
        throw "无法为 Pod DNS 读取 Kind 节点"
    }

    $gatewayLines = @(& docker exec $nodes[0] getent ahostsv4 host.docker.internal)
    if ($LASTEXITCODE -ne 0 -or $gatewayLines.Count -eq 0) {
        throw "$($nodes[0]) 无法解析 host.docker.internal"
    }
    $gateway = (($gatewayLines[0] -split '\s+')[0]).Trim()
    if ($gateway -notmatch '^([0-9]{1,3}\.){3}[0-9]{1,3}$') {
        throw "Pod DNS 收到非法宿主机网关: $gateway"
    }

    $corefile = (& kubectl @runtimeKubectlArgs --request-timeout=30s -n kube-system get configmap coredns -o 'jsonpath={.data.Corefile}') -join "`n"
    if ($LASTEXITCODE -ne 0 -or [string]::IsNullOrWhiteSpace($corefile)) {
        throw "读取 CoreDNS Corefile 失败"
    }
    $managedPattern = '(?ms)^[ \t]*# BEGIN CHAIMIR REGISTRY SPLIT DNS\r?\n.*?^[ \t]*# END CHAIMIR REGISTRY SPLIT DNS\r?\n?'
    $withoutManagedBlock = [Regex]::Replace($corefile, $managedPattern, '')
    $managedBlock = @"
    # BEGIN CHAIMIR REGISTRY SPLIT DNS
    hosts {
        $gateway $registryHost
        fallthrough
    }
    # END CHAIMIR REGISTRY SPLIT DNS
"@
    $updatedCorefile = [Regex]::Replace(
        $withoutManagedBlock,
        '(?m)^(\.:53\s*\{)\s*$',
        { param($match) $match.Groups[1].Value + "`n" + $managedBlock },
        1
    )
    if ($updatedCorefile -eq $withoutManagedBlock) {
        throw "CoreDNS Corefile 缺少主 zone,无法写入 Harbor split-DNS"
    }

    if ($updatedCorefile -ne $corefile) {
        $patch = @{ data = @{ Corefile = $updatedCorefile } } | ConvertTo-Json -Compress
        $coreDnsPatchPath = Join-Path $tmpRoot "coredns-registry-patch.json"
        Write-Utf8NoBom -Path $coreDnsPatchPath -Content $patch
        Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("-n", "kube-system", "patch", "configmap", "coredns", "--type=merge", "--patch-file", $coreDnsPatchPath))
        Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("-n", "kube-system", "rollout", "restart", "deployment/coredns"))
    }
    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("-n", "kube-system", "rollout", "status", "deployment/coredns", "--timeout=180s"))

    $checkPod = "chaimir-registry-dns-check"
    $checkPodPath = Join-Path $tmpRoot "registry-dns-check.json"
    $checkPodManifest = [ordered]@{
        apiVersion = "v1"
        kind = "Pod"
        metadata = @{ name = $checkPod; namespace = "kube-system"; labels = @{ "app.kubernetes.io/part-of" = "chaimir" } }
        spec = [ordered]@{
            restartPolicy = "Never"
            automountServiceAccountToken = $false
            imagePullSecrets = @(@{ name = $imagePullSecret })
            securityContext = @{ runAsNonRoot = $true; seccompProfile = @{ type = "RuntimeDefault" } }
            containers = @([ordered]@{
                name = "dns-check"
                image = $chainToolsImage
                imagePullPolicy = "IfNotPresent"
                command = @("sh", "-c", "getent ahostsv4 $registryHost")
                resources = @{ requests = @{ cpu = "10m"; memory = "16Mi" }; limits = @{ cpu = "100m"; memory = "64Mi" } }
                securityContext = @{ allowPrivilegeEscalation = $false; readOnlyRootFilesystem = $true; capabilities = @{ drop = @("ALL") } }
            })
        }
    }
    Write-Utf8NoBom -Path $checkPodPath -Content ($checkPodManifest | ConvertTo-Json -Depth 20)
    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("-n", "kube-system", "delete", "pod", $checkPod, "--ignore-not-found=true", "--wait=true"))
    try {
        Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("apply", "-f", $checkPodPath))
        Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("-n", "kube-system", "wait", "--for=jsonpath={.status.phase}=Succeeded", "pod/$checkPod", "--timeout=120s"))
        $dnsOutput = @(& kubectl @runtimeKubectlArgs --request-timeout=30s -n kube-system logs $checkPod)
        if ($LASTEXITCODE -ne 0 -or -not ($dnsOutput | Where-Object { $_ -match "^$([Regex]::Escape($gateway))\s" })) {
            throw "Pod 内 $registryHost 未解析到宿主机网关 $gateway"
        }
    } finally {
        Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("-n", "kube-system", "delete", "pod", $checkPod, "--ignore-not-found=true", "--wait=true"))
    }
}

# Write-HarborKubeconfig 为本次 Harbor 安装导出独立的依赖集群认证材料。
function Write-HarborKubeconfig {
    param(
        [Parameter(Mandatory = $true)][string]$Context,
        [Parameter(Mandatory = $true)][string]$Path
    )

    $raw = & kubectl --request-timeout=30s config view --raw --flatten --minify --context $Context -o json
    if ($LASTEXITCODE -ne 0) {
        throw "读取 $Context kubeconfig 失败"
    }
    $config = $raw | ConvertFrom-Json
    $server = $null
    if ($config.'current-context' -cne $Context -or $config.clusters.Count -ne 1 -or
        -not [Uri]::TryCreate([string]$config.clusters[0].cluster.server, [UriKind]::Absolute, [ref]$server) -or
        $server.Scheme -ne 'https') {
        throw "$Context kubeconfig 必须选择单个 HTTPS API 目标"
    }
    # Helm 服务固定使用 Docker Desktop host network，因此 Kubernetes API 必须走宿主机回环地址；
    # bridge 网络下的 host.docker.internal 无法访问 Docker Desktop 仅监听回环的 API 端口。
    $config.clusters[0].cluster.server = "https://127.0.0.1:$($server.Port)"
    $config.clusters[0].cluster | Add-Member -NotePropertyName "tls-server-name" -NotePropertyValue "localhost" -Force
    Write-Utf8NoBom -Path $Path -Content ($config | ConvertTo-Json -Depth 100)
}

function Wait-CiliumNodePods {
    param([int]$TimeoutSeconds = 300)

    $nodes = @(& (Get-Kind) get nodes --name $ClusterName)
    if ($LASTEXITCODE -ne 0 -or $nodes.Count -eq 0) { throw 'Could not read the selected Kind nodes' }
    $started = @{}
    foreach ($node in $nodes) {
        $value = & docker inspect --format '{{.State.StartedAt}}' $node
        if ($LASTEXITCODE -ne 0) { throw "Could not inspect node start time: $node" }
        $started[$node] = ([DateTimeOffset]::Parse([string]$value)).ToUnixTimeSeconds()
    }
    $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
    do {
        $raw = & kubectl @runtimeKubectlArgs --request-timeout=30s -n kube-system get pods -l 'k8s-app in (cilium,cilium-envoy)' -o json
        if ($LASTEXITCODE -ne 0) { throw 'Could not read Cilium node Pods' }
        $pods = @(($raw | ConvertFrom-Json).items | Where-Object { -not $_.metadata.deletionTimestamp })
        $pending = @()
        foreach ($node in $nodes) {
            foreach ($app in @('cilium','cilium-envoy')) {
                $selected = @($pods | Where-Object { $_.spec.nodeName -ceq $node -and $_.metadata.labels.'k8s-app' -ceq $app })
                $container = if ($app -ceq 'cilium') { 'cilium-agent' } else { 'cilium-envoy' }
                $status = @($selected | ForEach-Object { $_.status.containerStatuses } | Where-Object name -CEQ $container)
                $ready = $selected.Count -eq 1 -and $status.Count -eq 1 -and $status[0].ready -eq $true -and
                    $status[0].state.running.startedAt -and
                    ([DateTimeOffset]::Parse([string]$status[0].state.running.startedAt)).ToUnixTimeSeconds() -ge $started[$node]
                if (-not $ready) { $pending += "$node/$app" }
            }
        }
        if ($pending.Count -eq 0) { return }
        if ((Get-Date) -ge $deadline) { throw "Cilium node Pods have not started after the current node boot: $($pending -join ',')" }
        Start-Sleep -Seconds 2
    } while ($true)
}

# Repair derived endpoints before waiting for current-boot containers and controller status.
function Wait-CiliumComponents {
    param([int]$TimeoutSeconds = 600)

    Repair-StaleCiliumEndpoints
    Wait-CiliumNodePods -TimeoutSeconds $TimeoutSeconds
    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("-n", "kube-system", "rollout", "status", "daemonset/cilium", "--timeout=${TimeoutSeconds}s"))
    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("-n", "kube-system", "rollout", "status", "daemonset/cilium-envoy", "--timeout=${TimeoutSeconds}s"))
    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("-n", "kube-system", "rollout", "status", "deployment/cilium-operator", "--timeout=${TimeoutSeconds}s"))
    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("wait", "--for=condition=Ready", "nodes", "--all", "--timeout=${TimeoutSeconds}s"))
    Wait-CiliumEndpoints -TimeoutSeconds $TimeoutSeconds
}

# Install-Cilium 使用固定 OCI Chart digest 和权威镜像锁安装 Cilium,随后等待数据面就绪。
function Install-Cilium {
    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("apply", "-f", $ingressNamespacePath))
    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("apply", "-f", $trustedPolicyPath))
    $environment = $composeToolImages + @{ SUPPLY_CHAIN_KUBECONFIG_HOST_PATH = $runtimeKubeconfigPath }
    $result = Invoke-ChaimirDocker -WorkingDirectory $deployRoot -Environment $environment -TimeoutSeconds 900 -Arguments @(
        "compose", "--project-name", "chaimir-supply-chain", "--env-file", $composeEnvPath,
        "-f", $composePath, "-f", $helmComposePath,
        "run", "--rm", "helm", "upgrade", "--install", "cilium", $ciliumChart,
        "--namespace", "kube-system", "--values", "/workspace/deploy/charts/cilium/values.yaml",
        "--set-string", "image.override=$($ciliumImages.Agent)",
        "--set-string", "operator.image.override=$($ciliumImages.Operator)",
        "--set-string", "envoy.image.override=$($ciliumImages.Envoy)",
        "--set", "imagePullSecrets[0].name=$imagePullSecret",
        "--set-string", "cluster.name=$ClusterName", "--set", "cluster.id=1",
        "--post-renderer", "chaimir-cilium-security"
    )
    if ($result.Text) { Write-Output $result.Text }
    if ($result.Code -ne 0) { throw "Cilium Helm 安装失败 (exit=$($result.Code))" }

    Wait-CiliumComponents -TimeoutSeconds 600
    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("apply", "-f", $healthPolicyPath))
    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("apply", "-f", $trustedPolicyPath))
    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("apply", "-f", $ingressPolicyPath))
}

# Get-ClusterCiliumEndpointState 读取当前集群快照并复用监护的唯一 CEP 判定。
function Get-ClusterCiliumEndpointState {
    $nodesRaw = (& kubectl @runtimeKubectlArgs --request-timeout=30s get nodes -o json) -join "`n"
    if ($LASTEXITCODE -ne 0) {
        throw "读取 Node 列表失败,无法核对当前节点地址"
    }
    $podsRaw = (& kubectl @runtimeKubectlArgs --request-timeout=30s get pods --all-namespaces -o json) -join "`n"
    if ($LASTEXITCODE -ne 0) {
        throw "读取 Pod 列表失败,无法核对 CiliumEndpoint 节点归属"
    }
    $endpointsRaw = (& kubectl @runtimeKubectlArgs --request-timeout=30s get ciliumendpoints --all-namespaces -o json) -join "`n"
    if ($LASTEXITCODE -ne 0) {
        throw "读取 CiliumEndpoint 列表失败"
    }

    return Get-CiliumEndpointState -Nodes @(($nodesRaw | ConvertFrom-Json).items) `
        -Pods @(($podsRaw | ConvertFrom-Json).items) -Endpoints @(($endpointsRaw | ConvertFrom-Json).items)
}

# Repair-StaleCiliumEndpoints 只删除共享判定确认陈旧的派生端点,并等待当前 Agent 重新发布。
function Repair-StaleCiliumEndpoints {
    param([int]$TimeoutSeconds = 300)
    $state = Get-ClusterCiliumEndpointState
    # 缺失或尚未发布节点信息的 CEP 留给 Agent 收敛,只删除地址已明确不匹配的端点。
    $staleEndpoints = @($state.StaleEndpoints)
    if ($staleEndpoints.Count -eq 0) {
        return
    }

    foreach ($group in ($staleEndpoints | Group-Object { $_.metadata.namespace })) {
        $arguments = @(
            "-n", $group.Name, "delete", "ciliumendpoint", "--wait=true"
        ) + @($group.Group | ForEach-Object { $_.metadata.name })
        Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + $arguments)
    }

    $targetKeys = @($staleEndpoints | ForEach-Object { "$($_.metadata.namespace)/$($_.metadata.name)" })
    # Endpoint recreation may wait behind kubelet certificate and Cilium identity convergence;
    # keep the wait bounded while allowing the current agent to finish that reconciliation.
    $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
    do {
        $currentState = Get-ClusterCiliumEndpointState
        $pending = @($targetKeys | Where-Object {
            $_ -in $currentState.ExpectedPodKeys -and $_ -notin $currentState.HealthyPodKeys
        })
        if ($pending.Count -eq 0) {
            Write-Output "已修复 $($staleEndpoints.Count) 个节点地址失效的 CiliumEndpoint"
            return
        }
        if ((Get-Date) -ge $deadline) {
            throw "CiliumEndpoint 未在节点地址变化后完成重建: $($pending -join ',')"
        }
        Start-Sleep -Seconds 2
    } while ($true)
}

# Wait-CiliumEndpoints 覆盖启动期间迟到的节点地址与端点发布,全量共享门禁通过后才返回。
function Wait-CiliumEndpoints {
    param([int]$TimeoutSeconds = 300)

    $deadline = (Get-Date).AddSeconds($TimeoutSeconds)
    do {
        $state = Get-ClusterCiliumEndpointState
        if ($state.Ready) {
            Write-Output "全量CiliumEndpoint就绪: expected=$($state.ExpectedPodKeys.Count) healthy=$($state.HealthyPodKeys.Count)"
            return
        }
        $remaining = [int][math]::Ceiling(($deadline - (Get-Date)).TotalSeconds)
        if ($remaining -le 0) {
            throw "CiliumEndpoint门禁未收敛: stale=$($state.StaleEndpoints.Count) missing=$($state.MissingKeys.Count) not_ready=$($state.NotReadyKeys.Count) unknown=$($state.UnknownKeys.Count)"
        }
        if ($state.StaleEndpoints.Count -gt 0) { Repair-StaleCiliumEndpoints -TimeoutSeconds $remaining }
        Start-Sleep -Seconds 2
    } while ($true)
}

# Remove-DisallowedNodeImages 删除 Kind node image 内预缓存但未部署的 Kindnet 镜像,避免遗留第二套 CNI 资产。
function Remove-DisallowedNodeImages {
    $kind = Get-Kind
    $nodes = @(& $kind get nodes --name $ClusterName)
    if ($LASTEXITCODE -ne 0 -or $nodes.Count -eq 0) {
        throw "无法读取待清理 Kindnet 缓存的节点"
    }

    foreach ($node in $nodes) {
        $images = @(& docker exec $node ctr --namespace k8s.io images list --quiet)
        if ($LASTEXITCODE -ne 0) {
            throw "读取 $node 的 containerd 镜像失败"
        }
        foreach ($image in @($images | Where-Object { $_ -match '(^|/)kindnetd([:@]|$)' })) {
            Invoke-Native -FilePath "docker" -Arguments @("exec", $node, "ctr", "--namespace", "k8s.io", "images", "remove", $image)
        }
    }
}

# Get-CiliumHealthTargets 从当前 CiliumNode 读取每个节点的主机地址与健康端点地址。
function Get-CiliumHealthTargets {
    param([string[]]$Nodes)

    $ciliumNodesRaw = (& kubectl @runtimeKubectlArgs --request-timeout=30s get ciliumnodes -o json) -join "`n"
    if ($LASTEXITCODE -ne 0) {
        throw "读取 CiliumNode 列表失败"
    }
    try {
        $ciliumNodes = ($ciliumNodesRaw | ConvertFrom-Json).items
    } catch {
        throw "解析 CiliumNode 列表失败: $($_.Exception.Message)"
    }

    $ciliumNodeByName = @{}
    foreach ($ciliumNode in $ciliumNodes) {
        $ciliumNodeByName[[string]$ciliumNode.metadata.name] = $ciliumNode
    }

    $targets = @()
    foreach ($node in $Nodes) {
        $ciliumNode = $ciliumNodeByName[$node]
        if (-not $ciliumNode) {
            throw "CiliumNode 尚未覆盖节点 $node"
        }
        $hostAddresses = @($ciliumNode.spec.addresses | Where-Object { $_.type -eq "InternalIP" } | ForEach-Object { [string]$_.ip })
        $healthAddress = [string]$ciliumNode.spec.health.ipv4
        if ($hostAddresses.Count -ne 1 -or $hostAddresses[0] -notmatch '^([0-9]{1,3}\.){3}[0-9]{1,3}$') {
            throw "$node 的 Cilium 主机地址无效: $($hostAddresses -join ',')"
        }
        if ($healthAddress -notmatch '^([0-9]{1,3}\.){3}[0-9]{1,3}$') {
            throw "$node 的 Cilium 健康端点地址无效: $healthAddress"
        }
        $targets += $hostAddresses[0]
        $targets += $healthAddress
    }

    $uniqueTargets = @($targets | Sort-Object -Unique)
    if ($uniqueTargets.Count -ne ($Nodes.Count * 2)) {
        throw "Cilium 主机地址与健康端点地址不完整或重复: $($uniqueTargets -join ',')"
    }
    return $uniqueTargets
}

# Wait-CiliumHealth 从每个 Kind 节点主动探测全部当前 Cilium 端点,避免使用重启前的后台缓存误判数据面。
function Wait-CiliumHealth {
    param([string[]]$Nodes)

    $deadline = (Get-Date).AddSeconds(180)
    $lastFailures = @("尚未执行探测")
    do {
        try {
            $targets = @(Get-CiliumHealthTargets -Nodes $Nodes)
            $lastFailures = @()
            foreach ($source in $Nodes) {
                foreach ($target in $targets) {
                    $previousErrorActionPreference = $ErrorActionPreference
                    try {
                        $ErrorActionPreference = "Continue"
                        & docker exec $source curl --connect-timeout 2 --max-time 3 -fsS "http://${target}:4240/hello" 1>$null 2>$null
                        $probeExitCode = $LASTEXITCODE
                    } finally {
                        $ErrorActionPreference = $previousErrorActionPreference
                    }
                    if ($probeExitCode -ne 0) {
                        $lastFailures += "$source -> $target"
                    }
                }
            }
        } catch {
            $lastFailures = @($_.Exception.Message)
        }
        if ($lastFailures.Count -eq 0) {
            Write-Output "Cilium 当前主机与健康端点主动探测通过: sources=$($Nodes.Count) targets=$($targets.Count)"
            return
        }
        if ((Get-Date) -ge $deadline) {
            throw "Cilium 节点健康探测未全部通过: $($lastFailures -join ',')"
        }
        Start-Sleep -Seconds 2
    } while ($true)
}

function Assert-CiliumWorkloadSecurity {
    param([Parameter(Mandatory)]$Operator, [Parameter(Mandatory)]$Envoy)

    $operatorContainer = @($Operator.spec.template.spec.containers | Where-Object name -CEQ 'cilium-operator')
    $envoyContainer = @($Envoy.spec.template.spec.containers | Where-Object name -CEQ 'cilium-envoy')
    if ($operatorContainer.Count -ne 1 -or $envoyContainer.Count -ne 1) { throw 'Cilium system container identity is ambiguous' }
    $operatorSecurity = $operatorContainer[0].securityContext
    $envoySecurity = $envoyContainer[0].securityContext
    if ($Operator.spec.template.spec.hostNetwork -ne $true -or
        $Operator.spec.template.spec.automountServiceAccountToken -ne $true -or
        $operatorSecurity.runAsNonRoot -ne $true -or $operatorSecurity.runAsUser -ne 1000 -or
        $operatorSecurity.runAsGroup -ne 1000 -or $operatorSecurity.privileged -eq $true -or
        $operatorSecurity.allowPrivilegeEscalation -ne $false -or $operatorSecurity.readOnlyRootFilesystem -ne $true -or
        (@($operatorSecurity.capabilities.drop) -join ',') -cne 'ALL' -or $operatorSecurity.capabilities.add) {
        throw 'Cilium Operator security does not match the manifest contract'
    }
    if ($Envoy.spec.template.spec.hostNetwork -ne $true -or
        $Envoy.spec.template.spec.automountServiceAccountToken -ne $false -or
        $envoySecurity.runAsUser -ne 0 -or $envoySecurity.privileged -ne $false -or
        $envoySecurity.allowPrivilegeEscalation -ne $false -or $envoySecurity.readOnlyRootFilesystem -ne $true -or
        (@($envoySecurity.capabilities.drop) -join ',') -cne 'ALL' -or
        (@($envoySecurity.capabilities.add | Sort-Object) -join ',') -cne 'BPF,NET_ADMIN') {
        throw 'Cilium Envoy security does not match the manifest contract'
    }
}

# Assert-CiliumState 校验 CNI 唯一性、策略模式、节点覆盖和正式镜像引用。
function Assert-CiliumState {
    $kind = Get-Kind
    $nodes = @(& $kind get nodes --name $ClusterName)
    if ($LASTEXITCODE -ne 0 -or $nodes.Count -eq 0) {
        throw "Cilium 集群不存在"
    }

    $kindnet = @(& kubectl @runtimeKubectlArgs --request-timeout=30s -n kube-system get daemonset kindnet --ignore-not-found -o name)
    if ($LASTEXITCODE -ne 0 -or $kindnet.Count -gt 0) {
        throw "运行集群仍存在 Kindnet"
    }

    $agent = (& kubectl @runtimeKubectlArgs --request-timeout=30s -n kube-system get daemonset cilium -o json) | ConvertFrom-Json
    $envoy = (& kubectl @runtimeKubectlArgs --request-timeout=30s -n kube-system get daemonset cilium-envoy -o json) | ConvertFrom-Json
    $operator = (& kubectl @runtimeKubectlArgs --request-timeout=30s -n kube-system get deployment cilium-operator -o json) | ConvertFrom-Json
    if ($agent.status.numberReady -ne $nodes.Count -or $envoy.status.numberReady -ne $nodes.Count -or $operator.status.availableReplicas -lt 1) {
        throw "Cilium 组件未覆盖全部节点: nodes=$($nodes.Count) agent=$($agent.status.numberReady) envoy=$($envoy.status.numberReady) operator=$($operator.status.availableReplicas)"
    }

    $config = (& kubectl @runtimeKubectlArgs --request-timeout=30s -n kube-system get configmap cilium-config -o json) | ConvertFrom-Json
    if ($config.data.'enable-policy' -ne "always" -or $config.data.'cni-exclusive' -ne "true") {
        throw "Cilium 策略配置不符合基线: enable-policy=$($config.data.'enable-policy') cni-exclusive=$($config.data.'cni-exclusive')"
    }

    $actualAgent = ($agent.spec.template.spec.containers | Where-Object { $_.name -eq "cilium-agent" }).image
    $actualOperator = ($operator.spec.template.spec.containers | Where-Object { $_.name -eq "cilium-operator" }).image
    $actualEnvoy = ($envoy.spec.template.spec.containers | Where-Object { $_.name -eq "cilium-envoy" }).image
    if ($actualAgent -ne $ciliumImages.Agent -or $actualOperator -ne $ciliumImages.Operator -or $actualEnvoy -ne $ciliumImages.Envoy) {
        throw "Cilium 运行镜像与权威锁不一致"
    }

    Assert-CiliumWorkloadSecurity -Operator $operator -Envoy $envoy

    foreach ($node in $nodes) {
        $files = @(& docker exec $node sh -c 'for file in /etc/cni/net.d/*; do [ -f "$file" ] && basename "$file"; done')
        if ($LASTEXITCODE -ne 0 -or $files.Count -ne 1 -or $files[0] -ne "05-cilium.conflist") {
            throw "$node 的 CNI 配置不是 Cilium 独占: $($files -join ',')"
        }
        $kindnetImages = @(& docker exec $node ctr --namespace k8s.io images list --quiet | Where-Object { $_ -match '(^|/)kindnetd([:@]|$)' })
        if ($LASTEXITCODE -ne 0 -or $kindnetImages.Count -gt 0) {
            throw "$node 仍残留 Kindnet 镜像: $($kindnetImages -join ',')"
        }
    }

    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("-n", "kube-system", "exec", "daemonset/cilium", "-c", "cilium-agent", "--", "cilium-dbg", "status", "--brief"))
    Wait-CiliumHealth -Nodes $nodes
    Wait-CiliumEndpoints
}

# Invoke-NetworkPolicySmoke 通过真实 Pod 流量验证 ingress/egress 默认拒绝与精确放行。
function Invoke-NetworkPolicySmoke {
    $raw = & kubectl @runtimeKubectlArgs --request-timeout=30s get nodes -l 'chaimir.io/runtime-gvisor=true,!node-role.kubernetes.io/control-plane' -o json
    if ($LASTEXITCODE -ne 0) { throw 'Could not read verified gVisor workers' }
    $nodes = @(($raw | ConvertFrom-Json).items | Where-Object { $_.spec.unschedulable -ne $true } | Sort-Object { $_.metadata.name })
    if ($nodes.Count -lt 2) { throw 'NetworkPolicy acceptance requires two verified gVisor workers' }
    $prefix = 'chaimir-network-' + [guid]::NewGuid().ToString('N').Substring(0,12)
    $namespaces = [ordered]@{ Server = "$prefix-server"; Allowed = "$prefix-allowed"; Denied = "$prefix-denied"; Egress = "$prefix-egress" }
    $resourcePath = Join-Path $tmpRoot "$prefix.json"
    $created = @()
    $smokeError = $null
    $cleanupFailures = @()
    New-Item -ItemType Directory -Force -Path $tmpRoot | Out-Null
    try {
        foreach ($namespace in $namespaces.Values) {
            $created += $namespace
            Invoke-Native -FilePath 'kubectl' -Arguments ($runtimeKubectlArgs + @('create','namespace',$namespace))
            Invoke-Native -FilePath 'kubectl' -Arguments ($runtimeKubectlArgs + @('label','namespace',$namespace,
                'pod-security.kubernetes.io/enforce=restricted','pod-security.kubernetes.io/audit=restricted','pod-security.kubernetes.io/warn=restricted'))
            Sync-HarborPullSecrets -CredentialPath $dockerConfigPath -Context $runtimeContext -KubeconfigPath $runtimeKubeconfigPath -Namespaces $namespace
        }
        $serverPeer = @{ namespaceSelector = @{ matchLabels = @{ 'kubernetes.io/metadata.name' = $namespaces.Server } }; podSelector = @{ matchLabels = @{ app = 'server' } } }
        $port = @{ protocol = 'TCP'; port = 8080 }
        $policies = @(
            @{ apiVersion = 'networking.k8s.io/v1'; kind = 'NetworkPolicy'; metadata = @{ name = 'default-deny'; namespace = $namespaces.Server }; spec = @{ podSelector = @{}; policyTypes = @('Ingress','Egress') } },
            @{ apiVersion = 'networking.k8s.io/v1'; kind = 'NetworkPolicy'; metadata = @{ name = 'allow-approved-clients'; namespace = $namespaces.Server }; spec = @{
                podSelector = @{ matchLabels = @{ app = 'server' } }; policyTypes = @('Ingress'); ingress = @(@{
                    from = @(@{ namespaceSelector = @{ matchExpressions = @(@{ key = 'kubernetes.io/metadata.name'; operator = 'In'; values = @($namespaces.Allowed,$namespaces.Egress) }) }; podSelector = @{ matchLabels = @{ app = 'client' } } }); ports = @($port)
                })
            } },
            @{ apiVersion = 'networking.k8s.io/v1'; kind = 'NetworkPolicy'; metadata = @{ name = 'default-deny-egress'; namespace = $namespaces.Egress }; spec = @{ podSelector = @{}; policyTypes = @('Egress') } }
        )
        foreach ($namespace in @($namespaces.Allowed,$namespaces.Denied)) {
            $policies += @{ apiVersion = 'networking.k8s.io/v1'; kind = 'NetworkPolicy'; metadata = @{ name = 'allow-server-egress'; namespace = $namespace }; spec = @{
                podSelector = @{ matchLabels = @{ app = 'client' } }; policyTypes = @('Egress'); egress = @(@{ to = @($serverPeer); ports = @($port) })
            } }
        }
        Write-Utf8NoBom -Path $resourcePath -Content (@{ apiVersion = 'v1'; kind = 'List'; items = $policies } | ConvertTo-Json -Depth 20)
        Invoke-Native -FilePath 'kubectl' -Arguments ($runtimeKubectlArgs + @('apply','-f',$resourcePath))
        $pods = @(foreach ($role in $namespaces.Keys) {
            $server = $role -ceq 'Server'
            $name = if ($server) { 'server' } else { 'client' }
            $container = @{
                name = $name; image = $workspaceImage; imagePullPolicy = 'Always'
                command = $(if ($server) { @('/bin/busybox','nc','-lk','-p','8080','-e','/bin/cat') } else { @('/bin/busybox','sleep','3600') })
                securityContext = @{ allowPrivilegeEscalation = $false; readOnlyRootFilesystem = $true; capabilities = @{ drop = @('ALL') } }
                resources = @{ requests = @{ cpu = '50m'; memory = '64Mi' }; limits = @{ cpu = '500m'; memory = '256Mi' } }
            }
            if ($server) { $container.readinessProbe = @{ exec = @{ command = @('/bin/busybox','nc','-z','-w','1','127.0.0.1','8080') }; periodSeconds = 2; timeoutSeconds = 2 } }
            @{
                apiVersion = 'v1'; kind = 'Pod'; metadata = @{ name = $name; namespace = $namespaces[$role]; labels = @{ app = $name } }
                spec = @{
                    runtimeClassName = 'gvisor'; nodeSelector = @{ 'kubernetes.io/hostname' = $nodes[$(if ($server) { 0 } else { 1 })].metadata.name }
                    automountServiceAccountToken = $false; enableServiceLinks = $false; imagePullSecrets = @(@{ name = $imagePullSecret })
                    securityContext = @{ runAsNonRoot = $true; runAsUser = 1000; runAsGroup = 1000; seccompProfile = @{ type = 'RuntimeDefault' } }
                    containers = @($container)
                }
            }
        })
        $service = @{ apiVersion = 'v1'; kind = 'Service'; metadata = @{ name = 'server'; namespace = $namespaces.Server }; spec = @{ selector = @{ app = 'server' }; ports = @(@{ name = 'tcp'; port = 8080; targetPort = 8080; protocol = 'TCP' }) } }
        Write-Utf8NoBom -Path $resourcePath -Content (@{ apiVersion = 'v1'; kind = 'List'; items = @($service) + $pods } | ConvertTo-Json -Depth 20)
        Invoke-Native -FilePath 'kubectl' -Arguments ($runtimeKubectlArgs + @('apply','-f',$resourcePath))
        foreach ($namespace in $namespaces.Values) {
            Invoke-Native -FilePath 'kubectl' -Arguments ($runtimeKubectlArgs + @('-n',$namespace,'wait','--for=condition=Ready','pod','--all','--timeout=180s'))
        }
        $serverIP = & kubectl @runtimeKubectlArgs --request-timeout=30s -n $namespaces.Server get service server -o jsonpath='{.spec.clusterIP}'
        if ($LASTEXITCODE -ne 0 -or $serverIP -notmatch '^([0-9]{1,3}\.){3}[0-9]{1,3}$') { throw 'Could not read the NetworkPolicy Service IP' }
        $marker = [guid]::NewGuid().ToString('N')
        $request = {
            param([string]$Namespace, [bool]$Allowed)
            $deadline = (Get-Date).AddSeconds(30)
            do {
                $response = Invoke-ChaimirProcess -FilePath 'kubectl' -TimeoutSeconds 20 -Arguments ($runtimeKubectlArgs + @(
                    '--request-timeout=15s','-n',$Namespace,'exec','client','--','timeout','4','bash','-c',
                    'set -eu; exec 3<>/dev/tcp/$1/8080; printf "%s\n" "$2" >&3; IFS= read -r -t 2 reply <&3; printf "%s\n" "$reply"', '--', $serverIP, $marker))
                if ($response.TimedOut -or $response.Code -notin @(0,124)) { throw "NetworkPolicy probe failed before a policy decision: $($response.Text)" }
                if ($response.Code -eq 0 -and $response.Stdout.Trim() -cne $marker) { throw 'NetworkPolicy echo did not return the current request marker' }
                if (($response.Code -eq 0) -eq $Allowed) { return }
                if ((Get-Date) -ge $deadline) { throw "NetworkPolicy decision did not converge: namespace=$Namespace allowed=$Allowed" }
                Start-Sleep -Seconds 1
            } while ($true)
        }
        & $request $namespaces.Allowed $true
        & $request $namespaces.Denied $false
        & $request $namespaces.Egress $false
        $egress = @{ apiVersion = 'networking.k8s.io/v1'; kind = 'NetworkPolicy'; metadata = @{ name = 'allow-server-egress'; namespace = $namespaces.Egress }; spec = @{
            podSelector = @{ matchLabels = @{ app = 'client' } }; policyTypes = @('Egress'); egress = @(@{ to = @($serverPeer); ports = @($port) })
        } }
        Write-Utf8NoBom -Path $resourcePath -Content ($egress | ConvertTo-Json -Depth 20)
        Invoke-Native -FilePath 'kubectl' -Arguments ($runtimeKubectlArgs + @('apply','-f',$resourcePath))
        & $request $namespaces.Egress $true
        Invoke-Native -FilePath 'kubectl' -Arguments ($runtimeKubectlArgs + @('-n',$namespaces.Egress,'delete','networkpolicy','allow-server-egress'))
        & $request $namespaces.Egress $false
        Write-Output "Cilium NetworkPolicy data plane passed across $($nodes[0].metadata.name) and $($nodes[1].metadata.name) with the locked gVisor workspace"
    } catch {
        $smokeError = $_
    } finally {
        foreach ($namespace in $created) {
            $cleanup = Invoke-ChaimirProcess -FilePath 'kubectl' -TimeoutSeconds 135 -Arguments ($runtimeKubectlArgs + @(
                '--request-timeout=30s','delete','namespace',$namespace,'--ignore-not-found=true','--wait=true','--timeout=120s'))
            if ($cleanup.Code -ne 0) { $cleanupFailures += $namespace }
        }
        if (Test-Path -LiteralPath $resourcePath) { Remove-Item -LiteralPath $resourcePath }
    }
    if ($null -ne $smokeError) {
        if ($cleanupFailures.Count) { throw "$($smokeError.Exception.Message); NetworkPolicy cleanup failed: $($cleanupFailures -join ',')" }
        throw $smokeError
    }
    if ($cleanupFailures.Count) { throw "NetworkPolicy cleanup failed: $($cleanupFailures -join ',')" }
}

# Configure-ExternalEdge 让 canonical HTTPS 入口转发到 Cilium 集群固定 NodePort。
function Configure-ExternalEdge {
    New-Item -ItemType Directory -Force -Path $tmpRoot | Out-Null
    $servicePatchPath = Join-Path $tmpRoot "ingress-nodeport-patch.json"
    Write-Utf8NoBom -Path $servicePatchPath -Content @'
{"spec":{"type":"NodePort","externalTrafficPolicy":"Cluster","ports":[{"name":"http","port":80,"protocol":"TCP","targetPort":"http","nodePort":30080},{"name":"https","port":443,"protocol":"TCP","targetPort":"https","nodePort":30443}]}}
'@
    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @(
        "-n", "ingress-nginx", "patch", "service", "ingress-nginx-controller", "--type=merge",
        "--patch-file", $servicePatchPath
    ))
    Invoke-Native -FilePath "kubectl" -Arguments ($runtimeKubectlArgs + @("-n", "ingress-nginx", "rollout", "status", "deployment/ingress-nginx-controller", "--timeout=180s"))

    $controlPlane = "$ClusterName-control-plane"
    $networkJson = (& docker inspect $controlPlane --format '{{json .NetworkSettings.Networks}}' 2>$null).Trim()
    if ($LASTEXITCODE -ne 0 -or -not $networkJson) {
        throw "读取 Cilium 控制平面 Docker 地址失败"
    }
    try {
        $networkInfo = $networkJson | ConvertFrom-Json
        $nodeIP = [string]$networkInfo.kind.IPAddress
    } catch {
        throw "解析 Cilium 控制平面 Docker 地址失败: $($_.Exception.Message)"
    }
    if ($nodeIP -notmatch '^([0-9]{1,3}\.){3}[0-9]{1,3}$') {
        throw "读取 Cilium 控制平面 Docker 地址失败"
    }

    Invoke-Native -FilePath "kubectl" -Arguments @("--context", $DependencyContext, "apply", "-f", $edgeManifestPath)
    Sync-CanonicalTlsSecret -Context $DependencyContext -Namespace $edgeTls.namespace -Name $edgeTls.secret

    $endpointSlice = @{
        apiVersion = "discovery.k8s.io/v1"
        kind = "EndpointSlice"
        metadata = @{
            name = "chaimir-cilium-ingress"
            namespace = "chaimir-edge"
            labels = @{ "kubernetes.io/service-name" = "chaimir-cilium-ingress" }
        }
        addressType = "IPv4"
        endpoints = @(@{ addresses = @($nodeIP); conditions = @{ ready = $true } })
        ports = @(@{ name = "https"; protocol = "TCP"; port = 30443 })
    }
    $endpointPath = Join-Path $tmpRoot "edge-endpoint-slice.json"
    Write-Utf8NoBom -Path $endpointPath -Content ($endpointSlice | ConvertTo-Json -Depth 20)
    Invoke-Native -FilePath "kubectl" -Arguments @("--context", $DependencyContext, "apply", "-f", $endpointPath)
}

# Remove-Cluster 只删除项目管理的 Kind 集群,外部 Harbor 不在删除范围内。
function Remove-Cluster {
    $kind = Get-Kind
    Invoke-Native -FilePath $kind -Arguments @("delete", "cluster", "--name", $ClusterName, "--kubeconfig", $runtimeKubeconfigPath)
}

# Stop-ClusterNodes 暂停项目 Kind 节点,保留数据库进程、volume 和 containerd 镜像缓存。
function Stop-ClusterNodes {
    $nodes = @(& docker ps -a --filter "label=io.x-k8s.kind.cluster=$ClusterName" --format "{{.Names}}")
    if ($LASTEXITCODE -ne 0 -or $nodes.Count -eq 0) {
        throw "无法读取 Kind 集群 $ClusterName 的节点容器"
    }

    $runningNodes = @()
    foreach ($node in $nodes) {
        $stateRaw = [string](& docker inspect --format "{{json .State}}" $node)
        if ($LASTEXITCODE -ne 0) {
            throw "读取 Kind 节点 $node 状态失败"
        }
        try {
            $state = $stateRaw | ConvertFrom-Json
        } catch {
            throw "解析 Kind 节点 $node 状态失败: $($_.Exception.Message)"
        }
        if ($state.Running -and -not $state.Paused) {
            $runningNodes += $node
        }
    }
    if ($runningNodes.Count -gt 0) {
        Invoke-Native -FilePath "docker" -Arguments (@("pause") + $runningNodes)
    }
}

$lifecycleMutex = New-Object Threading.Mutex($false, 'Global\Chaimir.CiliumLifecycle')
$lifecycleLocked = $false
try { $lifecycleLocked = $lifecycleMutex.WaitOne(0) } catch [Threading.AbandonedMutexException] { $lifecycleLocked = $true }
if (-not $lifecycleLocked) {
    $lifecycleMutex.Dispose()
    throw '已有集群生命周期操作运行,拒绝并发启动或停止'
}
try {
if ($Action -in @('Stop', 'Down')) {
    & (Join-Path $PSScriptRoot 'docker-runtime-watcher.ps1') -Action Suspend
}
if ($Action -eq "Down") {
    Remove-Cluster
    return
}
if ($Action -eq "Stop") {
    Stop-ClusterNodes
    return
}

if ($Action -eq 'HarborTls') {
    if ([string]::IsNullOrWhiteSpace($HarborKubeconfigPath) -or (Test-Path -LiteralPath $HarborKubeconfigPath)) {
        throw 'HarborTls 需要本次安装的全新 kubeconfig 路径'
    }
    Write-HarborKubeconfig -Context $DependencyContext -Path $HarborKubeconfigPath
}

$projectConfig = Read-ChaimirEnvFile -Path $composeEnvPath -RequiredKeys @(
    "SUPPLY_CHAIN_REGISTRY", "SUPPLY_CHAIN_REGISTRY_ENDPOINT", "SUPPLY_CHAIN_HARBOR_EXTERNAL_URL", "IMAGE_REGISTRY"
)
$registryHost = Get-ChaimirCanonicalRegistry -Config $projectConfig
$digestItems = Read-ChaimirDigestLock -Path $digestLockPath -Required
if ($Action -in @('Up', 'Start', 'Check', 'Edge', 'Gvisor', 'GvisorCheck')) {
    $nodeImage = Resolve-ChaimirKindNodeImage -RepoRoot $repoRoot
    [void](Resolve-ChaimirGvisorImage -RepoRoot $repoRoot)
    $workspaceImage = Resolve-ChaimirLockedImageReference $digestItems $registryHost 'tool/workspace'
}
if ($Action -in @('Up', 'Start', 'Check', 'Edge')) {
    $ciliumImages = @{
        Agent = Resolve-ChaimirLockedImageReference $digestItems $registryHost 'infra/cilium'
        Operator = Resolve-ChaimirLockedImageReference $digestItems $registryHost 'infra/cilium-operator'
        Envoy = Resolve-ChaimirLockedImageReference $digestItems $registryHost 'infra/cilium-envoy'
    }
}
if ($Action -in @('Up', 'Start', 'HarborTls', 'RuntimeTls')) {
    $chainToolsImage = Resolve-ChaimirLockedImageReference $digestItems $registryHost 'base/chain-tools'
}
if ($Action -in @('Up', 'Start', 'Check', 'Gvisor')) {
    $dockerConfigPath = Get-HarborPullConfigPath -ConfigPath $composeEnvPath
}
if ($Action -eq 'Up') {
    $composeToolImages = Read-ChaimirComposeToolLocks -RepoRoot $repoRoot
    foreach ($path in @($composePath, $helmComposePath)) {
        if (-not (Test-Path -LiteralPath $path -PathType Leaf)) { throw "缺少 Helm Compose 工件: $path" }
    }
}
if ($Action -in @('Up', 'Start', 'Edge', 'Gvisor')) {
    & (Join-Path $PSScriptRoot 'docker-runtime.ps1') -Action Ensure
}
if ($Action -in @('Up', 'Start', 'Check', 'Edge', 'Gvisor', 'GvisorCheck')) {
    Assert-ClusterNodeImages -AllowMissing:($Action -eq 'Up')
}

if ($Action -in @('Up', 'Start', 'HarborTls', 'RuntimeTls', 'Edge')) {
    $edgeTls = Read-CiliumTlsBinding -Manifest (Get-Content -LiteralPath $edgeManifestPath -Encoding UTF8)
}
if ($Action -in @('Up', 'Start', 'HarborTls', 'RuntimeTls')) {
    $rendered = Invoke-Native -FilePath 'kubectl' -Arguments @('kustomize', (Join-Path $deployRoot 'overlays/acceptance'))
    $runtimeTls = Read-CiliumTlsBinding -Manifest $rendered
    $tlsHosts = @((@($runtimeTls.hosts) + @($edgeTls.hosts) + $registryHost) | Sort-Object -Unique)
    if ($Action -in @('Up', 'Start')) {
        & (Join-Path $PSScriptRoot 'docker-runtime-watcher.ps1') -Action Resume
    }
    if ($Action -eq 'RuntimeTls') {
        try {
            Invoke-CanonicalTlsTool -Hosts $tlsHosts -CheckOnly
        } catch {
            throw "无法校验现有 TLS 证书。请确认锁定的链工具镜像可用；证书缺失或失效时使用 make dev-up 或 make dev-start。$($_.Exception.Message)"
        }
        Sync-CanonicalTlsSecret -Context $runtimeContext -KubeconfigPath $runtimeKubeconfigPath -Namespace $runtimeTls.namespace -Name $runtimeTls.secret -CreateNamespace
        return
    }
    Invoke-CanonicalTlsTool -Hosts $tlsHosts
    if ($Action -eq 'HarborTls') {
        Sync-CanonicalTlsSecret -Context $DependencyContext -KubeconfigPath $HarborKubeconfigPath -Namespace 'harbor' -Name 'harbor-tls' -CreateNamespace
        return
    }
}
Assert-RequiredFiles
switch ($Action) {
    "Up" {
        Ensure-Cluster
        Configure-RegistryOnNodes
        Approve-KubeletServingCertificates
        Sync-CanonicalTlsSecret -Context $DependencyContext -Namespace "harbor" -Name "harbor-tls" -CreateNamespace
        Sync-CanonicalTlsSecret -Context $runtimeContext -KubeconfigPath $runtimeKubeconfigPath -Namespace $runtimeTls.namespace -Name $runtimeTls.secret -CreateNamespace
        Assert-DependencyRegistry
        Install-Cilium
        Configure-RegistryPodDns
        Remove-DisallowedNodeImages
        Assert-CiliumState
        Invoke-GvisorRuntimeReconcile -RunPodProbe
        Invoke-NetworkPolicySmoke
    }
    "Start" {
        Ensure-Cluster -RequireExisting
        Restore-RegistryOnNodes
        Approve-KubeletServingCertificates
        Wait-CiliumComponents -TimeoutSeconds 300
        Invoke-GvisorRuntimeReconcile -RunPodProbe
        Sync-CanonicalTlsSecret -Context $DependencyContext -Namespace "harbor" -Name "harbor-tls" -CreateNamespace
        Sync-CanonicalTlsSecret -Context $runtimeContext -KubeconfigPath $runtimeKubeconfigPath -Namespace $runtimeTls.namespace -Name $runtimeTls.secret -CreateNamespace
        Assert-DependencyRegistry
        Configure-RegistryPodDns
        Assert-CiliumState
        Configure-ExternalEdge
    }
    "Check" {
        Invoke-GvisorRuntimeReconcile -CheckOnly -RunPodProbe
        Assert-CiliumState
        Invoke-NetworkPolicySmoke
    }
    "Gvisor" {
        Ensure-Cluster -RequireExisting
        Restore-RegistryOnNodes
        Invoke-GvisorRuntimeReconcile -RunPodProbe
    }
    "GvisorCheck" {
        Invoke-GvisorRuntimeReconcile -CheckOnly -RunPodProbe
    }
    "Edge" {
        Invoke-GvisorRuntimeReconcile -CheckOnly
        Assert-CiliumState
        Configure-ExternalEdge
    }
}
} finally {
    $lifecycleMutex.ReleaseMutex()
    $lifecycleMutex.Dispose()
}
