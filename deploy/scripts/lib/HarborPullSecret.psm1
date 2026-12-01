$deployRoot = (Resolve-Path (Join-Path $PSScriptRoot '../..')).Path
Import-Module (Join-Path $deployRoot '../images/lib/ImageMetadata.psm1') -ErrorAction Stop

function Get-HarborPullConfigPath {
    param([Parameter(Mandatory)][string]$ConfigPath)

    $key = 'SUPPLY_CHAIN_DOCKER_CONFIG_HOST_DIR'
    $config = Read-ChaimirEnvFile -Path $ConfigPath -RequiredKeys @($key)
    $directory = $config[$key]
    if (-not [IO.Path]::IsPathRooted($directory)) {
        $directory = Join-Path $deployRoot $directory
    }
    $path = Join-Path $directory 'config.json'
    if (-not (Test-Path -LiteralPath $path -PathType Leaf)) {
        throw "Harbor pull credential file is missing: $path; verify the Harbor robot first"
    }
    return $path
}

function Sync-HarborPullSecrets {
    param(
        [Parameter(Mandatory)][string]$CredentialPath,
        [Parameter(Mandatory)][string]$Context,
        [Parameter(Mandatory)][string]$KubeconfigPath,
        [Parameter(Mandatory)][string[]]$Namespaces,
        [string]$NamespaceManifestPath
    )

    $OutputEncoding = [Text.UTF8Encoding]::new($false)
    $kubeArgs = @('--kubeconfig', $KubeconfigPath, '--context', $Context, '--request-timeout=30s')
    if ($NamespaceManifestPath) {
        & kubectl @kubeArgs apply -f $NamespaceManifestPath
        if ($LASTEXITCODE -ne 0) { throw "Could not apply Namespace manifest $NamespaceManifestPath for $Context" }
    }
    foreach ($namespace in $Namespaces) {
        $manifest = & kubectl @kubeArgs -n $namespace create secret generic chaimir-harbor-pull `
            "--from-file=.dockerconfigjson=$CredentialPath" --type=kubernetes.io/dockerconfigjson --dry-run=client -o yaml
        if ($LASTEXITCODE -ne 0 -or -not $manifest) { throw "Could not render Harbor pull Secret for $Context/$namespace" }
        if ($namespace -eq 'chaimir-prepull') {
            $manifest = $manifest | & kubectl @kubeArgs label --local -f - app=chaimir module=sandbox `
                chaimir.io/managed-by=chaimir-backend chaimir.io/purpose=image-pull -o yaml
            if ($LASTEXITCODE -ne 0 -or -not $manifest) { throw "Could not label Harbor pull Secret for $Context/$namespace" }
        }
        $manifest | & kubectl @kubeArgs apply -f -
        if ($LASTEXITCODE -ne 0) { throw "Could not apply Harbor pull Secret for $Context/$namespace" }
    }
}

Export-ModuleMember -Function Get-HarborPullConfigPath, Sync-HarborPullSecrets
