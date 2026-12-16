# initialize-harbor-bootstrap 使用同一份验签证据生成 Chart values，并在 Helm 安装前预置节点。
param(
    [string]$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..\..")).Path,
    [string]$ConfigPath = "",
    [string]$EvidencePath = "",
    [Parameter(Mandatory = $true)][string]$KubeconfigPath,
    [Parameter(Mandatory = $true)][string]$OutputDirectory,
    [int]$DockerTimeoutSeconds = 300
)

$ErrorActionPreference = "Stop"
if ($DockerTimeoutSeconds -lt 1) {
    throw "DockerTimeoutSeconds 必须大于等于 1"
}

# Resolve-RepoPath 将仓库相对路径限制在当前 Chaimir 工作区内。
function Resolve-RepoPath {
    param(
        [string]$BasePath,
        [string]$Path,
        [string]$Description
    )
    $resolved = if ([System.IO.Path]::IsPathRooted($Path)) {
        [System.IO.Path]::GetFullPath($Path)
    } else {
        [System.IO.Path]::GetFullPath((Join-Path $BasePath $Path))
    }
    if (-not $resolved.StartsWith($BasePath + [System.IO.Path]::DirectorySeparatorChar, [System.StringComparison]::OrdinalIgnoreCase)) {
        throw "$Description 必须位于仓库内: $Path"
    }
    return $resolved
}

# Get-RequiredConfigValue 统一拒绝缺失或空白的供应链配置。
function Get-RequiredConfigValue {
    param(
        [hashtable]$Config,
        [string]$Key
    )
    $value = [string]$Config[$Key]
    if ([string]::IsNullOrWhiteSpace($value)) {
        throw "缺少 $Key"
    }
    return $value
}

# Assert-Sha256 验证给定文件与不可变 sha256 声明一致。
function Assert-Sha256 {
    param(
        [string]$Path,
        [string]$Expected,
        [string]$Description
    )
    if ($Expected -notmatch "^sha256:[0-9a-f]{64}$") {
        throw "$Description 的 sha256 非法: $Expected"
    }
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) {
        throw "缺少 ${Description}: $Path"
    }
    $actual = "sha256:" + (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actual -ne $Expected) {
        throw "$Description 摘要不匹配: expected=$Expected actual=$actual"
    }
}

