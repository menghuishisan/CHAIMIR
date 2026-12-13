Import-Module (Join-Path $PSScriptRoot '../../../images/lib/ImageMetadata.psm1') -ErrorAction Stop

function Resolve-ChaimirGvisorImage {
    param([Parameter(Mandatory)][string]$RepoRoot)

    $catalog = Get-ChaimirImageCatalog -ImagesRoot (Join-Path $RepoRoot 'images')
    $entry = $catalog['infra/gvisor']
    if ($null -eq $entry -or -not $entry.Deployable) { throw "gVisor release is blocked: $($entry.BlockReason)" }
    $path = Join-Path $RepoRoot 'deploy/config/chaimir.env'
    $config = Read-ChaimirEnvFile -Path $path -RequiredKeys @('IMAGE_REGISTRY', 'PLATFORM_IMAGE_ATTESTATIONS_JSON')
    $registry = Get-ChaimirCanonicalRegistry -Config $config
    $lock = Read-ChaimirDigestLock -Path (Join-Path $RepoRoot 'images/image-digests.lock') -Required
    $proofs = Read-ChaimirPlatformAttestations -Json $config['PLATFORM_IMAGE_ATTESTATIONS_JSON'] -Registry $registry -Source $path
    $proof = $proofs['infra/gvisor']
    if (-not $lock.ContainsKey('infra/gvisor') -or $null -eq $proof -or -not $proof.Passed -or
        $proof.Digest -cne $lock['infra/gvisor']) {
        throw 'gVisor immutable artifact is not approved: infra/gvisor; complete scanning, signing, verification and promotion first'
    }
    return Resolve-ChaimirLockedImageReference -Lock $lock -Registry $registry -LogicalImage 'infra/gvisor'
}

function Invoke-GvisorKubectl {
    param([string[]]$KubectlArguments, [string[]]$Arguments, [int]$TimeoutSeconds = 60, [string]$WorkingDirectory)

    $executable = if ([Environment]::OSVersion.Platform -eq [PlatformID]::Win32NT) { 'kubectl.exe' } else { 'kubectl' }
    $result = Invoke-ChaimirProcess -FilePath $executable -Arguments ($KubectlArguments + @('--request-timeout=30s') + $Arguments) -TimeoutSeconds $TimeoutSeconds -WorkingDirectory $WorkingDirectory
    if ($result.Code -ne 0) { throw "gVisor Kubernetes operation failed ($($result.Code)): $($result.Text)" }
    return $result.Stdout.Trim()
}

function Get-ChaimirGvisorNodeState {
    param([Parameter(Mandatory)][string[]]$KubectlArguments, [switch]$EligibleOnly)

    $limits = Get-Content -LiteralPath (Join-Path $PSScriptRoot '../../components/gvisor/process-limits.json') -Raw | ConvertFrom-Json
    $nproc = @($limits.rlimits | Where-Object type -eq 'RLIMIT_NPROC')
    if ($nproc.Count -ne 1 -or $nproc[0].hard -le 0) { throw 'Invalid gVisor NPROC limit' }
    $query = @('get', 'nodes', '-o', 'json')
    if ($EligibleOnly) { $query += @('-l', 'chaimir.io/runtime-gvisor=true') }
    $nodes = (Invoke-GvisorKubectl $KubectlArguments $query | ConvertFrom-Json).items
    if (@($nodes).Count -eq 0) { throw 'No gVisor target nodes' }
    foreach ($node in $nodes) {
        $name = [string]$node.metadata.name
        $config = Invoke-GvisorKubectl $KubectlArguments @('get', '--raw', "/api/v1/nodes/$name/proxy/configz") | ConvertFrom-Json
        $kubelet = $config.kubeletconfig
        $podPids = $kubelet.podPidsLimit
        $systemPid = 0; $kubePid = 0
        if (($podPids -isnot [int] -and $podPids -isnot [long]) -or $podPids -lt ($nproc[0].hard * 4) -or
            -not [int]::TryParse([string]$kubelet.systemReserved.pid, [ref]$systemPid) -or $systemPid -le 0 -or
            -not [int]::TryParse([string]$kubelet.kubeReserved.pid, [ref]$kubePid) -or $kubePid -le 0) {
            throw "$name lacks the kubelet PID budget or system/service reservations"
        }
        [pscustomobject]@{ Name = $name; Labels = $node.metadata.labels }
    }
}

function Assert-ChaimirGvisorRuntimeClass {
    param([Parameter(Mandatory)][string[]]$KubectlArguments)

    $runtime = Invoke-GvisorKubectl $KubectlArguments @('get', 'runtimeclass', 'gvisor', '-o', 'json') | ConvertFrom-Json
    if ($runtime.handler -cne 'runsc' -or $runtime.scheduling.nodeSelector.'chaimir.io/runtime-gvisor' -cne 'true') {
        throw 'gVisor RuntimeClass handler or node selector does not match the platform contract'
    }
}

