<#
.SYNOPSIS
    Cross-compiles a ready-to-install .deb package for Ubuntu and Linux Mint (amd64)
    from any Windows or Linux host with Go installed.
#>
param(
    [string]$Version = "v1.0.0",
    [string]$OutDeb = ""
)

$ErrorActionPreference = "Stop"
$env:Path = [System.Environment]::GetEnvironmentVariable("Path", "Machine") + ";" + [System.Environment]::GetEnvironmentVariable("Path", "User")

$cleanVer = $Version.TrimStart("v", "V")
$repoRoot = Split-Path -Parent $PSScriptRoot
$buildDir = Join-Path $repoRoot "build"
$stageDir = Join-Path $buildDir "stage-linux"
$iconPath = Join-Path $repoRoot "graphics\logo\logo_symbol\logo_symbol_color_128px.png"
if (-not (Test-Path -LiteralPath $iconPath)) {
    $iconPath = Join-Path $repoRoot "cmd\winmgr\ui\favicon.png"
}
if (-not $OutDeb) {
    $OutDeb = Join-Path $buildDir ("rclone-cloud-drive_{0}_amd64.deb" -f $cleanVer)
}

Push-Location $repoRoot
try {
    New-Item -ItemType Directory -Force -Path $buildDir | Out-Null
    if (Test-Path -LiteralPath $stageDir) {
        Remove-Item -LiteralPath $stageDir -Recurse -Force
    }
    New-Item -ItemType Directory -Force -Path $stageDir | Out-Null

    $rcloneOut = Join-Path $stageDir "rclone"
    $mgrOut = Join-Path $stageDir "rclone-cloud-drive"

    $oldGOOS = $env:GOOS
    $oldGOARCH = $env:GOARCH
    $oldCGO = $env:CGO_ENABLED
    try {
        $env:GOOS = "linux"
        $env:GOARCH = "amd64"
        $env:CGO_ENABLED = "0"

        Write-Host "Building linux/amd64 rclone..."
        go build -ldflags="-s -w" -o $rcloneOut .
        if ($LASTEXITCODE -ne 0) { throw "linux rclone build failed ($LASTEXITCODE)" }

        Write-Host "Building linux/amd64 rclone-cloud-drive ($Version)..."
        go build -ldflags="-s -w -X main.appReleaseVersion=$Version" -o $mgrOut ./cmd/winmgr
        if ($LASTEXITCODE -ne 0) { throw "linux winmgr build failed ($LASTEXITCODE)" }
    } finally {
        $env:GOOS = $oldGOOS
        $env:GOARCH = $oldGOARCH
        $env:CGO_ENABLED = $oldCGO
    }

    Write-Host "Packing $OutDeb..."
    go run ./cmd/debpack -version $cleanVer -winmgr $mgrOut -rclone $rcloneOut -icon $iconPath -out $OutDeb
    if ($LASTEXITCODE -ne 0) { throw "debpack failed ($LASTEXITCODE)" }

    $fi = Get-Item -LiteralPath $OutDeb
    $hash = (Get-FileHash -LiteralPath $OutDeb -Algorithm SHA256).Hash
    Write-Host ("BUILT={0}" -f $fi.FullName)
    Write-Host ("SIZE_MB={0:N2}" -f ($fi.Length / 1MB))
    Write-Host ("SHA256={0}" -f $hash)
} finally {
    if (Test-Path -LiteralPath $stageDir) {
        Remove-Item -LiteralPath $stageDir -Recurse -Force
    }
    Pop-Location
}
