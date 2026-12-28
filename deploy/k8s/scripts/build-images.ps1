#Requires -PSEdition Core
[CmdletBinding()]
param(
    [string]$KindCluster = 'kind-cluster'
)
$ErrorActionPreference = 'Stop'

$root = Resolve-Path (Join-Path $PSScriptRoot '../../..')
Push-Location $root

# Images that use packages/shared-go build from the repository root.
$images = @(
    @{ Name = 'dcim-finch';   Context = 'packages/finch';  File = 'packages/finch/Containerfile' },
    @{ Name = 'dcim-wren';    Context = 'packages/wren';   File = 'packages/wren/Containerfile' },
    @{ Name = 'dcim-badger';  Context = 'packages/badger'; File = 'packages/badger/Containerfile' },
    @{ Name = 'dcim-otter-go'; Context = '.'; File = 'packages/otter-go/Containerfile' },
    @{ Name = 'dcim-lir';     Context = '.'; File = 'packages/otter-go/Containerfile.lir' },
    @{ Name = 'dcim-heron';   Context = '.'; File = 'packages/heron/Containerfile' },
    @{ Name = 'dcim-magpie';  Context = '.'; File = 'packages/magpie/Containerfile' },
    @{ Name = 'dcim-beagle';  Context = '.'; File = 'packages/beagle/Containerfile' }
)

try {
    foreach ($img in $images) {
        $tag = "$($img.Name):dev"
        Write-Host "Building $tag from $($img.File)..."
        podman build -t $tag -f $img.File $img.Context
        if (-not $?) { throw "Failed to build $tag" }
    }

    Write-Host ""
    Write-Host "Loading images into Kind cluster '$KindCluster'..."
    Write-Host "(Podman tags images as localhost/<name>:dev — saving to tar and loading into Kind)"

    $tmpDir = [System.IO.Path]::GetTempPath()
    foreach ($img in $images) {
        $tag  = "$($img.Name):dev"
        $tar  = Join-Path $tmpDir "$($img.Name).tar"
        Write-Host "  Loading $tag..."
        podman save $tag -o $tar
        $env:KIND_EXPERIMENTAL_PROVIDER = 'podman'
        kind load image-archive $tar --name $KindCluster
        Remove-Item $tar -Force
    }

    Write-Host ""
    Write-Host "All images built and loaded into Kind cluster."
    Write-Host ""
    Write-Host "Next: kubectl apply -k deploy/k8s/central/"
} finally {
    Pop-Location
}
