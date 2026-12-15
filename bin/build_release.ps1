<#
.SYNOPSIS
    Builds both Windows (.exe) and Linux Mint/Ubuntu (.deb) release installers plus SHA256SUMS.txt.
#>
param(
    [string]$Version = "v1.0.0"
)

$ErrorActionPreference = "Stop"
$repoRoot = Split-Path -Parent $PSScriptRoot
$buildDir = Join-Path $repoRoot "build"
$cleanVer = $Version.TrimStart("v", "V")

& (Join-Path $PSScriptRoot "build_windows_installer.ps1") -Version $Version
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

& (Join-Path $PSScriptRoot "build_linux_deb.ps1") -Version $Version
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$exePath = Join-Path $buildDir "rClone Cloud Drive Setup.exe"
$debPath = Join-Path $buildDir ("rclone-cloud-drive_{0}_amd64.deb" -f $cleanVer)
$sumsPath = Join-Path $buildDir "SHA256SUMS.txt"

$lines = @()
foreach ($f in @($exePath, $debPath)) {
    $h = (Get-FileHash -LiteralPath $f -Algorithm SHA256).Hash.ToLowerInvariant()
    $name = Split-Path -Leaf $f
    $lines += ("{0}  {1}" -f $h, $name)
}
$utf8NoBom = [System.Text.UTF8Encoding]::new($false)
[System.IO.File]::WriteAllLines($sumsPath, $lines, $utf8NoBom)

Write-Host "Release artifacts ready:"
Get-Content -LiteralPath $sumsPath | ForEach-Object { Write-Host ("  {0}" -f $_) }
