# Builds the six Linux runtime binaries (OutDir\linux, for wsl-root.sh install) and the two Windows
# controller binaries (OutDir\controller) from this checkout, and prints short hashes. The version
# label is the commit, with "-dirty" when the working tree has changes, so a test build of
# uncommitted code is never named after a commit.
param([Parameter(Mandatory)][string]$OutDir)

$ErrorActionPreference = 'Stop'
$repo = Resolve-Path (Join-Path $PSScriptRoot '..\..')
$label = (git -C $repo rev-parse --short HEAD).Trim()
if (git -C $repo status --porcelain) { $label += '-dirty' }

New-Item -ItemType Directory -Force (Join-Path $OutDir 'linux'), (Join-Path $OutDir 'controller') | Out-Null
$OutDir = Resolve-Path $OutDir
$saved = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; CGO_ENABLED = $env:CGO_ENABLED }
$env:CGO_ENABLED = '0'

try {
    Push-Location (Join-Path $repo 'services\network-agent')
    $env:GOOS = 'linux'; $env:GOARCH = 'amd64'
    foreach ($b in 'egresslab-helper', 'egresslab-helperctl', 'egresslab-probe', 'egresslab-proxy-dial', 'egresslab-lab-recover', 'egresslab-agent') {
        go build -trimpath -o (Join-Path $OutDir "linux\$b") "./cmd/$b"
        if ($LASTEXITCODE -ne 0) { throw "build $b" }
    }
    Pop-Location

    Push-Location (Join-Path $repo 'services\controller')
    $env:GOOS = 'windows'
    foreach ($b in 'egresslab-controller', 'egresslab-controller-lab') {
        go build -trimpath -ldflags "-X github.com/VanChung369/egresslab/services/controller/internal/control.Version=0.3.0-dev+$label" `
            -o (Join-Path $OutDir "controller\$b.exe") "./cmd/$b"
        if ($LASTEXITCODE -ne 0) { throw "build $b" }
    }
    Pop-Location
} finally {
    foreach ($k in $saved.Keys) { if ($null -eq $saved[$k]) { Remove-Item "Env:$k" -ErrorAction SilentlyContinue } else { Set-Item "Env:$k" $saved[$k] } }
}

"build $label -> $OutDir"
Get-ChildItem (Join-Path $OutDir 'linux'), (Join-Path $OutDir 'controller') -File |
    ForEach-Object { '{0}  {1}' -f (Get-FileHash $_.FullName).Hash.Substring(0, 8).ToLower(), $_.Name }
