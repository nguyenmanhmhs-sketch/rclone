<#
.SYNOPSIS
    Deploys rclone-winmgr as the single non-elevated mount controller with legacy backup, Startup/Run inventory, and -DryRun support.
.PARAMETER DryRun
    Simulates inventory, config/flag checks, and task creation without changing scheduled tasks or killing processes.
.PARAMETER Rollback
    Unregisters the RcloneWinMgr scheduled task and preserves backed-up legacy entries in BackupDir for manual restore.
#>
[CmdletBinding()]
param(
    [switch]$DryRun,
    [switch]$Rollback,
    [string]$InstallDir = "$env:LOCALAPPDATA\rclone-winmgr",
    [string]$BackupDir = "$env:LOCALAPPDATA\rclone-winmgr\backup_legacy",
    [string]$LegacyDir = "D:\Scripts",
    [string]$ConfigPath = "",
    [string]$BisyncPairsPath = "",
    [string]$BisyncLocalDir = "D:\Bisync"
)

$ErrorActionPreference = "Stop"
$TaskName = "RcloneWinMgr"

function Write-PlanLog {
    param([string]$Message)
    $prefix = if ($DryRun) { "[DRY-RUN] " } else { "[DEPLOY] " }
    Write-Output "$prefix$Message"
}

if ([string]::IsNullOrWhiteSpace($ConfigPath)) {
    $ConfigPath = Join-Path $InstallDir "mounts.json"
}

if ($Rollback) {
    Write-PlanLog "Checking rollback backup at $BackupDir"
    if (-not (Test-Path -LiteralPath $BackupDir)) {
        throw "Backup directory not found: $BackupDir"
    }
    if (-not $DryRun) {
        if (Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue) {
            Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false
        }
    }
    Write-PlanLog "Removed $TaskName scheduled task. Re-enable one verified legacy controller manually from $BackupDir."
    exit 0
}

# Safety guard against empty bisync loops (section 4.8).
if ($BisyncPairsPath -and (Test-Path -LiteralPath $BisyncPairsPath)) {
    $pairsRaw = Get-Content -LiteralPath $BisyncPairsPath -Encoding UTF8 -Raw
    if ($pairsRaw.Trim() -eq "[]" -or (Test-Path -LiteralPath $BisyncLocalDir -and (Get-ChildItem -LiteralPath $BisyncLocalDir -Force | Measure-Object).Count -eq 0)) {
        Write-PlanLog "Legacy bisync pairs or $BisyncLocalDir is empty; keeping legacy bisync disabled."
    }
}

$startupDir = [Environment]::GetFolderPath("Startup")
$startupItems = @()
$activeStartupItems = @()
if (Test-Path -LiteralPath $startupDir) {
    $startupFiles = Get-ChildItem -LiteralPath $startupDir -File -ErrorAction SilentlyContinue |
        Where-Object { $_.Name -match "rclone|onedrive|mount|emc" }
    $startupItems = $startupFiles | Select-Object FullName, LastWriteTime
    $activeStartupItems = $startupFiles |
        Where-Object { $_.Extension.ToLowerInvariant() -in @(".vbs", ".bat", ".cmd", ".ps1", ".lnk") } |
        Select-Object FullName, Name, LastWriteTime
}

$runKeys = @()
$hkcuRun = "HKCU:\Software\Microsoft\Windows\CurrentVersion\Run"
if (Test-Path $hkcuRun) {
    $props = Get-ItemProperty -Path $hkcuRun
    foreach ($p in $props.PSObject.Properties) {
        if ($p.Name -notlike "PS*" -and ($p.Value -match "rclone|winmgr")) {
            $runKeys += @{ Name = $p.Name; Value = [string]$p.Value }
        }
    }
}

$inventory = @{
    timestamp     = (Get-Date).ToString("o")
    scripts       = @()
    tasks         = @()
    startup       = $startupItems
    activeStartup = $activeStartupItems
    runKeys       = $runKeys
}

if (Test-Path -LiteralPath $LegacyDir) {
    $inventory.scripts = @(Get-ChildItem -LiteralPath $LegacyDir -Include *.ps1,*.bat,*.vbs -Recurse -ErrorAction SilentlyContinue |
        Select-Object FullName, LastWriteTime)
}
$inventory.tasks = @(Get-ScheduledTask -ErrorAction SilentlyContinue |
    Where-Object { $_.TaskName -like "*rclone*" } |
    Select-Object TaskName, TaskPath, State)

