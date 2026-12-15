<#
.SYNOPSIS
    Builds a single self-contained Windows installer ("build\rClone Cloud Drive Setup.exe")
    bundling rclone.exe, rclone-winmgr.exe, winfsp.msi, rclone.ico, and the uninstaller.
#>
param(
    [string]$WinFspMsiPath = "",
    [string]$OutputExe = "",
    [string]$Version = "v1.0.0"
)

$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"

$env:Path = [System.Environment]::GetEnvironmentVariable("Path", "Machine") + ";" + [System.Environment]::GetEnvironmentVariable("Path", "User")
$env:CGO_ENABLED = "0"

$repoRoot = Split-Path -Parent $PSScriptRoot
Push-Location $repoRoot

$buildDir = Join-Path $repoRoot "build"
$cacheDir = Join-Path $buildDir "cache"
$stageDir = Join-Path $buildDir "stage"
$payloadZip = Join-Path $repoRoot "cmd\wininstaller\payload\bundle.zip"
$iconPath = Join-Path $repoRoot "graphics\logo\ico\logo_symbol_color.ico"

if (-not $OutputExe) {
    $OutputExe = Join-Path $buildDir "rClone Cloud Drive Setup.exe"
}

function Invoke-BuildWithSyso {
    param(
        [string]$SysoDir,
        [string]$BinaryName,
        [string]$Description,
        [string]$Product,
        [string]$Company,
        [string]$Package,
        [string]$OutPath,
        [string]$Tags = "",
        [string]$LdFlags = "-s -w"
    )
    $sysoFile = Join-Path $SysoDir "resource_windows_amd64.syso"
    if (Test-Path -LiteralPath $sysoFile) {
        Remove-Item -LiteralPath $sysoFile -Force
    }
    try {
        go run .\bin\resource_windows.go -arch amd64 -binary $BinaryName -dir $SysoDir -icon $iconPath -description $Description -product $Product -company $Company
        if ($LASTEXITCODE -ne 0) { throw "resource_windows failed for $BinaryName ($LASTEXITCODE)" }

        $args = @("build")
        if ($Tags) {
            $args += @("-tags", $Tags)
        }
        $args += @("-ldflags=$LdFlags", "-o", $OutPath, $Package)
        & go @args
        if ($LASTEXITCODE -ne 0) { throw "go build failed for $Package ($LASTEXITCODE)" }
    } finally {
        if (Test-Path -LiteralPath $sysoFile) {
            Remove-Item -LiteralPath $sysoFile -Force
        }
    }
}