# Invoke-CosignVerifyBlob 用固定 Cosign 工具镜像在私有基础设施模式下验证不上传公共透明日志的签名。
function Invoke-CosignVerifyBlob {
    param(
        [string]$CosignImage,
        [string]$EvidenceDirectory,
        [string]$CosignPublicKey,
        [string]$BlobPath,
        [string]$SignaturePath,
        [string]$Description
    )
    $signatureName = $SignaturePath.Substring($EvidenceDirectory.Length + 1).Replace('\', '/')
    $blobName = $BlobPath.Substring($EvidenceDirectory.Length + 1).Replace('\', '/')
    $arguments = @(
        "run", "--rm",
        "-v", "$EvidenceDirectory`:/evidence:ro",
        "-v", "${CosignPublicKey}:/cosign/cosign.pub:ro",
        "--entrypoint", "cosign",
        $CosignImage,
        "verify-blob", "--private-infrastructure", "--key", "/cosign/cosign.pub",
        "--signature", "/evidence/$signatureName", "/evidence/$blobName"
    )
    $result = Invoke-ChaimirDocker -Arguments $arguments -TimeoutSeconds $DockerTimeoutSeconds
    if ($result.Text) { Write-Output $result.Text }
    if ($result.Code -ne 0) {
        throw "Cosign 验证失败: $Description; $($result.Text)"
    }
}

# Add-ImageValues 写入 chart 所需的 repository@digest 覆盖项，禁止 chart 回退到 tag。
function Add-ImageValues {
    param(
        [System.Collections.Generic.List[string]]$Lines,
        [System.Collections.Generic.HashSet[string]]$DeclaredPaths,
        [string]$ValuesPath,
        [string]$Repository,
        [string]$Digest
    )
    $segments = $ValuesPath.Split(".")
    foreach ($index in 0..($segments.Count - 1)) {
        # 共享前缀(例如 registry.registry 与 registry.controller)只能声明一次;
        # 必须按完整路径去重，不能把不同父节点下的同名 image 误判为同一路径。
        $pathKey = ($segments[0..$index] -join ".")
        $pathLine = ("  " * $index) + "$($segments[$index]):"
        if ($DeclaredPaths.Add($pathKey)) {
            $Lines.Add($pathLine)
        }
    }
    $indent = "  " * $segments.Count
    $Lines.Add("${indent}repository: $Repository")
    $Lines.Add("${indent}digest: $Digest")
}

# Patch-HarborChart 仅替换已锁定官方 chart 的已知不安全渲染点，源文本变化即失败。
function Patch-HarborChart {
    param([string]$ChartDirectory)
    $helperPath = Join-Path $ChartDirectory "templates\_helpers.tpl"
    $helperText = Get-Content -LiteralPath $helperPath -Raw
    if ($helperText.Contains('define "harbor.imageRef"')) {
        throw "chart 已包含 harbor.imageRef，拒绝重复或未知补丁状态"
    }
    $helperText += @'

{{/* Render a verified immutable Harbor bootstrap image reference. */}}
{{- define "harbor.imageRef" -}}
{{- $repository := required "Harbor bootstrap image repository is required" .repository -}}
{{- $digest := required "Harbor bootstrap image digest is required" .digest -}}
{{- if not (regexMatch "^sha256:[0-9a-f]{64}$" $digest) -}}
{{- fail (printf "Harbor bootstrap image digest is invalid: %s" $digest) -}}
{{- end -}}
{{- printf "%s@%s" $repository $digest -}}
{{- end -}}
'@
    [System.IO.File]::WriteAllText($helperPath, $helperText, [System.Text.UTF8Encoding]::new($false))

    $replacements = @(
        @{ Path = "templates\core\core-dpl.yaml"; Source = "image: {{ .Values.core.image.repository }}:{{ .Values.core.image.tag }}"; Target = "image: {{ include `"harbor.imageRef`" (dict `"repository`" .Values.core.image.repository `"digest`" .Values.core.image.digest) }}" },
        @{ Path = "templates\core\core-pre-upgrade-job.yaml"; Source = "image: {{ .Values.core.image.repository }}:{{ .Values.core.image.tag }}"; Target = "image: {{ include `"harbor.imageRef`" (dict `"repository`" .Values.core.image.repository `"digest`" .Values.core.image.digest) }}" },
        @{ Path = "templates\jobservice\jobservice-dpl.yaml"; Source = "image: {{ .Values.jobservice.image.repository }}:{{ .Values.jobservice.image.tag }}"; Target = "image: {{ include `"harbor.imageRef`" (dict `"repository`" .Values.jobservice.image.repository `"digest`" .Values.jobservice.image.digest) }}" },
        @{ Path = "templates\portal\deployment.yaml"; Source = "image: {{ .Values.portal.image.repository }}:{{ .Values.portal.image.tag }}"; Target = "image: {{ include `"harbor.imageRef`" (dict `"repository`" .Values.portal.image.repository `"digest`" .Values.portal.image.digest) }}" },
        @{ Path = "templates\registry\registry-dpl.yaml"; Source = "image: {{ .Values.registry.registry.image.repository }}:{{ .Values.registry.registry.image.tag }}"; Target = "image: {{ include `"harbor.imageRef`" (dict `"repository`" .Values.registry.registry.image.repository `"digest`" .Values.registry.registry.image.digest) }}" },
        @{ Path = "templates\registry\registry-dpl.yaml"; Source = "image: {{ .Values.registry.controller.image.repository }}:{{ .Values.registry.controller.image.tag }}"; Target = "image: {{ include `"harbor.imageRef`" (dict `"repository`" .Values.registry.controller.image.repository `"digest`" .Values.registry.controller.image.digest) }}" },
        @{ Path = "templates\database\database-ss.yaml"; Source = "image: {{ .Values.database.internal.image.repository }}:{{ .Values.database.internal.image.tag }}"; Target = "image: {{ include `"harbor.imageRef`" (dict `"repository`" .Values.database.internal.image.repository `"digest`" .Values.database.internal.image.digest) }}"; ExpectedCount = 2 },
        @{ Path = "templates\redis\statefulset.yaml"; Source = "image: {{ .Values.redis.internal.image.repository }}:{{ .Values.redis.internal.image.tag }}"; Target = "image: {{ include `"harbor.imageRef`" (dict `"repository`" .Values.redis.internal.image.repository `"digest`" .Values.redis.internal.image.digest) }}" },
        @{ Path = "templates\trivy\trivy-sts.yaml"; Source = "image: {{ .Values.trivy.image.repository }}:{{ .Values.trivy.image.tag }}"; Target = "image: {{ include `"harbor.imageRef`" (dict `"repository`" .Values.trivy.image.repository `"digest`" .Values.trivy.image.digest) }}" }
    )
    foreach ($replacement in $replacements) {
        $path = Join-Path $ChartDirectory $replacement.Path
        $text = Get-Content -LiteralPath $path -Raw
        $count = [regex]::Matches($text, [regex]::Escape($replacement.Source)).Count
        # 一个组件可能同时出现在 initContainer 与主容器；必须覆盖模板中的全部预期引用。
        $expectedCount = if ($replacement.ContainsKey("ExpectedCount")) { [int]$replacement.ExpectedCount } else { 1 }
        if ($count -ne $expectedCount) {
            throw "chart 补丁目标数量错误: $($replacement.Path) -> expected=$expectedCount actual=$count"
        }
        $text = $text.Replace($replacement.Source, $replacement.Target)
        [System.IO.File]::WriteAllText($path, $text, [System.Text.UTF8Encoding]::new($false))
    }

    # Harbor registry 的 canonical 入口同时服务 Docker/OCI 客户端和 Harbor core。
    # 官方模板的空地址在当前 Docker Desktop 内核下可能只创建 IPv6 listener，
    # 使 IPv4 Service/Ingress 请求收到 connection refused；显式绑定 IPv4，
    # 不改变端口、TLS 终止或 registry 数据路径。
    $registryConfigPath = Join-Path $ChartDirectory "templates\registry\registry-cm.yaml"
    $registryConfigText = Get-Content -LiteralPath $registryConfigPath -Raw
    $registryAddrSource = '      addr: :{{ template "harbor.registry.containerPort" . }}'
    $registryAddrTarget = '      addr: 0.0.0.0:{{ template "harbor.registry.containerPort" . }}'
    if ([regex]::Matches($registryConfigText, [regex]::Escape($registryAddrSource)).Count -ne 1) {
        throw "registry IPv4 绑定补丁目标数量错误"
    }
    $registryConfigText = $registryConfigText.Replace($registryAddrSource, $registryAddrTarget)
    [System.IO.File]::WriteAllText($registryConfigPath, $registryConfigText, [System.Text.UTF8Encoding]::new($false))

    $databasePath = Join-Path $ChartDirectory "templates\database\database-ss.yaml"
    $databaseText = Get-Content -LiteralPath $databasePath -Raw
    $safeCommand = 'args: ["-ec", "mkdir -p /var/lib/postgresql/data/pgdata; chmod -R 700 /var/lib/postgresql/data/pgdata"]'
    $unsafePattern = 'args: \["-c", "chmod -R 700 /var/lib/postgresql/data/pgdata \|\| true"\]'
    if ([regex]::Matches($databaseText, $unsafePattern).Count -ne 1) {
        throw "chart 数据库权限补丁目标数量错误"
    }
    $databaseText = $databaseText -replace $unsafePattern, $safeCommand
    # Harbor DB 镜像把版本号放在 Entrypoint 参数中，普通 Container.Args 无法传入 postgres 配置。
    # 包装器仍执行官方入口；在 initdb 创建配置后写入一次集群内监听配置，再等待原进程接管。
    $databaseArgsSource = "        {{- end }}`n        livenessProbe:"
    $databaseArgsTarget = @'
        {{- end }}
        command: ["/bin/bash", "-ec"]
        args:
          - |
            set -eu
            /docker-entrypoint.sh 15 18 &
            entrypoint_pid=$!
            config_path="${PGDATA}/pg18/postgresql.conf"
            while [ ! -f "$config_path" ]; do
              if ! kill -0 "$entrypoint_pid" 2>/dev/null; then
                wait "$entrypoint_pid"
                exit $?
              fi
              sleep 1
            done
            if ! grep -qx "listen_addresses = '*'" "$config_path"; then
              printf "\nlisten_addresses = '*'\n" >> "$config_path"
            fi
            wait "$entrypoint_pid"
        livenessProbe:
'@.TrimEnd("`r", "`n")
    if ([regex]::Matches($databaseText, [regex]::Escape($databaseArgsSource)).Count -ne 1) {
        throw "chart 数据库监听参数补丁目标数量错误"
    }
    $databaseText = $databaseText.Replace($databaseArgsSource, $databaseArgsTarget)
    $databaseEnvSource = "          - name: PGDATA`n            value: `"/var/lib/postgresql/data/pgdata`"`n{{- with .Values.database.internal.extraEnvVars }}"
    $databaseEnvTarget = @'
          - name: PGDATA
            value: "/var/lib/postgresql/data/pgdata"
          - name: POSTGRES_INITDB_ARGS
            value: "--pwfile=/run/harbor-db-password/POSTGRES_PASSWORD --auth-local=scram-sha-256 --auth-host=scram-sha-256"
          - name: PGPASSWORD
            valueFrom:
              secretKeyRef:
                name: "{{ template "harbor.database" . }}"
                key: POSTGRES_PASSWORD
{{- with .Values.database.internal.extraEnvVars }}
'@.TrimEnd("`r", "`n")
    if ([regex]::Matches($databaseText, [regex]::Escape($databaseEnvSource)).Count -ne 1) {
        throw "chart 数据库 SCRAM 环境补丁目标数量错误"
    }
    $databaseText = $databaseText.Replace($databaseEnvSource, $databaseEnvTarget)
    $databaseMountSource = "        - name: shm-volume`n          mountPath: /dev/shm`n      volumes:"
    $databaseMountTarget = @'
        - name: shm-volume
          mountPath: /dev/shm
        - name: database-password
          mountPath: /run/harbor-db-password
          readOnly: true
      volumes:
'@.TrimEnd("`r", "`n")
    if ([regex]::Matches($databaseText, [regex]::Escape($databaseMountSource)).Count -ne 1) {
        throw "chart 数据库密码挂载补丁目标数量错误"
    }
    $databaseText = $databaseText.Replace($databaseMountSource, $databaseMountTarget)
    $databaseVolumeSource = "      - name: shm-volume`n        emptyDir:`n          medium: Memory`n          sizeLimit: {{ .Values.database.internal.shmSizeLimit }}"
    $databaseVolumeTarget = @'
      - name: shm-volume
        emptyDir:
          medium: Memory
          sizeLimit: {{ .Values.database.internal.shmSizeLimit }}
      - name: database-password
        secret:
          secretName: "{{ template "harbor.database" . }}"
          defaultMode: 288
          items:
            - key: POSTGRES_PASSWORD
              path: POSTGRES_PASSWORD
'@.TrimEnd("`r", "`n")
    if ([regex]::Matches($databaseText, [regex]::Escape($databaseVolumeSource)).Count -ne 1) {
        throw "chart 数据库密码卷补丁目标数量错误"
    }
    $databaseText = $databaseText.Replace($databaseVolumeSource, $databaseVolumeTarget)
    [System.IO.File]::WriteAllText($databasePath, $databaseText, [System.Text.UTF8Encoding]::new($false))
}

function Invoke-DockerBounded {
    param([string[]]$Arguments, [int]$TimeoutSeconds)
    $result = Invoke-ChaimirDocker -Arguments $Arguments -TimeoutSeconds $TimeoutSeconds
    if ($result.Code -ne 0) { throw "Docker CLI 失败（exit=$($result.Code)）: $($result.Text)" }
    return $result.Text
}

function Wait-HarborImageIdentity {
    param([string]$Node, [object[]]$Components, [int]$TimeoutSeconds)
    $deadline = [DateTime]::UtcNow.AddSeconds($TimeoutSeconds)
    foreach ($component in $Components) {
        $ref = "$($component.repository)@$($component.digest)"
        do {
            $remaining = [int][Math]::Ceiling(($deadline - [DateTime]::UtcNow).TotalSeconds)
            if ($remaining -le 0) { throw "Harbor CRI 身份确认超时: node=$Node image=$ref reason=$reason" }
            try {
                $image = (Invoke-DockerBounded -Arguments @("exec", $Node, "crictl", "inspecti", $ref) -TimeoutSeconds $remaining | ConvertFrom-Json).status
                if ($image.id -cne $component.config_digest) {
                    throw "CRI config digest 不符: actual=$($image.id) expected=$($component.config_digest)"
                }
                if (@($image.repoDigests).Count -eq 1 -and $image.repoDigests[0] -ceq $ref -and @($image.repoTags).Count -eq 0) { break }
                $reason = "repoDigests=$($image.repoDigests -join ',') repoTags=$($image.repoTags -join ',')"
            } catch {
                $reason = $_.Exception.Message
            }
            Start-Sleep -Milliseconds 500
        } while ($true)
    }
}

function Get-ContainerdImageDigest {
    param([string]$Node, [string]$Reference, [int]$TimeoutSeconds, [switch]$AllowMissing)
    $listing = Invoke-DockerBounded -Arguments @("exec", $Node, "ctr", "-n", "k8s.io", "images", "list") -TimeoutSeconds $TimeoutSeconds
    $rows = @($listing -split "`r?`n" | Where-Object { $_ -match "^\s*$([regex]::Escape($Reference))\s+" })
    if ($rows.Count -eq 0 -and $AllowMissing) { return $null }
    if ($rows.Count -ne 1) { throw "Harbor 节点镜像引用缺失或重复: node=$Node image=$Reference" }
    $columns = @($rows[0].Trim() -split '\s+')
    if ($columns.Count -lt 3 -or $columns[2] -cnotmatch '\Asha256:[0-9a-f]{64}\z') {
        throw "Harbor 节点镜像清单格式非法: node=$Node image=$Reference row=$($rows[0])"
    }
    return [string]$columns[2]
}

function Import-HarborBootstrapImages {
    param(
        [string]$KubeconfigPath,
        [object[]]$VerifiedComponents,
        [string]$ImportRepository,
        [string]$ImportTagPrefix,
        [int]$DockerTimeoutSeconds
    )

    if ($ImportRepository -cne 'docker.io/library/chaimir-harbor-bootstrap' -or
        $ImportTagPrefix -cnotmatch '\Ab-[0-9a-f]{32}\z') {
        throw "Harbor bootstrap 导入身份非法: repository=$ImportRepository prefix=$ImportTagPrefix"
    }
    if (-not (Test-Path -LiteralPath $kubeconfigPath -PathType Leaf)) {
        throw "缺少 Harbor kubeconfig: $kubeconfigPath"
    }
    $nodesRaw = & kubectl.exe --kubeconfig $kubeconfigPath get nodes -o json
    if ($LASTEXITCODE -ne 0) {
        throw "无法读取 Harbor 目标节点，拒绝跳过节点预置"
    }
    $nodeDocument = (($nodesRaw -join "`n") | ConvertFrom-Json)
    $nodeItems = @($nodeDocument.items)
    if ($nodeItems.Count -eq 0) {
        throw "Harbor 目标节点为空，拒绝跳过节点预置"
    }
    $kindProviderPattern = [regex]::new('\Akind://docker/(?<cluster>[a-z0-9][a-z0-9.-]*)/(?<node>[a-z0-9][a-z0-9.-]*)\z', [System.Text.RegularExpressions.RegexOptions]::CultureInvariant)
    $targets = @($nodeItems | ForEach-Object {
        $name = [string]$_.metadata.name
        $providerID = [string]$_.spec.providerID
        if ($name -cnotmatch '\A[a-z0-9][a-z0-9.-]*\z') {
            throw "Harbor 目标节点名称非法: node=$name"
        }
        $providerMatch = $kindProviderPattern.Match($providerID)
        if (-not $providerMatch.Success -or $providerMatch.Groups['node'].Value -cne $name) {
            throw "Harbor 目标节点不是可验证的 Docker Kind 节点: node=$name providerID=$providerID"
        }
        [pscustomobject]@{ Name = $name; Cluster = $providerMatch.Groups['cluster'].Value }
    })
    $clusters = @($targets | ForEach-Object { $_.Cluster } | Sort-Object -Unique)
    if ($clusters.Count -ne 1 -or $targets.Count -ne $nodeItems.Count) {
        throw "Harbor kubeconfig 必须指向同一 Docker Kind 集群的完整节点集合"
    }
    $nodes = @($targets | ForEach-Object { $_.Name })
    $clusterName = [string]$clusters[0]
    $expectedRefs = @($VerifiedComponents | ForEach-Object { "$($_.repository)@$($_.digest)" })
    $nodeWorkspace = "/var/lib/chaimir/harbor-bootstrap-$([Guid]::NewGuid().ToString('N'))"
    foreach ($node in $nodes) {
        $nodeInfo = Invoke-DockerBounded -Arguments @("inspect", "--format", "{{ index .Config.Labels `"io.x-k8s.kind.cluster`" }}|{{ .State.Running }}", $node) -TimeoutSeconds $DockerTimeoutSeconds
        if ($nodeInfo.Trim() -ne "$clusterName|true") {
            throw "Harbor 节点容器身份或状态非法: node=$node cluster=$clusterName actual=$nodeInfo"
        }
        $temporaryRefs = [System.Collections.Generic.List[string]]::new()
        try {
            [void](Invoke-DockerBounded -Arguments @("exec", $node, "mkdir", "-p", $nodeWorkspace) -TimeoutSeconds 60)
            foreach ($component in $VerifiedComponents) {
                $componentID = [string]$component.id
                $archivePath = [string]$component.oci_path
                $archiveDigest = [string]$component.oci_sha256
                if ($componentID -cnotmatch '\A[a-z0-9-]+\z' -or
                    $archiveDigest -cnotmatch '\Asha256:[0-9a-f]{64}\z' -or
                    -not (Test-Path -LiteralPath $archivePath -PathType Leaf)) {
                    throw "Harbor OCI 组件归档缺失或证据非法: component=$componentID path=$archivePath"
                }
                $archiveName = "$componentID.oci.tar"
                $nodeArchivePath = "$nodeWorkspace/$archiveName"
                $sourceRef = "${ImportRepository}:$ImportTagPrefix-$componentID"
                $actualArchiveDigest = "sha256:" + (Get-FileHash -LiteralPath $archivePath -Algorithm SHA256).Hash.ToLowerInvariant()
                if ($actualArchiveDigest -cne $archiveDigest) {
                    throw "Harbor $componentID OCI archive 主机摘要不匹配: expected=$archiveDigest actual=$actualArchiveDigest"
                }
                $existingTemporaryDigest = Get-ContainerdImageDigest -Node $node -Reference $sourceRef -TimeoutSeconds $DockerTimeoutSeconds -AllowMissing
                if ($existingTemporaryDigest -and $existingTemporaryDigest -cne [string]$component.digest) {
                    throw "Harbor 节点现有批次导入引用 digest 不符，拒绝覆盖: node=$node component=$componentID actual=$existingTemporaryDigest"
                }
                $canonicalRef = "$($component.repository)@$($component.digest)"
                $existingCanonicalDigest = Get-ContainerdImageDigest -Node $node -Reference $canonicalRef -TimeoutSeconds $DockerTimeoutSeconds -AllowMissing
                if ($existingCanonicalDigest -and $existingCanonicalDigest -cne [string]$component.digest) {
                    throw "Harbor 节点现有 canonical 引用 digest 不符，拒绝覆盖: node=$node component=$componentID actual=$existingCanonicalDigest"
                }
                if (-not $existingCanonicalDigest) {
                    if (-not $existingTemporaryDigest) {
                        [void](Invoke-DockerBounded -Arguments @("cp", $archivePath, "${node}:$nodeArchivePath") -TimeoutSeconds $DockerTimeoutSeconds)
                        $received = Invoke-DockerBounded -Arguments @("exec", $node, "sha256sum", $nodeArchivePath) -TimeoutSeconds 60
                        if ("sha256:$(($received.Trim() -split '\s+', 2)[0])" -cne $archiveDigest) {
                            throw "Harbor 节点 $componentID OCI archive 摘要不匹配: node=$node"
                        }
                        [void](Invoke-DockerBounded -Arguments @("exec", $node, "ctr", "-n", "k8s.io", "images", "import", "--base-name", $ImportRepository, $nodeArchivePath) -TimeoutSeconds $DockerTimeoutSeconds)
                    }
                    $temporaryRefs.Add($sourceRef)
                    $actualManifestDigest = Get-ContainerdImageDigest -Node $node -Reference $sourceRef -TimeoutSeconds $DockerTimeoutSeconds
                    if ($actualManifestDigest -cne [string]$component.digest) {
                        throw "Harbor 节点导入 manifest digest 与签名证据不符: node=$node component=$componentID expected=$($component.digest) actual=$actualManifestDigest"
                    }
                    [void](Invoke-DockerBounded -Arguments @("exec", $node, "ctr", "-n", "k8s.io", "images", "tag", $sourceRef, $canonicalRef) -TimeoutSeconds $DockerTimeoutSeconds)
                } elseif ($existingTemporaryDigest) {
                    $temporaryRefs.Add($sourceRef)
                }
                if ((Get-ContainerdImageDigest -Node $node -Reference $canonicalRef -TimeoutSeconds $DockerTimeoutSeconds) -cne [string]$component.digest) {
                    throw "Harbor 节点 canonical manifest digest 不匹配: node=$node component=$componentID"
                }
                try { [void](Invoke-DockerBounded -Arguments @("exec", $node, "rm", "-f", $nodeArchivePath) -TimeoutSeconds 60) } catch { Write-Warning "清理节点 OCI archive 失败: node=$node component=$componentID" }
            }
            $availableRefs = @((Invoke-DockerBounded -Arguments @("exec", $node, "ctr", "-n", "k8s.io", "images", "list", "-q") -TimeoutSeconds $DockerTimeoutSeconds) -split "`r?`n" | ForEach-Object { $_.Trim() } | Where-Object { $_ })
            foreach ($expectedRef in $expectedRefs) {
                if ($availableRefs -notcontains $expectedRef) {
                    throw "Harbor 节点缺少已预置组件: node=$node image=$expectedRef"
                }
            }
            foreach ($temporaryRef in $temporaryRefs) {
                if ($availableRefs -notcontains $temporaryRef) {
                    throw "Harbor OCI 引导临时引用缺失，拒绝跳过清理: node=$node image=$temporaryRef"
                }
            }
            $bootstrapTemporaryPattern = '^' + [regex]::Escape($ImportRepository) + '(?::b-[0-9a-f]{32}-[a-z0-9-]+|@sha256:[0-9a-f]{64})$'
            $bootstrapTemporaryRefs = @($availableRefs | Where-Object { $_ -cmatch $bootstrapTemporaryPattern })
            foreach ($temporaryRef in $bootstrapTemporaryRefs) {
                [void](Invoke-DockerBounded -Arguments @("exec", $node, "ctr", "-n", "k8s.io", "images", "rm", $temporaryRef) -TimeoutSeconds $DockerTimeoutSeconds)
            }
            $temporaryRefs.Clear()
            $availableRefs = @((Invoke-DockerBounded -Arguments @("exec", $node, "ctr", "-n", "k8s.io", "images", "list", "-q") -TimeoutSeconds $DockerTimeoutSeconds) -split "`r?`n" | ForEach-Object { $_.Trim() } | Where-Object { $_ })
            foreach ($expectedRef in $expectedRefs) {
                if ($availableRefs -notcontains $expectedRef) {
                    throw "清理引导临时引用后丢失 Harbor 组件: node=$node image=$expectedRef"
                }
            }
            if (@($availableRefs | Where-Object { $_ -cmatch $bootstrapTemporaryPattern }).Count -ne 0) {
                throw "Harbor 引导临时引用清理后仍有残留: node=$node"
            }
            Wait-HarborImageIdentity -Node $node -Components $VerifiedComponents -TimeoutSeconds $DockerTimeoutSeconds
            Write-Output "preloaded_node=$node components=$($expectedRefs.Count)"
        }
        finally {
            foreach ($temporaryRef in $temporaryRefs) {
                try { [void](Invoke-DockerBounded -Arguments @("exec", $node, "ctr", "-n", "k8s.io", "images", "rm", $temporaryRef) -TimeoutSeconds 60) } catch { }
            }
            try { [void](Invoke-DockerBounded -Arguments @("exec", $node, "rm", "-rf", $nodeWorkspace) -TimeoutSeconds 60) } catch { Write-Warning "清理节点 Harbor bootstrap 工作区失败: node=$node path=$nodeWorkspace" }
        }
    }
}

$RepoRoot = (Resolve-Path -LiteralPath $RepoRoot).Path
Import-Module (Join-Path $RepoRoot "images\\lib\\ImageMetadata.psm1") -Force
if ([string]::IsNullOrWhiteSpace($ConfigPath)) {
    $ConfigPath = Join-Path $RepoRoot "deploy\config\chaimir.env"
}
$ConfigPath = [System.IO.Path]::GetFullPath($ConfigPath)
$config = Read-ChaimirEnvFile -Path $ConfigPath -RequiredKeys @(
    "SUPPLY_CHAIN_REGISTRY", "SUPPLY_CHAIN_REGISTRY_ENDPOINT", "SUPPLY_CHAIN_HARBOR_EXTERNAL_URL", "IMAGE_REGISTRY",
    "SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR"
)
$registry = Get-ChaimirCanonicalRegistry -Config $config
$lockPath = Join-Path $RepoRoot "deploy\charts\harbor\bootstrap.lock.json"
$lock = Get-Content -LiteralPath $lockPath -Raw | ConvertFrom-Json
$chartVersion = [string]$lock.chart.version
if ($chartVersion -notmatch '\A[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.+-]+)?\z') {
    throw "Harbor bootstrap.lock.json 的 chart.version 非法: $chartVersion"
}

if ([string]::IsNullOrWhiteSpace($EvidencePath)) {
    $EvidencePath = Get-RequiredConfigValue -Config $config -Key "SUPPLY_CHAIN_HARBOR_BOOTSTRAP_EVIDENCE_PATH"
}
$EvidencePath = Resolve-RepoPath -BasePath $RepoRoot -Path $EvidencePath -Description "Harbor bootstrap 证据"
$evidenceDirectory = Split-Path -Parent $EvidencePath
if (-not (Test-Path -LiteralPath $EvidencePath -PathType Leaf)) { throw "缺少 Harbor bootstrap 批次指针: $EvidencePath" }
$pointer = Get-Content -LiteralPath $EvidencePath -Raw | ConvertFrom-Json
$runID = $pointer.run_id
if ($runID -isnot [string] -or $runID -cnotmatch '\A[0-9a-f]{32}\z') { throw 'Harbor bootstrap 批次指针 run_id 非法' }
$evidenceFile = Join-Path $evidenceDirectory "runs/$runID/bootstrap-evidence.json"
$evidenceSignaturePath = "$evidenceFile.sig"

$OutputDirectory = Resolve-RepoPath -BasePath $RepoRoot -Path $OutputDirectory -Description "Harbor chart 输出目录"
$bootstrapRoot = Join-Path $RepoRoot ".tmp\harbor-bootstrap"
$installRoot = Split-Path -Parent $OutputDirectory
if ((Split-Path -Parent $installRoot) -ne $bootstrapRoot -or (Split-Path -Leaf $installRoot) -cnotmatch '\Ahelm\.[a-zA-Z0-9]{8}\z' -or
    (Split-Path -Leaf $OutputDirectory) -cne 'chart' -or
    [IO.Path]::GetFullPath($KubeconfigPath) -ne (Join-Path $installRoot 'harbor.kubeconfig') -or
    -not (Test-Path -LiteralPath $KubeconfigPath -PathType Leaf) -or
    -not (Test-Path -LiteralPath $OutputDirectory -PathType Container) -or (Get-ChildItem -LiteralPath $OutputDirectory -Force | Select-Object -First 1)) {
    throw "Harbor 安装需要同一批次下的 harbor.kubeconfig 和空 chart 目录"
}

$cosignImage = (Read-ChaimirDeploymentToolLock -RepoRoot $RepoRoot)['SUPPLY_CHAIN_COSIGN_IMAGE']
$cosignDirectory = Resolve-RepoPath -BasePath (Join-Path $RepoRoot "deploy") -Path (Get-RequiredConfigValue -Config $config -Key "SUPPLY_CHAIN_COSIGN_KEY_HOST_DIR") -Description "Cosign 密钥目录"
$cosignPublicKey = Join-Path $cosignDirectory "cosign.pub"
if (-not (Test-Path -LiteralPath $cosignPublicKey -PathType Leaf)) {
    throw "缺少 Harbor bootstrap 验签公钥: $cosignPublicKey"
}
if (-not (Test-Path -LiteralPath $evidenceFile -PathType Leaf) -or -not (Test-Path -LiteralPath $evidenceSignaturePath -PathType Leaf)) {
    throw "缺少 Harbor bootstrap 批次证据或签名: $runID"
}
# Bind the bytes PowerShell parses to the private copy seen by Cosign.
$snapshotDirectory = Join-Path $OutputDirectory "evidence-$([Guid]::NewGuid().ToString('N'))"
$snapshotPath = Join-Path $snapshotDirectory "bootstrap.json"
$snapshotSignaturePath = "$snapshotPath.sig"
[void][System.IO.Directory]::CreateDirectory($snapshotDirectory)
try {
    [System.IO.File]::WriteAllBytes($snapshotPath, [System.IO.File]::ReadAllBytes($evidenceFile))
    [System.IO.File]::WriteAllBytes($snapshotSignaturePath, [System.IO.File]::ReadAllBytes($evidenceSignaturePath))
    Invoke-CosignVerifyBlob -CosignImage $cosignImage -EvidenceDirectory $snapshotDirectory -CosignPublicKey $cosignPublicKey -BlobPath $snapshotPath -SignaturePath $snapshotSignaturePath -Description "Harbor bootstrap 证据"
    $evidence = Get-Content -LiteralPath $snapshotPath -Raw | ConvertFrom-Json
}
finally {
    [System.IO.File]::Delete($snapshotSignaturePath)
    [System.IO.File]::Delete($snapshotPath)
    [System.IO.Directory]::Delete($snapshotDirectory)
}
$actualLockDigest = "sha256:" + (Get-FileHash -LiteralPath $lockPath -Algorithm SHA256).Hash.ToLowerInvariant()
$builderPath = Join-Path $RepoRoot 'deploy/scripts/prepare-harbor-sources.py'
Assert-Sha256 -Path $builderPath -Expected $evidence.builder_sha256 -Description 'Harbor source builder'
if ($evidence.scanner -cne (Read-ChaimirTrivyLock -RepoRoot $RepoRoot)['SUPPLY_CHAIN_TRIVY_IMAGE'] -or
    $lock.schema_version -ne 2 -or $evidence.schema_version -ne 2 -or [string]$evidence.chart_archive_sha256 -cne [string]$lock.chart.archive_sha256 -or
    [string]$evidence.lock_sha256 -cne $actualLockDigest -or [string]$evidence.platform -cne [string]$lock.platform -or
    [string]$lock.platform -cne 'linux/amd64' -or [int]$lock.admission.max_high -ne 0 -or
    [int]$lock.admission.max_critical -ne 0 -or $lock.admission.require_sbom -ne $true -or
    $lock.admission.require_signed_component_archives -ne $true -or $lock.admission.require_node_preload -ne $true) {
    throw "Harbor bootstrap 证据版本或 chart 摘要不匹配"
}
$importRepository = [string]$evidence.import_repository
$importTagPrefix = [string]$evidence.import_tag_prefix
if ($importRepository -cne 'docker.io/library/chaimir-harbor-bootstrap' -or $importTagPrefix -cne "b-$runID") {
    throw "Harbor bootstrap 节点导入身份非法: repository=$importRepository prefix=$importTagPrefix"
}
$expectedComponents = @($lock.topology.components)
$evidenceComponents = @($evidence.components)
if ($expectedComponents.Count -eq 0 -or $evidenceComponents.Count -ne $expectedComponents.Count) {
    throw "Harbor bootstrap 组件数量不完整: expected=$($expectedComponents.Count) actual=$($evidenceComponents.Count)"
}
$evidenceByID = @{}
foreach ($component in $evidenceComponents) {
    $id = [string]$component.id
    if ([string]::IsNullOrWhiteSpace($id) -or $evidenceByID.ContainsKey($id)) {
        throw "Harbor bootstrap 证据含有缺失或重复组件 id"
    }
    $evidenceByID[$id] = $component
}

$generatedValues = [System.Collections.Generic.List[string]]::new()
$declaredPaths = [System.Collections.Generic.HashSet[string]]::new([System.StringComparer]::Ordinal)
$generatedValues.Add("# 由 initialize-harbor-bootstrap.ps1 从已签名 bootstrap 证据生成，禁止手工编辑。")
$generatedValues.Add("imagePullPolicy: IfNotPresent")
$generatedValues.Add("expose:")
$generatedValues.Add("  type: ingress")
$generatedValues.Add("metrics:")
$generatedValues.Add("  enabled: false")
$verifiedComponents = [System.Collections.Generic.List[object]]::new()
foreach ($expected in $expectedComponents) {
    $id = [string]$expected.id
    if ($id -cnotmatch '\A[a-z0-9-]+\z' -or -not $evidenceByID.ContainsKey($id)) {
        throw "Harbor bootstrap 证据缺少组件: $id"
    }
    $actual = $evidenceByID[$id]
    $repository = [string]$actual.repository
    $digest = [string]$actual.digest
    $expectedRepository = "$registry/$([string]$expected.image)"
    if ([string]$actual.id -cne $id -or $repository -cne $expectedRepository -or $digest -cnotmatch '\Asha256:[0-9a-f]{64}\z') {
        throw "Harbor bootstrap 组件引用非法: $id"
    }
    if ([int]$actual.trivy_high -ne 0 -or [int]$actual.trivy_critical -ne 0 -or [int]$actual.trivy_secrets -ne 0) {
        throw "Harbor bootstrap 组件未通过漏洞门禁: $id"
    }
    if ([string]$actual.trivy_report.file -cne "runs/$runID/trivy/$id.json" -or
        [string]$actual.sbom.file -cne "runs/$runID/sbom/$id.cdx.json" -or
        [string]$actual.oci_file -cne "runs/$runID/oci/components/$id.oci.tar") {
        throw "Harbor bootstrap 组件产物不属于当前签名批次: $id"
    }
    $trivyPath = Join-Path $evidenceDirectory $actual.trivy_report.file
    Assert-Sha256 -Path $trivyPath -Expected $actual.trivy_report.sha256 -Description "$id Trivy 报告"
    $policyFailure = Get-ChaimirTrivyPolicyFailure -Path $trivyPath -Image $id -ConfigDigest $actual.config_digest
    if ($policyFailure) { throw $policyFailure }
    $ociPath = Join-Path $evidenceDirectory $actual.oci_file
    Assert-Sha256 -Path $ociPath -Expected $actual.oci_sha256 -Description "$id OCI archive"
    $sbomPath = Join-Path $evidenceDirectory $actual.sbom.file
    Assert-Sha256 -Path $sbomPath -Expected $actual.sbom.sha256 -Description "$id SBOM"
    Assert-ChaimirTrivySbom -Path $sbomPath -ConfigDigest $actual.config_digest
    $verifiedComponents.Add([pscustomobject]@{
        id = $id
        repository = $repository
        digest = $digest
        config_digest = [string]$actual.config_digest
        oci_path = $ociPath
        oci_sha256 = [string]$actual.oci_sha256
    })
    Add-ImageValues -Lines $generatedValues -DeclaredPaths $declaredPaths -ValuesPath ([string]$expected.values_path) -Repository $repository -Digest $digest
    if ($id -ceq 'jobservice') {
        $generatedValues.Add(@"
  initContainers:
    - name: wait-for-core
      image: $repository@$digest
      imagePullPolicy: IfNotPresent
      env:
        - name: CORE_URL
          valueFrom:
            configMapKeyRef:
              name: harbor-jobservice-env
              key: CORE_URL
      command: ["curl"]
      args: ["-fsS", "--retry", "60", "--retry-all-errors", "--retry-delay", "2", "--retry-max-time", "120", "--max-time", "5", "`$(CORE_URL)/api/v2.0/ping"]
"@)
    }
}

$archiveDirectory = Join-Path $bootstrapRoot "chart"
$archivePath = Join-Path $archiveDirectory "harbor-$chartVersion.tgz"
# Harbor 是供应链启动根；安装阶段只接受已由签名 bootstrap 证据约束的本地固定归档，
# 禁止在恢复或部署时从公网重新下载 chart，避免引入未审计的传输输入。
Assert-Sha256 -Path $archivePath -Expected ([string]$lock.chart.archive_sha256) -Description "Harbor chart 归档"
$chartDirectory = Join-Path $OutputDirectory "harbor"
try {
    # Windows bsdtar treats a drive-letter archive path as remote.
    Push-Location $archiveDirectory
    & tar -xzf (Split-Path -Leaf $archivePath) -C $OutputDirectory
    if ($LASTEXITCODE -ne 0) {
        throw "解压 Harbor chart 失败"
    }
}
finally {
    Pop-Location
}
if (-not (Test-Path -LiteralPath (Join-Path $chartDirectory "Chart.yaml") -PathType Leaf)) {
    throw "Harbor chart 归档结构非法"
}
Patch-HarborChart -ChartDirectory $chartDirectory
$generatedValuesPath = Join-Path $OutputDirectory "bootstrap-images.values.yaml"
[System.IO.File]::WriteAllLines($generatedValuesPath, $generatedValues, [System.Text.UTF8Encoding]::new($false))

Write-Output "chart_directory=$chartDirectory"
Write-Output "generated_values=$generatedValuesPath"

Import-HarborBootstrapImages -KubeconfigPath $KubeconfigPath `
    -VerifiedComponents $verifiedComponents.ToArray() -ImportRepository $importRepository -ImportTagPrefix $importTagPrefix `
    -DockerTimeoutSeconds $DockerTimeoutSeconds