Write-PlanLog ("Inventory: {0} script(s), {1} task(s), {2} startup item(s) ({3} active), {4} Run entry(s)." -f `
    $inventory.scripts.Count, $inventory.tasks.Count, $inventory.startup.Count, $activeStartupItems.Count, $inventory.runKeys.Count)
if ($DryRun -and $activeStartupItems.Count -gt 0) {
    Write-PlanLog ("Would disable active startup item(s): {0}" -f (($activeStartupItems | ForEach-Object { $_.Name }) -join ", "))
}

if (Test-Path -LiteralPath $ConfigPath) {
    $cfgObj = Get-Content -LiteralPath $ConfigPath -Encoding UTF8 -Raw | ConvertFrom-Json
    if ([string]::IsNullOrWhiteSpace($cfgObj.manager.rc_htpasswd_path)) {
        Write-PlanLog "manager.rc_htpasswd_path is empty: rclone-winmgr.exe will generate an ephemeral 0600 bcrypt rc.htpasswd at startup."
    } elseif (-not (Test-Path -LiteralPath $cfgObj.manager.rc_htpasswd_path)) {
        Write-PlanLog "Note: $($cfgObj.manager.rc_htpasswd_path) does not exist yet and will be initialized by rclone-winmgr.exe."
    }
    foreach ($m in $cfgObj.mounts) {
        if ($m.hard_delete -eq $true) {
            throw "Safety violation in ${ConfigPath}: mount $($m.id) has hard_delete=true"
        }
    }
    Write-PlanLog ("Validated config v{0} with {1} mount(s)." -f $cfgObj.version, $cfgObj.mounts.Count)
} else {
    Write-PlanLog "Warning: Config not found yet at $ConfigPath (required before live launch)."
}

if (-not $DryRun) {
    New-Item -ItemType Directory -Path $BackupDir -Force | Out-Null
    $inventory | ConvertTo-Json -Depth 5 | Set-Content -LiteralPath (Join-Path $BackupDir "inventory.json") -Encoding UTF8
    foreach ($s in $inventory.scripts) {
        Copy-Item -LiteralPath $s.FullName -Destination $BackupDir -Force
    }
    foreach ($sc in $startupItems) {
        Copy-Item -LiteralPath $sc.FullName -Destination $BackupDir -Force
    }
    foreach ($asc in $activeStartupItems) {
        $disabledPath = "$($asc.FullName).disabled"
        if (Test-Path -LiteralPath $disabledPath) {
            $disabledPath = "$($asc.FullName).disabled-$((Get-Date).ToString('yyyyMMdd-HHmmss'))"
        }
        Move-Item -LiteralPath $asc.FullName -Destination $disabledPath -Force
        Write-PlanLog "Disabled active startup item: $($asc.Name) -> $([System.IO.Path]::GetFileName($disabledPath))"
    }

    # Stop watchdog tasks before supervisors so nothing respawns during cutover.
    foreach ($t in @($inventory.tasks | Where-Object { $_ -and $_.TaskName -and $_.TaskName -ne $TaskName })) {
        Disable-ScheduledTask -TaskName $t.TaskName -TaskPath $t.TaskPath -ErrorAction SilentlyContinue | Out-Null
    }

    $exePath = Join-Path $InstallDir "rclone-winmgr.exe"
    if (-not (Test-Path -LiteralPath $exePath)) {
        throw "rclone-winmgr.exe not found at $exePath"
    }

    $rclonePath = Join-Path $InstallDir "rclone.exe"
    $taskArgs = ('--config "{0}"' -f $ConfigPath)
    if (Test-Path -LiteralPath $rclonePath) {
        $taskArgs = ('--config "{0}" --rclone "{1}"' -f $ConfigPath, $rclonePath)
    }
    $action = New-ScheduledTaskAction -Execute $exePath -Argument $taskArgs -WorkingDirectory $InstallDir
    $trigger = New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME
    $principal = New-ScheduledTaskPrincipal -UserId $env:USERNAME -LogonType Interactive -RunLevel Limited
    $settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -ExecutionTimeLimit (New-TimeSpan -Days 0)
    Register-ScheduledTask -TaskName $TaskName -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null

    $iconFile = Join-Path $InstallDir "rclone.ico"
    $iconVal = if (Test-Path -LiteralPath $iconFile) { $iconFile } else { "$exePath,0" }
    $menuDefs = @(
        @{ Name = "RcloneShareAnon"; Label = "Chia sẻ: link xem (ai có link)"; Cmd = ('"{0}" --action share --path "%1" --type view --scope anonymous' -f $exePath) },
        @{ Name = "RcloneShareEdit"; Label = "Chia sẻ: link chỉnh sửa (trong tổ chức)"; Cmd = ('"{0}" --action share --path "%1" --type edit --scope organization' -f $exePath) },
        @{ Name = "RcloneShareView"; Label = "Chia sẻ: link xem (trong tổ chức)"; Cmd = ('"{0}" --action share --path "%1" --type view --scope organization' -f $exePath) },
        @{ Name = "RcloneTrash"; Label = "Xoá (có backup máy)"; Cmd = ('"{0}" --action trash --path "%1"' -f $exePath) }
    )
    foreach ($rootKey in @("HKCU:\Software\Classes\*\shell", "HKCU:\Software\Classes\Directory\shell")) {
        if (-not (Test-Path -LiteralPath $rootKey)) {
            New-Item -Path $rootKey -Force | Out-Null
        }
        foreach ($md in $menuDefs) {
            $itemKey = "$rootKey\$($md.Name)"
            $cmdKey = "$itemKey\command"
            if (-not (Test-Path -LiteralPath $itemKey)) { New-Item -Path $itemKey -Force | Out-Null }
            if (-not (Test-Path -LiteralPath $cmdKey)) { New-Item -Path $cmdKey -Force | Out-Null }
            Set-ItemProperty -LiteralPath $itemKey -Name "MUIVerb" -Value $md.Label
            Set-ItemProperty -LiteralPath $itemKey -Name "Icon" -Value $iconVal
            Set-ItemProperty -LiteralPath $cmdKey -Name "(default)" -Value $md.Cmd
        }
        foreach ($bisyncKey in @("RcloneBisyncOff", "RcloneBisyncOn", "RcloneBisyncOpen")) {
            $bkPath = "$rootKey\$bisyncKey"
            if (Test-Path -LiteralPath $bkPath) {
                Set-ItemProperty -LiteralPath $bkPath -Name "Icon" -Value $iconVal
            }
        }
    }
    Write-PlanLog "Updated HKCU Explorer context menus (RcloneShare*, RcloneTrash) to native rclone-winmgr.exe with icon $iconVal."
} else {
    Write-PlanLog "Would update HKCU Explorer context menus (RcloneShareAnon, RcloneShareEdit, RcloneShareView, RcloneTrash) under *\shell and Directory\shell."
}

Write-PlanLog "Completed deployment plan cleanly."
