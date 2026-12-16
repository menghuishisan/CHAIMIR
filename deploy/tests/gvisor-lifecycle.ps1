[CmdletBinding()]
param([string]$KubeconfigPath)
$ErrorActionPreference = 'Stop'
$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '../..')).Path
Import-Module (Join-Path $repoRoot 'images/lib/ImageMetadata.psm1') -ErrorAction Stop
$module = Import-Module (Join-Path $repoRoot 'deploy/scripts/lib/GvisorRuntime.psm1') -PassThru
$fixture = Join-Path ([IO.Path]::GetTempPath()) ('chaimir-gvisor-' + [guid]::NewGuid().ToString('N'))
$probe = @{ Case = ''; Calls = @(); Runs = @(); Classes = @(); ClassName = '' }
$image = 'registry.chaimir.io/tool/workspace@sha256:' + ('a' * 64)
$target = @('--kubeconfig', $fixture, '--context', 'fixture')

function Assert-Rejected {
    param([scriptblock]$Action, [string]$Reason)
    $rejected = $false
    try { & $Action } catch { $rejected = $true }
    if (-not $rejected) { throw "Accepted $Reason" }
}

try {
    & $module {
        param($Probe)
        $script:probe = $Probe
        function script:Invoke-ChaimirProcess {
            param([string]$FilePath, [string[]]$Arguments, [int]$TimeoutSeconds, [string]$WorkingDirectory)
            if ($FilePath -notin @('kubectl', 'kubectl.exe') -or $TimeoutSeconds -notin @(60,180) -or
                $Arguments[0] -cne '--kubeconfig' -or $Arguments[2] -cne '--context' -or $Arguments[3] -cne 'fixture') {
                throw 'Missing explicit bounded Kubernetes target'
            }
            $argsOnly = @($Arguments | Select-Object -Skip 5)
            $script:probe.Calls += ,$argsOnly
            $text = ''; $code = 0
            switch ($argsOnly[0]) {
                'create' {
                    $runtime = Get-Content -LiteralPath (Join-Path $WorkingDirectory $argsOnly[2]) -Raw | ConvertFrom-Json
                    if ($runtime.handler -cne 'runsc' -or $runtime.scheduling -or
                        $runtime.metadata.name -cnotmatch '^chaimir-gvisor-check-[0-9a-f]{32}$') { throw 'Unsafe management RuntimeClass' }
                    $script:probe.ClassName = $runtime.metadata.name
                    $script:probe.Classes += $runtime
                    if ($script:probe.Case -ceq 'class-create-failed') { $code = 44 }
                }
                'delete' {
                    if ($argsOnly[1] -cne 'runtimeclass' -or $argsOnly[2] -cne $script:probe.ClassName) { throw 'Unowned management RuntimeClass deletion' }
                    if ($script:probe.Case -ceq 'class-cleanup-failed') { $code = 45 }
                }
                'get' {
                    switch ($argsOnly[1]) {
                        'nodes' {
                            $nodes = @('node-a','node-b') | ForEach-Object { @{ metadata = @{ name = $_; labels = @{ 'chaimir.io/runtime-gvisor' = 'true' } } } }
                            $text = @{ items = $nodes } | ConvertTo-Json -Depth 8 -Compress
                        }
                        '--raw' {
                            $cfg = @{ podPidsLimit = 2048; systemReserved = @{ pid = '1000' }; kubeReserved = @{ pid = '1000' } }
                            switch ($script:probe.Case) {
                                'string-pids' { $cfg.podPidsLimit = '2048' }
                                'no-pids' { $cfg.Remove('podPidsLimit') }
                                'no-headroom' { $cfg.podPidsLimit = 512 }
                                'no-system-reservation' { $cfg.systemReserved.pid = '0' }
                                'invalid-reservation' { $cfg.kubeReserved.pid = 'bad' }
                            }
                            $text = @{ kubeletconfig = $cfg } | ConvertTo-Json -Depth 8 -Compress
                        }
                        'runtimeclass' {
                            $runtime = @{ handler = 'runsc'; scheduling = @{ nodeSelector = @{ 'chaimir.io/runtime-gvisor' = 'true' } } }
                            if ($script:probe.Case -eq 'wrong-handler') { $runtime.handler = 'runc' }
                            if ($script:probe.Case -eq 'wrong-selector') { $runtime.scheduling.nodeSelector.Clear() }
                            $text = $runtime | ConvertTo-Json -Depth 8 -Compress
                        }
                        default { throw 'Unexpected Kubernetes read' }
                    }
                }
                '-n' {
                    switch ($argsOnly[2]) {
                        'get' {
                            if ($script:probe.Case -eq 'missing-secret') { $code = 1 } else { $text = 'secret/chaimir-harbor-pull' }
                        }
                        'run' {
                            $script:probe.Runs += ,$argsOnly
                            $spec = ($argsOnly | Where-Object { $_ -like '--overrides=*' }).Substring(12) | ConvertFrom-Json
                            if ($spec.spec.runtimeClassName -cne $script:probe.ClassName) { throw 'Probe used a selector-constrained RuntimeClass' }
                            $text = '[    0.000000] Starting gVisor...'
                            if ($script:probe.Case -eq 'no-marker') { $text = 'pod/gvisor-check created' }
                            if ($script:probe.Case -in @('command-failed','command-and-cleanup-failed')) { $code = 42 }
                            if ($script:probe.Case -eq 'run-timeout') { $code = 124 }
                        }
                        'delete' { if ($script:probe.Case -in @('cleanup-failed','command-and-cleanup-failed')) { $code = 43 } }
                        default { throw 'Unexpected Kubernetes write' }
                    }
                }
                default { throw 'Unexpected Kubernetes command' }
            }
            return @{ Code = $code; Stdout = $text; Stderr = ''; Text = $text }
        }
    } $probe

    $states = @(Get-ChaimirGvisorNodeState -KubectlArguments $target)
    if (($states.Name -join ',') -cne 'node-a,node-b') { throw 'Node coverage is incomplete' }
    foreach ($case in 'string-pids','no-pids','no-headroom','no-system-reservation','invalid-reservation') {
        $probe.Case = $case
        Assert-Rejected { Get-ChaimirGvisorNodeState -KubectlArguments $target } $case
    }
    foreach ($case in 'wrong-handler','wrong-selector') {
        $probe.Case = $case
        Assert-Rejected { Assert-ChaimirGvisorRuntimeClass -KubectlArguments $target } $case
    }
    foreach ($case in 'no-marker','command-failed','run-timeout','cleanup-failed','command-and-cleanup-failed','class-cleanup-failed') {
        $probe.Case = $case; $probe.Calls = @(); $probe.Runs = @()
        Assert-Rejected { Invoke-ChaimirGvisorKernelProbe -KubectlArguments $target -Nodes @('node-a') -WorkspaceImage $image } $case
        $cleanups = @($probe.Calls | Where-Object { $_[2] -ceq 'delete' })
        if ($cleanups.Count -ne 1 -or $cleanups[0][4] -cne $probe.Runs[0][3]) { throw "Lost probe cleanup: $case" }
        if (@($probe.Calls | Where-Object { $_[0] -ceq 'delete' }).Count -ne 1) { throw "Lost management RuntimeClass cleanup: $case" }
    }
    $probe.Case = 'class-create-failed'; $probe.Runs = @(); $probe.Calls = @()
    Assert-Rejected { Invoke-ChaimirGvisorKernelProbe -KubectlArguments $target -Nodes @('node-a') -WorkspaceImage $image } 'management RuntimeClass failure'
    if ($probe.Runs.Count -or @($probe.Calls | Where-Object { $_[0] -ceq 'delete' }).Count -ne 1) { throw 'Class creation failure ran a Pod or skipped uncertain-result cleanup' }
    $probe.Case = 'command-and-cleanup-failed'
    try { Invoke-ChaimirGvisorKernelProbe -KubectlArguments $target -Nodes @('node-a') -WorkspaceImage $image } catch {
        if ($_.Exception.Message -notmatch '\(42\)' -or $_.Exception.Message -notmatch '\(43\)') { throw 'Cleanup hid the original kernel failure' }
    }
    $probe.Case = 'missing-secret'; $probe.Runs = @()
    Assert-Rejected { Invoke-ChaimirGvisorKernelProbe -KubectlArguments $target -Nodes @('node-a') -WorkspaceImage $image } 'missing registry credential'
    if ($probe.Runs.Count) { throw 'Created a probe before verifying its registry credential' }
    $probe.Case = ''; $probe.Runs = @()
    Invoke-ChaimirGvisorKernelProbe -KubectlArguments $target -Nodes @('node-a','node-b') -WorkspaceImage $image
    if ($probe.Runs.Count -ne 2 -or $probe.Runs[0][3] -ceq $probe.Runs[1][3]) { throw 'Probe identity is reused across nodes' }
    foreach ($run in $probe.Runs) {
        $spec = ($run | Where-Object { $_ -like '--overrides=*' }).Substring(12) | ConvertFrom-Json
        if ($spec.spec.containers.Count -ne 1 -or $spec.spec.containers[0].name -cne $run[3] -or
            $spec.spec.runtimeClassName -cne $probe.ClassName -or -not $spec.spec.nodeName -or
            $spec.spec.automountServiceAccountToken -ne $false -or $spec.spec.enableServiceLinks -ne $false -or
            -not $spec.spec.containers[0].securityContext.readOnlyRootFilesystem) { throw 'Invalid real-workspace probe specification' }
    }

    'PASS gVisor budgets, handler, kernel proof and bounded failure cleanup'
    $lifecycle = [Management.Automation.Language.Parser]::ParseFile(
        (Join-Path $repoRoot 'deploy/scripts/cilium-cluster.ps1'), [ref]$null, [ref]$null)
    $definition = @($lifecycle.EndBlock.Statements | Where-Object {
        $_ -is [Management.Automation.Language.FunctionDefinitionAst] -and $_.Name -ceq 'Invoke-GvisorRuntimeReconcile'
    })
    if ($definition.Count -ne 1) { throw 'Expected one gVisor lifecycle implementation' }
    . ([scriptblock]::Create($definition[0].Extent.Text))
    $lifecycleProbe = @{ Case = ''; Trace = @() }
    $runtimeKubectlArgs = $target; $deployRoot = Join-Path $repoRoot 'deploy'; $ClusterName = 'fixture'
    $digestItems = @{ 'tool/workspace' = 'sha256:' + ('a' * 64) }; $registryHost = 'registry.chaimir.io'
    function Get-ChaimirGvisorNodeState {
        $lifecycleProbe.Trace += 'budgets'
        if ($lifecycleProbe.Case -ceq 'budget-failed') { throw 'budget failed' }
        @('node-a','node-b') | ForEach-Object { [pscustomobject]@{ Name = $_; Labels = @{ 'chaimir.io/runtime-gvisor' = 'true' } } }
    }
    function Assert-ChaimirGvisorRuntimeClass {
        $lifecycleProbe.Trace += 'runtimeclass'
        if ($lifecycleProbe.Case -ceq 'runtimeclass-failed') { throw 'runtimeclass failed' }
    }
    function Invoke-ChaimirGvisorKernelProbe {
        param([string[]]$KubectlArguments, [string[]]$Nodes, [string]$WorkspaceImage)
        if (($Nodes -join ',') -cne 'node-a,node-b' -or $WorkspaceImage -cne $image) { throw 'Incomplete lifecycle kernel coverage' }
        $lifecycleProbe.Trace += 'kernel'
        if ($lifecycleProbe.Case -ceq 'kernel-failed') { throw 'kernel failed' }
    }
    function Invoke-Native {
        param([string]$FilePath, [string[]]$Arguments)
        if ($FilePath -ceq 'powershell.exe') {
            $step = if ($Arguments -contains '-CheckOnly') { 'verify' } else { 'install' }
            $lifecycleProbe.Trace += $step
            if ($lifecycleProbe.Case -ceq 'install-failed') { throw 'install failed' }
            return
        }
        if ($FilePath -cne 'kubectl') { throw 'Unexpected lifecycle program' }
        $argsOnly = @($Arguments | Select-Object -Skip 4)
        if ($argsOnly[0] -ceq 'apply') { $lifecycleProbe.Trace += 'apply'; return }
        if ($argsOnly[0] -cne 'label') { throw 'Unexpected lifecycle operation' }
        if ($argsOnly[3] -ceq 'chaimir.io/runtime-gvisor-') {
            if ($argsOnly[2] -cne '--all') { throw 'Partial readiness invalidation' }
            $lifecycleProbe.Trace += 'unlabel'
        } else {
            $lifecycleProbe.Trace += 'label'
            if ($lifecycleProbe.Case -ceq 'label-failed' -and $argsOnly[2] -ceq 'node-b') { throw 'label failed' }
        }
    }
    foreach ($case in 'budget-failed','install-failed','runtimeclass-failed','kernel-failed','label-failed') {
        $lifecycleProbe.Case = $case; $lifecycleProbe.Trace = @()
        Assert-Rejected { Invoke-GvisorRuntimeReconcile -RunPodProbe } $case
        if ($lifecycleProbe.Trace[0] -cne 'unlabel' -or $lifecycleProbe.Trace[-1] -cne 'unlabel' -or
            ($case -cne 'label-failed' -and $lifecycleProbe.Trace -contains 'label')) {
            throw "Failed lifecycle granted or retained sandbox readiness: $case"
        }
    }
    $lifecycleProbe.Case = ''; $lifecycleProbe.Trace = @()
    Invoke-GvisorRuntimeReconcile -RunPodProbe
    if (($lifecycleProbe.Trace -join ',') -cne 'unlabel,budgets,install,install,apply,runtimeclass,kernel,label,label') { throw 'Runtime readiness is granted before the real per-node proof' }
    $lifecycleProbe.Trace = @()
    Invoke-GvisorRuntimeReconcile -CheckOnly -RunPodProbe
    if (($lifecycleProbe.Trace -join ',') -cne 'budgets,runtimeclass,verify,verify,kernel') { throw 'Read-only runtime check performed a repair' }
    'PASS production lifecycle revokes readiness before repair, fails closed and grants it only after every node probe'
    $watcher = [Management.Automation.Language.Parser]::ParseFile(
        (Join-Path $repoRoot 'deploy/scripts/docker-runtime-watcher.ps1'), [ref]$null, [ref]$null)
    foreach ($name in 'New-WatcherHealth','Get-WatcherHealth') {
        $definition = @($watcher.EndBlock.Statements | Where-Object {
            $_ -is [Management.Automation.Language.FunctionDefinitionAst] -and $_.Name -ceq $name
        })
        if ($definition.Count -ne 1) { throw "Expected one watcher implementation: $name" }
        . ([scriptblock]::Create($definition[0].Extent.Text))
    }
    $watcherCase = ''; $suspendPath = $fixture; $commandSeconds = 30; $appOrigin = 'https://www.chaimir.io'
    function Test-DockerReady { $true }
    function Get-NodeRuntimeNetworkState { @{ Ready = $true; RecoverRuntime = $false; Samples = @(); Error = $null } }
    function Test-ExternalEdgeReady { $true }
    function Get-CiliumEndpointState {
        @{ Ready = $true; Total = 0; ExpectedPodKeys = @(); StaleEndpoints = @(); MissingKeys = @(); NotReadyKeys = @(); UnknownKeys = @() }
    }
    function Invoke-ChaimirProcess { @{ Code = 0; TimedOut = $false; Stdout = ''; Stderr = '' } }
    function Read-ClusterJson {
        param([string[]]$Arguments)
        switch ($Arguments[1]) {
            'nodes' {
                $nodes = @('node-a','node-b','node-c') | ForEach-Object {
                    @{ metadata = @{ name = $_; labels = @{ 'chaimir.io/runtime-gvisor' = 'true' } };
                        status = @{ conditions = @(@{ type = 'Ready'; status = 'True' }) } }
                }
                if ($watcherCase -ceq 'missing-node-label') { $nodes[1].metadata.labels.Clear() }
                return @{ items = $nodes }
            }
            'runtimeclass' {
                if ($watcherCase -ceq 'missing-class') { throw 'RuntimeClass not found' }
                $runtime = @{ handler = 'runsc'; scheduling = @{ nodeSelector = @{ 'chaimir.io/runtime-gvisor' = 'true' } } }
                if ($watcherCase -ceq 'wrong-handler') { $runtime.handler = 'runc' }
                if ($watcherCase -ceq 'wrong-selector') { $runtime.scheduling.nodeSelector.Clear() }
                return $runtime
            }
            'pods' {
                return @{ items = @('cilium','kube-dns','cilium-envoy','operator') | ForEach-Object {
                    @{ metadata = @{ namespace = 'kube-system'; name = $_; labels = @{ 'k8s-app' = $_; 'io.cilium/app' = $_ } };
                        status = @{ phase = 'Running'; containerStatuses = @(@{ ready = $true }) } }
                } }
            }
            'ciliumendpoints' { return @{ items = @() } }
            'chaimir-system' {
                if ($Arguments[-1] -cne 'statefulsets,deployments') { throw 'Expected application controllers' }
                return @{ items = @('chaimir-backend','chaimir-frontend','chaimir-sandbox-rbac-provisioner') | ForEach-Object {
                    $kind = if ($_ -ceq 'chaimir-backend' -and $watcherCase -cne 'wrong-backend-kind') { 'StatefulSet' } else { 'Deployment' }
                    @{ kind = $kind; metadata = @{ name = $_; generation = 1 }; spec = @{ replicas = 1 };
                        status = @{ observedGeneration = 1; updatedReplicas = 1; availableReplicas = 1 } }
                } }
            }
            default { throw 'Unexpected watcher read' }
        }
    }
    foreach ($case in 'missing-class','wrong-handler','wrong-selector','missing-node-label') {
        $watcherCase = $case
        $health = Get-WatcherHealth
        if ($health.cluster_ready -or $health.gvisor_ready -or $health.failure_stage -cne 'gvisor' -or
            $health.repair_reason -notin @('gvisor_unready','probe_failed')) { throw "Watcher accepted runtime drift: $case" }
    }
    $watcherCase = 'wrong-backend-kind'
    $health = Get-WatcherHealth
    if ($health.application_ready -or $health.failure_stage -cne 'application') { throw 'Watcher accepted a backend with the wrong controller' }
    $watcherCase = ''
    $health = Get-WatcherHealth
    if (-not $health.cluster_ready -or -not $health.gvisor_ready -or -not $health.https_ready -or $health.repair_reason) {
        throw "Healthy runtime cannot complete watcher probes: $($health.error)"
    }
    'PASS watcher detects missing RuntimeClass, handler/selector drift and unqualified nodes before declaring the cluster healthy'
    Remove-Item Function:Invoke-ChaimirProcess
    if ($KubeconfigPath) {
        $run = $probe.Runs[0]
        $separator = [Array]::IndexOf($run, '--')
        $dryRun = @($run[0..($separator - 1)] | Where-Object { $_ -cne '--attach=true' }) + @('--attach=false','--dry-run=client','-o','json','--','dmesg')
        $kubectl = if ([Environment]::OSVersion.Platform -eq [PlatformID]::Win32NT) { 'kubectl.exe' } else { 'kubectl' }
        $generated = ImageMetadata\Invoke-ChaimirProcess -FilePath $kubectl -Arguments (@('--kubeconfig', (Resolve-Path -LiteralPath $KubeconfigPath).Path) + $dryRun) -TimeoutSeconds 30
        if ($generated.Code -ne 0) { throw "kubectl rejected production probe overrides: $($generated.Text)" }
        $pod = $generated.Stdout | ConvertFrom-Json
        if ($pod.spec.containers.Count -ne 1 -or $pod.spec.containers[0].image -cne $image -or
            $pod.spec.containers[0].args[0] -cne 'dmesg' -or $pod.spec.nodeName -cne 'node-a') {
            throw 'Production overrides created a second container or changed the image/command/target'
        }
        'PASS real kubectl Pod generation against the explicitly selected cluster'
    }
} finally {
    [IO.File]::Delete($fixture)
    Remove-Module $module -ErrorAction SilentlyContinue
}
