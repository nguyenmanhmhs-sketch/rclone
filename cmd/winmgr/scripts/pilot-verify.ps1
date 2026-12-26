<#
.SYNOPSIS
    Read-only Windows pilot verification script (Wave 4 & 5) checking flags, config safety, processes, and disk space.
#>
[CmdletBinding()]
param(
    [string]$InstallDir = "$env:LOCALAPPDATA\rclone-winmgr",
    [string]$ConfigPath = "",
    [string]$RclonePath = "rclone.exe"
)

$ErrorActionPreference = "Stop"
if ([string]::IsNullOrWhiteSpace($ConfigPath)) {
    $ConfigPath = Join-Path $InstallDir "mounts.json"
}

Write-Output "=== 1. Process & Mutex Readiness ==="
Get-Process -Name rclone, rclone-winmgr -ErrorAction SilentlyContinue |
    Select-Object Name, Id, Path, StartTime |
    Format-Table -AutoSize

Write-Output "=== 2. Binary Flags Compatibility ==="
$helpText = (& $RclonePath mount --help 2>&1 | Out-String) + "`n" + (& $RclonePath help flags 2>&1 | Out-String)
foreach ($flag in @("--vfs-write-back-max-tries", "--vfs-recycle-bin", "--vfs-conflict-strategy", "--drive-use-trash", "--log-file-utf8-bom")) {
    $hasFlag = $helpText.Contains($flag)
    Write-Output ("Flag {0}: {1}" -f $flag, $hasFlag)
}

Write-Output "=== 3. Configuration & Cache Headroom ==="
if (-not (Test-Path -LiteralPath $ConfigPath)) {
    throw "Missing config file: $ConfigPath"
}
$cfg = Get-Content -LiteralPath $ConfigPath -Encoding UTF8 -Raw | ConvertFrom-Json
Write-Output ("ListenAddr: {0} | Version: {1}" -f $cfg.manager.listen_addr, $cfg.version)
if ($cfg.manager.listen_addr -notmatch "^(127\.0\.0\.1|\[?::1\]?):") {
    throw "manager.listen_addr must be loopback only"
}
foreach ($m in $cfg.mounts) {
    if ($m.hard_delete) {
        throw "hard_delete must remain false on mount $($m.id)"
    }
    Write-Output ("Mount {0} ({1}) -> {2} | Enabled={3} | RecycleBin={4} | MaxTries={5} | RC={6}" -f `
        $m.id, $m.drive_letter, $m.remote, $m.enabled, $m.recycle_bin, $m.write_back_max_tries, $m.rc_addr)
    if ($m.cache_dir -and (Test-Path -LiteralPath $m.cache_dir)) {
        $driveRoot = ([System.IO.Path]::GetPathRoot($m.cache_dir)).TrimEnd("\")
        $disk = Get-CimInstance Win32_LogicalDisk -Filter ("DeviceID='{0}'" -f $driveRoot) -ErrorAction SilentlyContinue
        if ($disk) {
            $freeGB = [math]::Round($disk.FreeSpace / 1GB, 2)
            Write-Output ("  Cache drive {0} free space: {1} GB" -f $driveRoot, $freeGB)
        }
    }
}

Write-Output "=== 4. Scheduled Tasks Check ==="
Get-ScheduledTask -ErrorAction SilentlyContinue |
    Where-Object { $_.TaskName -like "*rclone*" } |
    Select-Object TaskName, State |
    Format-Table -AutoSize

Write-Output "Pilot preflight read-only checks completed."