# The management RuntimeClass has no selector because kubelet also checks selectors on bound Pods.
function Invoke-ChaimirGvisorKernelProbe {
    param(
        [Parameter(Mandatory)][string[]]$KubectlArguments,
        [Parameter(Mandatory)][string[]]$Nodes,
        [Parameter(Mandatory)][string]$WorkspaceImage
    )

    $secret = Invoke-GvisorKubectl $KubectlArguments @('-n', 'kube-system', 'get', 'secret', 'chaimir-harbor-pull', '-o', 'name')
    if ($secret -cne 'secret/chaimir-harbor-pull') { throw 'kube-system Harbor pull credential is missing' }
    $probeClass = 'chaimir-gvisor-check-' + [guid]::NewGuid().ToString('N')
    $directory = Join-Path ([IO.Path]::GetTempPath()) $probeClass
    [void][IO.Directory]::CreateDirectory($directory)
    $path = Join-Path $directory 'runtimeclass.json'
    $runtime = @{ apiVersion = 'node.k8s.io/v1'; kind = 'RuntimeClass'; metadata = @{ name = $probeClass }; handler = 'runsc' } | ConvertTo-Json -Depth 5 -Compress
    [IO.File]::WriteAllText($path, $runtime, [Text.UTF8Encoding]::new($false))
    $batchError = $null
    try {
        [void](Invoke-GvisorKubectl $KubectlArguments @('create', '-f', 'runtimeclass.json') -WorkingDirectory $directory)
        foreach ($node in $Nodes) {
            $pod = 'gvisor-check-' + [guid]::NewGuid().ToString('N')
            $spec = @{
                spec = @{
                    runtimeClassName = $probeClass; nodeName = $node
                    automountServiceAccountToken = $false; enableServiceLinks = $false
                    imagePullSecrets = @(@{ name = 'chaimir-harbor-pull' })
                    securityContext = @{ runAsUser = 0; runAsGroup = 0; seccompProfile = @{ type = 'RuntimeDefault' } }
                    containers = @(@{
                        name = $pod
                        securityContext = @{ allowPrivilegeEscalation = $false; readOnlyRootFilesystem = $true; capabilities = @{ drop = @('ALL'); add = @('SYSLOG') } }
                        resources = @{ requests = @{ cpu = '50m'; memory = '64Mi' }; limits = @{ cpu = '250m'; memory = '256Mi' } }
                    })
                }
            } | ConvertTo-Json -Depth 20 -Compress
            $probeError = $null
            try {
                $arguments = @('-n', 'kube-system', 'run', $pod, '--attach=true', '--restart=Never', '--pod-running-timeout=120s',
                    "--image=$WorkspaceImage", '--override-type=strategic', "--overrides=$spec", '--', 'dmesg')
                $output = Invoke-GvisorKubectl $KubectlArguments $arguments -TimeoutSeconds 180
                if ($output -notmatch '(?m)^\[[ \t]*[0-9]+\.[0-9]+\][ \t]+Starting gVisor\.\.\.[ \t]*\r?$') {
                    throw "$node did not return the gVisor kernel startup marker"
                }
            } catch {
                $probeError = $_
                throw
            } finally {
                try {
                    [void](Invoke-GvisorKubectl $KubectlArguments @('-n', 'kube-system', 'delete', 'pod', $pod, '--ignore-not-found=true', '--wait=true', '--timeout=30s'))
                } catch {
                    if ($null -ne $probeError) { throw "$($probeError.Exception.Message); probe cleanup failed: $($_.Exception.Message)" }
                    throw
                }
            }
            Write-Host "$node started the locked workspace image with the gVisor kernel"
        }
    } catch {
        $batchError = $_
        throw
    } finally {
        try {
            [void](Invoke-GvisorKubectl $KubectlArguments @('delete', 'runtimeclass', $probeClass, '--ignore-not-found=true', '--wait=true', '--timeout=30s'))
        } catch {
            if ($null -ne $batchError) { throw "$($batchError.Exception.Message); management RuntimeClass cleanup failed: $($_.Exception.Message)" }
            throw
        } finally {
            [IO.File]::Delete($path)
            [IO.Directory]::Delete($directory)
        }
    }
}

Export-ModuleMember -Function Resolve-ChaimirGvisorImage, Get-ChaimirGvisorNodeState, Assert-ChaimirGvisorRuntimeClass, Invoke-ChaimirGvisorKernelProbe
