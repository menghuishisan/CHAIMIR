# Install or verify the approved native runtime on one explicitly selected Kind node.
[CmdletBinding()]
param(
    [Parameter(Mandatory)][ValidatePattern('\A[a-z0-9][a-z0-9.-]*\z')][string]$Node,
    [Parameter(Mandatory)][ValidatePattern('\A[a-z0-9][a-z0-9-]*\z')][string]$ClusterName,
    [switch]$CheckOnly
)

$ErrorActionPreference = 'Stop'
$repoRoot = (Resolve-Path (Join-Path $PSScriptRoot '../..')).Path
Import-Module (Join-Path $repoRoot 'images/lib/ImageMetadata.psm1') -ErrorAction Stop
Import-Module (Join-Path $PSScriptRoot 'lib/HarborPullSecret.psm1') -ErrorAction Stop
Import-Module (Join-Path $PSScriptRoot 'lib/KindNodeImage.psm1') -ErrorAction Stop
Import-Module (Join-Path $PSScriptRoot 'lib/GvisorRuntime.psm1') -ErrorAction Stop
$image = Resolve-ChaimirGvisorImage -RepoRoot $repoRoot
$configPath = Join-Path $repoRoot 'deploy/config/chaimir.env'
$nodeImage = Resolve-ChaimirKindNodeImage -RepoRoot $repoRoot
Assert-ChaimirKindNodeImage -Image $nodeImage -Nodes @($Node) -ClusterName $ClusterName
$nodeIdentity = Invoke-ChaimirDocker -Arguments @('inspect', '--format', '{{index .Config.Labels "io.x-k8s.kind.cluster"}}|{{.State.Running}}', $Node) -TimeoutSeconds 30
if ($nodeIdentity.Code -ne 0) { throw "Cannot inspect target Kind node $Node" }
$nodeIdentityParts = $nodeIdentity.Text.Trim().Split('|', 2)
if ($nodeIdentityParts.Count -ne 2 -or $nodeIdentityParts[0] -cne $ClusterName -or $nodeIdentityParts[1] -cne 'true') {
    throw "Target $Node is not a running node in Kind cluster $ClusterName"
}

function Invoke-NodeDocker {
    param([string[]]$Arguments)
    $result = Invoke-ChaimirDocker -Arguments $Arguments -TimeoutSeconds 180
    if ($result.Code -ne 0) { throw "gVisor node operation failed ($($result.Code)): $($result.Text)" }
    return $result.Text.Trim()
}

$architecture = Invoke-NodeDocker -Arguments @('exec', $Node, 'uname', '-m')
$platform = switch ($architecture) {
    'x86_64' { 'linux/amd64' }
    'aarch64' { 'linux/arm64' }
    default { throw 'Unsupported gVisor node architecture' }
}
$componentPath = Join-Path $repoRoot 'deploy/components/gvisor'
$runtimeConfigPath = Join-Path $componentPath 'runsc.toml'
$processLimitsPath = Join-Path $componentPath 'process-limits.json'
$configuration = (Get-FileHash $runtimeConfigPath -Algorithm SHA256).Hash + (Get-FileHash $processLimitsPath -Algorithm SHA256).Hash
$identity = "$image $platform $configuration"
$verify = @'
set -eu
test "$(cat /usr/local/share/chaimir-gvisor.identity)" = "$1"
test -x /usr/local/bin/runsc
test -x /usr/local/bin/containerd-shim-runsc-v1
test -x /usr/local/bin/gvisor-bin/gvisor_sentry
cd /usr/local/bin
sha512sum -c /usr/local/share/chaimir-gvisor.sha512 >/dev/null
while read -r checksum file; do test -x "$file"; done < /usr/local/share/chaimir-gvisor.sha512
sha512sum -c /usr/local/share/chaimir-gvisor.config.sha512 >/dev/null
handler=$(containerd config dump 2>/dev/null | grep -A 16 -F 'containerd.runtimes.runsc]')
printf '%s\n' "$handler" | grep -q 'io.containerd.runsc.v1'
printf '%s\n' "$handler" | grep -q '/usr/local/bin/containerd-shim-runsc-v1'
printf '%s\n' "$handler" | grep -q '/etc/containerd/chaimir-gvisor-base.json'
'@
$current = Invoke-ChaimirDocker -Arguments @('exec', $Node, 'sh', '-c', $verify, 'verify-gvisor', $identity)
if ($current.Code -eq 0) {
    Write-Host "$Node complete gVisor bundle and handler match $identity"
    return
}
if ($CheckOnly) {
    throw "$Node does not have the approved complete gVisor bundle and handler"
}

$idle = @'
set -eu
if ps -eo args | grep -q '[c]ontainerd-shim-runsc-v1 -namespace'; then
  echo 'Refusing to replace an in-use gVisor runtime' >&2
  exit 1
