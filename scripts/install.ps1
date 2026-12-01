<#
.SYNOPSIS
    Install pi-sup from its GitHub release, verifying the SHA256 first.

.DESCRIPTION
    Downloads the asset matching this machine from the pi-sup-v* release, checks it against the
    published SHA256SUMS, and drops pi-sup.exe next to your other CLIs. Refuses to install if the
    hash does not match.

    irm https://raw.githubusercontent.com/TowardInfinity/pi-sup/main/scripts/install.ps1 | iex

    pi itself is NOT included: npm install -g --ignore-scripts @earendil-works/pi-coding-agent

.PARAMETER Target
    Override the asset suffix, e.g. windows-amd64 (default: detected).

.PARAMETER InstallDir
    Where pi-sup.exe goes (default: %LOCALAPPDATA%\Microsoft\WindowsApps).

.PARAMETER Version
    Release tag (default: the newest pi-sup-v* release).
#>
[CmdletBinding()]
param(
    [string]$Target,
    [string]$InstallDir,
    [string]$Version
)

$ErrorActionPreference = 'Stop'
$repo = if ($env:PI_SUP_REPO) { $env:PI_SUP_REPO } else { 'TowardInfinity/pi-sup' }

if (-not $Target) {
    $arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
    $Target = "windows-$arch"
}
if (-not $InstallDir) {
    $InstallDir = if ($env:LOCALAPPDATA) { Join-Path $env:LOCALAPPDATA 'Microsoft\WindowsApps' }
                  else { Join-Path $HOME '.local\bin' }
}

if (-not $Version) {
    $releases = Invoke-RestMethod -Uri "https://api.github.com/repos/$repo/releases?per_page=30" -Headers @{ 'User-Agent' = 'pi-sup-installer' }
    $latest = $releases | Where-Object { $_.tag_name -like 'v*' } | Select-Object -First 1
    if (-not $latest) { throw "no pi-sup release found in $repo" }
    $Version = $latest.tag_name
}

$asset = "pi-sup-$Version-$Target.exe"
$base = "https://github.com/$repo/releases/download/$Version"
$tmp = Join-Path ([IO.Path]::GetTempPath()) ("pi-sup-" + [guid]::NewGuid().ToString('N').Substring(0, 8))
New-Item -ItemType Directory -Path $tmp -Force | Out-Null

try {
    Write-Host "downloading $asset ($Version)"
    $file = Join-Path $tmp $asset
    Invoke-WebRequest -Uri "$base/$asset" -OutFile $file -UseBasicParsing
    # Download to a file: .Content comes back as byte[] on some hosts, which would split badly.
    $sumFile = Join-Path $tmp 'SHA256SUMS'
    Invoke-WebRequest -Uri "$base/SHA256SUMS" -OutFile $sumFile -UseBasicParsing
    $line = Get-Content -LiteralPath $sumFile | Where-Object { $_ -match [regex]::Escape($asset) } | Select-Object -First 1
    if (-not $line) { throw "SHA256SUMS has no entry for $asset" }
    $expected = ($line -split '\s+')[0].Trim().ToLower()
    $actual = (Get-FileHash -Path $file -Algorithm SHA256).Hash.ToLower()
    if ($expected -ne $actual) {
        throw "checksum MISMATCH for $asset (expected $expected, got $actual) - not installing"
    }
    Write-Host "checksum ok"

    New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
    $dest = Join-Path $InstallDir 'pi-sup.exe'
    Move-Item -Path $file -Destination $dest -Force
    Write-Host "installed $dest"
    # Only run the binary on its own platform (a cross-arch install for testing would otherwise fail)
    $native = (-not (Get-Variable IsWindows -ErrorAction SilentlyContinue)) -or $IsWindows
    if ($native) { & $dest version }
    Write-Host "pi-sup still needs pi itself: npm install -g --ignore-scripts @earendil-works/pi-coding-agent"
}
finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
