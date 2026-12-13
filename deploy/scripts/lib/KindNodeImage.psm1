Import-Module (Join-Path $PSScriptRoot '../../../images/lib/ImageMetadata.psm1') -ErrorAction Stop

function Resolve-ChaimirKindNodeImage {
    param([Parameter(Mandatory)][string]$RepoRoot)

    $catalog = Get-ChaimirImageCatalog -ImagesRoot (Join-Path $RepoRoot 'images')
    $entry = $catalog['infra/kind-node']
    if ($null -eq $entry -or -not $entry.Deployable) {
        throw "Kind node release is blocked: $($entry.BlockReason)"
    }
    $path = Join-Path $RepoRoot 'deploy/config/chaimir.env'
    $config = Read-ChaimirEnvFile -Path $path -RequiredKeys @('IMAGE_REGISTRY', 'PLATFORM_IMAGE_ATTESTATIONS_JSON')
    $registry = Get-ChaimirCanonicalRegistry -Config $config
    $lock = Read-ChaimirDigestLock -Path (Join-Path $RepoRoot 'images/image-digests.lock') -Required
    $proofs = Read-ChaimirPlatformAttestations -Json $config['PLATFORM_IMAGE_ATTESTATIONS_JSON'] -Registry $registry -Source $path
    $proof = $proofs['infra/kind-node']
    if (-not $lock.ContainsKey('infra/kind-node') -or $null -eq $proof -or -not $proof.Passed -or
        $proof.Digest -cne $lock['infra/kind-node']) {
        throw 'Kind node immutable image infra/kind-node is not approved; complete node scanning, signing, verification and promotion first'
    }
    return Resolve-ChaimirLockedImageReference -Lock $lock -Registry $registry -LogicalImage 'infra/kind-node'
}

function Assert-ChaimirKindNodeImage {
    param(
        [Parameter(Mandatory)][string]$Image,
        [Parameter(Mandatory)][string[]]$Nodes,
        [Parameter(Mandatory)][string]$ClusterName
    )

    if ($Image -cnotmatch '\A[a-z0-9][a-z0-9.:-]*/infra/kind-node@sha256:[0-9a-f]{64}\z') {
        throw 'Expected the approved immutable Kind node image'
    }
    $expected = Invoke-ChaimirDocker -Arguments @('image', 'inspect', '--format', '{{.Id}}', $Image) -TimeoutSeconds 30
    if ($expected.Code -ne 0 -or $expected.Text.Trim() -cnotmatch '\Asha256:[0-9a-f]{64}\z') {
        throw 'The approved Kind node image must be available locally before checking existing nodes'
    }
    foreach ($node in $Nodes) {
        $format = '{"id":{{json .Image}},"reference":{{json .Config.Image}},"cluster":{{json (index .Config.Labels "io.x-k8s.kind.cluster")}}}'
        $result = Invoke-ChaimirDocker -Arguments @('inspect', '--format', $format, $node) -TimeoutSeconds 30
        if ($result.Code -ne 0) { throw "Could not inspect Kind node $node" }
        $state = $result.Text | ConvertFrom-Json
        if ($state.cluster -cne $ClusterName -or $state.reference -cne $Image -or $state.id -cne $expected.Text.Trim()) {
            throw "Kind node $node does not match the approved image; preserve its data and recreate explicitly from the formal image"
        }
    }
}

Export-ModuleMember -Function Resolve-ChaimirKindNodeImage, Assert-ChaimirKindNodeImage