fi
'@
[void](Invoke-NodeDocker -Arguments @('exec', $Node, 'sh', '-c', $idle))
$cache = Join-Path $repoRoot '.tmp/gvisor-runtime'
[void][IO.Directory]::CreateDirectory($cache)
$invocation = [guid]::NewGuid().ToString('N')
$export = Join-Path $cache ($invocation + '.rootfs.tar')
$tar = Join-Path $cache ($invocation + '.bundle.tar')
$directory = $null
$container = $null
$credentialPath = Get-HarborPullConfigPath -ConfigPath $configPath
$engine = $env:DOCKER_HOST
if ([string]::IsNullOrWhiteSpace($engine)) {
    $engine = Invoke-NodeDocker -Arguments @('context', 'inspect', '--format', '{{.Endpoints.docker.Host}}')
}
$pullArguments = @('--host', $engine, '--config', (Split-Path -Parent $credentialPath))
try {
    [void](Invoke-NodeDocker -Arguments ($pullArguments + @('pull', '--platform', $platform, $image)))
    $container = Invoke-NodeDocker -Arguments ($pullArguments + @('create', '--platform', $platform,
        '--network', 'none', '--read-only', '--cap-drop', 'ALL', '--security-opt', 'no-new-privileges', $image, '--version'))
    if ($container -cnotmatch '\A[0-9a-f]{64}\z') { throw 'Invalid artifact container identity' }
    [void](Invoke-NodeDocker -Arguments ($pullArguments + @('export', '--output', $export, $container)))
    $extract = Invoke-ChaimirProcess -FilePath 'python' -Arguments @(
        (Join-Path $PSScriptRoot 'extract-gvisor-bundle.py'), $export, $tar, $architecture) -TimeoutSeconds 180
    if ($extract.Code -ne 0) { throw "Invalid gVisor runtime artifact: $($extract.Text)" }
    $directory = Invoke-NodeDocker -Arguments @('exec', $Node, 'mktemp', '-d', '/tmp/chaimir-gvisor.XXXXXXXX')
    if ($directory -cnotmatch '\A/tmp/chaimir-gvisor\.[A-Za-z0-9]{8}\z') { throw 'Invalid node staging directory' }
    [void](Invoke-NodeDocker -Arguments @('exec', $Node, 'mkdir', ($directory + '/bundle')))
    $unpack = Invoke-ChaimirProcess -FilePath 'python' -Arguments @('-c',
        'import subprocess,sys; src=open(sys.argv[1],"rb"); result=subprocess.run(["docker","exec","-i",sys.argv[2],"tar","-xf","-","-C",sys.argv[3]],stdin=src); src.close(); sys.exit(result.returncode)',
        $tar, $Node, ($directory + '/bundle')) -TimeoutSeconds 180
    if ($unpack.Code -ne 0) { throw "gVisor archive transfer failed: $($unpack.Text)" }
    $baseSpec = (Invoke-NodeDocker -Arguments @('exec', $Node, 'ctr', 'oci', 'spec')) | ConvertFrom-Json
    $baseSpec.process.rlimits = (Get-Content -LiteralPath $processLimitsPath -Raw | ConvertFrom-Json).rlimits
    $baseJson = ConvertTo-Json -InputObject $baseSpec -Depth 64 -Compress
    $configText = [IO.File]::ReadAllText($runtimeConfigPath)
    foreach ($file in @(@{ Name = 'base.json'; Text = $baseJson }, @{ Name = 'runsc.toml'; Text = $configText })) {
        [void](Invoke-NodeDocker -Arguments @('exec', $Node, 'sh', '-c',
            'printf "%s\n" "$1" > "$2"', 'stage-gvisor-config', $file.Text, ($directory + '/' + $file.Name)))
    }
    $install = @'
set -eu
dir=$1
identity=$2
# Kind staging is on a noexec tmpfs; executability is checked after installation.
test -s "$dir/bundle/runsc"
test -s "$dir/bundle/containerd-shim-runsc-v1"
test -s "$dir/bundle/gvisor-bin/gvisor_sentry"
(cd "$dir/bundle" && find . -type f -exec sha512sum '{}' +) > "$dir/files.sha512"
containerd config migrate > "$dir/containerd.toml"
grep '^imports = ' "$dir/containerd.toml" | grep -Fq '/etc/containerd/conf.d/*.toml' || {
  echo 'Kind containerd must import /etc/containerd/conf.d/*.toml' >&2; exit 1;
}
printf 'version = 4\nimports = ["%s/containerd.toml", "%s/runsc.toml"]\n' "$dir" "$dir" > "$dir/verify.toml"
containerd --config "$dir/verify.toml" config dump >/dev/null
rm -rf -- /usr/local/bin/gvisor-bin
cp -a "$dir/bundle/." /usr/local/bin/
install -m 644 "$dir/files.sha512" /usr/local/share/chaimir-gvisor.sha512
printf '%s\n' "$identity" > /usr/local/share/chaimir-gvisor.identity
install -d -m 755 /etc/containerd/conf.d
install -m 644 "$dir/base.json" /etc/containerd/chaimir-gvisor-base.json
install -m 644 "$dir/runsc.toml" /etc/containerd/conf.d/chaimir-gvisor.toml
sha512sum /etc/containerd/chaimir-gvisor-base.json /etc/containerd/conf.d/chaimir-gvisor.toml > /usr/local/share/chaimir-gvisor.config.sha512
install -m 644 "$dir/containerd.toml" /etc/containerd/config.toml
systemctl restart containerd
'@
    [void](Invoke-NodeDocker -Arguments @('exec', $Node, 'sh', '-c', $install, 'install-gvisor', $directory, $identity))
    [void](Invoke-NodeDocker -Arguments @('exec', $Node, 'sh', '-c', $verify, 'verify-gvisor', $identity))
    Write-Host "$Node installed and verified the complete gVisor artifact $identity"
} finally {
    [IO.File]::Delete($export)
    [IO.File]::Delete($tar)
    if ($container -cmatch '\A[0-9a-f]{64}\z') {
        [void](Invoke-NodeDocker -Arguments ($pullArguments + @('rm', $container)))
    }
    if ($directory -cmatch '\A/tmp/chaimir-gvisor\.[A-Za-z0-9]{8}\z') {
        [void](Invoke-NodeDocker -Arguments @('exec', $Node, 'sh', '-c', 'rm -rf -- "$1"', 'cleanup-gvisor', $directory))
    }
}