try {
    New-Item -ItemType Directory -Force -Path $buildDir, $cacheDir | Out-Null
    if (Test-Path -LiteralPath $stageDir) {
        Remove-Item -LiteralPath $stageDir -Recurse -Force
    }
    New-Item -ItemType Directory -Force -Path $stageDir | Out-Null

    # 1. Obtain & verify official WinFsp MSI (cached across runs)
    $msiDst = Join-Path $stageDir "winfsp.msi"
    if ($WinFspMsiPath) {
        if (-not (Test-Path -LiteralPath $WinFspMsiPath)) {
            throw "WinFsp MSI not found at $WinFspMsiPath"
        }
        Copy-Item -LiteralPath $WinFspMsiPath -Destination $msiDst -Force
    } else {
        $defaultUrl = "https://github.com/winfsp/winfsp/releases/download/v2.2/winfsp-2.2.26323.msi"
        $cachedMsi = Join-Path $cacheDir "winfsp-2.2.26323.msi"
        if (-not (Test-Path -LiteralPath $cachedMsi)) {
            Write-Host "Downloading official WinFsp MSI..."
            Invoke-WebRequest -Uri $defaultUrl -OutFile $cachedMsi -UseBasicParsing
        }
        Copy-Item -LiteralPath $cachedMsi -Destination $msiDst -Force
    }

    $sig = Get-AuthenticodeSignature -FilePath $msiDst
    if ($sig.Status -ne "Valid") {
        throw "WinFsp MSI Authenticode signature check failed: $($sig.Status) ($($sig.StatusMessage))"
    }
    Write-Host ("Verified WinFsp MSI signer: {0}" -f $sig.SignerCertificate.Subject)

    # 2. Build rclone.exe (with cmount + project patches)
    Write-Host "Building rclone.exe..."
    Invoke-BuildWithSyso `
        -SysoDir $repoRoot `
        -BinaryName "rclone.exe" `
        -Description "rClone Cloud Drive Engine" `
        -Product "rClone Cloud Drive" `
        -Company "rClone Cloud Drive" `
        -Package "." `
        -OutPath (Join-Path $stageDir "rclone.exe") `
        -Tags "cmount" `
        -LdFlags "-s -w"

    # 3. Build rclone-winmgr.exe
    Write-Host "Building rclone-winmgr.exe ($Version)..."
    Invoke-BuildWithSyso `
        -SysoDir (Join-Path $repoRoot "cmd\winmgr") `
        -BinaryName "rclone-winmgr.exe" `
        -Description "rClone Cloud Drive" `
        -Product "rClone Cloud Drive" `
        -Company "rClone Cloud Drive" `
        -Package "./cmd/winmgr" `
        -OutPath (Join-Path $stageDir "rclone-winmgr.exe") `
        -LdFlags "-s -w -H=windowsgui -X main.appReleaseVersion=$Version"

    # 4. Build lightweight uninstaller binary BEFORE embedding payload/bundle.zip
    if (Test-Path -LiteralPath $payloadZip) {
        Remove-Item -LiteralPath $payloadZip -Force
    }
    Write-Host "Building rClone Cloud Drive Uninstall.exe..."
    Invoke-BuildWithSyso `
        -SysoDir (Join-Path $repoRoot "cmd\wininstaller") `
        -BinaryName "rClone Cloud Drive Uninstall.exe" `
        -Description "rClone Cloud Drive Uninstaller" `
        -Product "rClone Cloud Drive" `
        -Company "rClone Cloud Drive" `
        -Package "./cmd/wininstaller" `
        -OutPath (Join-Path $stageDir "rClone Cloud Drive Uninstall.exe") `
        -LdFlags "-s -w -H=windowsgui"

    Copy-Item -LiteralPath $iconPath -Destination (Join-Path $stageDir "rclone.ico") -Force

    # 5. Pack bundle.zip using FileShare.ReadWrite so concurrent AV scanning never blocks archiving.
    Write-Host "Packing embedded payload bundle.zip..."
    Add-Type -AssemblyName System.IO.Compression
    if (Test-Path -LiteralPath $payloadZip) { Remove-Item -LiteralPath $payloadZip -Force }
    $fsOut = [System.IO.File]::Create($payloadZip)
    try {
        $zip = New-Object System.IO.Compression.ZipArchive($fsOut, [System.IO.Compression.ZipArchiveMode]::Create, $false)
        try {
            foreach ($src in (Get-ChildItem -LiteralPath $stageDir -File)) {
                $entry = $zip.CreateEntry($src.Name, [System.IO.Compression.CompressionLevel]::Optimal)
                $es = $entry.Open()
                $fsIn = [System.IO.File]::Open($src.FullName, [System.IO.FileMode]::Open, [System.IO.FileAccess]::Read, ([System.IO.FileShare]::ReadWrite -bor [System.IO.FileShare]::Delete))
                try {
                    $fsIn.CopyTo($es)
                } finally {
                    $fsIn.Dispose()
                    $es.Dispose()
                }
            }
        } finally {
            $zip.Dispose()
        }
    } finally {
        $fsOut.Dispose()
    }

    Write-Host "Building $OutputExe..."
    Invoke-BuildWithSyso `
        -SysoDir (Join-Path $repoRoot "cmd\wininstaller") `
        -BinaryName (Split-Path -Leaf $OutputExe) `
        -Description "rClone Cloud Drive Setup" `
        -Product "rClone Cloud Drive Setup" `
        -Company "rClone Cloud Drive" `
        -Package "./cmd/wininstaller" `
        -OutPath $OutputExe `
        -LdFlags "-s -w -H=windowsgui"

    $fi = Get-Item -LiteralPath $OutputExe
    $hash = (Get-FileHash -LiteralPath $OutputExe -Algorithm SHA256).Hash
    Write-Host ("BUILT={0}" -f $fi.FullName)
    Write-Host ("SIZE_MB={0:N2}" -f ($fi.Length / 1MB))
    Write-Host ("SHA256={0}" -f $hash)
} finally {
    if (Test-Path -LiteralPath $payloadZip) {
        Remove-Item -LiteralPath $payloadZip -Force
    }
    if (Test-Path -LiteralPath $stageDir) {
        Remove-Item -LiteralPath $stageDir -Recurse -Force
    }
    foreach ($d in @($repoRoot, (Join-Path $repoRoot "cmd\winmgr"), (Join-Path $repoRoot "cmd\wininstaller"))) {
        $s = Join-Path $d "resource_windows_amd64.syso"
        if (Test-Path -LiteralPath $s) {
            Remove-Item -LiteralPath $s -Force
        }
    }
    Pop-Location
}
