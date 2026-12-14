param(
  [string]$Path = '',
  [switch]$NoUi
)

$ErrorActionPreference = 'Stop'
try {
  $OutputEncoding = [System.Text.UTF8Encoding]::new($false)
  [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)
} catch { }

Add-Type -AssemblyName Microsoft.VisualBasic
Add-Type -AssemblyName System.Windows.Forms

function Show-Box {
  param([string]$Text, [string]$Title, [string]$Icon = 'Information')
  if ($NoUi) { Write-Output $Text; return }
  [System.Windows.Forms.MessageBox]::Show($Text, $Title, 'OK', $Icon) | Out-Null
}

function Get-MountInfoMap {
  $map = @{}
  $cfgCandidates = @(
    (Join-Path $env:LOCALAPPDATA 'rclone-winmgr\mounts.json'),
    (Join-Path (Split-Path $PSScriptRoot -Parent) 'mounts.json')
  )
  foreach ($cfgPath in $cfgCandidates) {
    if ($cfgPath -and (Test-Path -LiteralPath $cfgPath)) {
      try {
        $raw = [System.IO.File]::ReadAllText($cfgPath, [System.Text.UTF8Encoding]::new($false))
        $cfg = $raw | ConvertFrom-Json
        foreach ($m in $cfg.mounts) {
          if ($m.drive_letter -and $m.remote) {
            $dl = $m.drive_letter.Substring(0, 1).ToUpper()
            $map[$dl] = @{
              Remote     = $m.remote.TrimEnd(':')
              RecycleBin = [bool]$m.recycle_bin
            }
          }
        }
        if ($map.Count -gt 0) { return $map }
      } catch { }
    }
  }
  Get-CimInstance Win32_Process -Filter "name='rclone.exe'" -ErrorAction SilentlyContinue | ForEach-Object {
    if ($_.CommandLine -match 'mount\s+(\S+?):?\s+([A-Za-z]):') {
      $dl = $Matches[2].ToUpper()
      $map[$dl] = @{
        Remote     = $Matches[1].TrimEnd(':')
        RecycleBin = ($_.CommandLine -match '--vfs-recycle-bin')
      }
    }
  }
  return $map
}

function Copy-DirectoryRecursive {
  param([string]$SrcDir, [string]$DstDir)
  New-Item -ItemType Directory -Path $DstDir -Force | Out-Null
  $entries = Get-ChildItem -LiteralPath $SrcDir -Force -ErrorAction Stop
  foreach ($e in $entries) {
    $dstPath = Join-Path $DstDir $e.Name
    if ($e.PSIsContainer) {
      Copy-DirectoryRecursive -SrcDir $e.FullName -DstDir $dstPath
    } else {
      [System.IO.File]::Copy($e.FullName, $dstPath, $true)
    }
  }
}

if ([string]::IsNullOrWhiteSpace($Path)) {
  Show-Box -Text 'Thiếu đường dẫn.' -Title 'Xoá (có backup máy) - rclone' -Icon 'Warning'
  exit 1
}

$item = Get-Item -LiteralPath $Path -Force -ErrorAction SilentlyContinue
if ($null -eq $item) {
  Show-Box -Text "Không tìm thấy:`r`n$Path" -Title 'Xoá (có backup máy) - rclone' -Icon 'Warning'
  exit 1
}

$fullPath = $item.FullName
if ($fullPath.Length -lt 4 -or $fullPath[1] -ne ':') {
  Show-Box -Text "Không thể xoá gốc ổ đĩa hoặc đường dẫn không hợp lệ:`r`n$fullPath" -Title 'Xoá (có backup máy) - rclone' -Icon 'Warning'
  exit 1
}

$drive = $fullPath.Substring(0, 1).ToUpper()
$mountMap = Get-MountInfoMap
if (-not $mountMap.ContainsKey($drive)) {
  Show-Box -Text "Ổ $drive`: không phải ổ mount rclone." -Title 'Xoá (có backup máy) - rclone' -Icon 'Error'
  exit 1
}

$info = $mountMap[$drive]
$remote = $info.Remote
$rel = $fullPath.Substring(3) -replace '\\', '/'
$remotePath = "$remote`:$rel"

$baseDir = Join-Path $env:LOCALAPPDATA 'rclone-winmgr'
$stageRoot = Join-Path $baseDir 'trash-stage'
$logDir = Join-Path $baseDir 'logs'
New-Item -ItemType Directory -Path $stageRoot, $logDir -Force | Out-Null

$stamp = Get-Date -Format 'yyyyMMdd_HHmmss_fff'
$inBin = $false

if (-not $item.PSIsContainer) {
  # Read file completely so cloud-only files are hydrated into VFS cache before deletion.
  $buf = New-Object byte[] 65536
  $fs = [System.IO.File]::OpenRead($fullPath)
  try {
    while ($fs.Read($buf, 0, $buf.Length) -gt 0) { }
  } finally {
    $fs.Close()
  }

  if ($info.RecycleBin) {
    Remove-Item -LiteralPath $fullPath -Force
    $inBin = $true
  } else {
    $stageDir = Join-Path $stageRoot $stamp
    New-Item -ItemType Directory -Path $stageDir -Force | Out-Null
    $stagedFile = Join-Path $stageDir $item.Name
    [System.IO.File]::Copy($fullPath, $stagedFile, $true)
    $stagedInfo = Get-Item -LiteralPath $stagedFile -Force
    if ($stagedInfo.Length -ne $item.Length) {
      Show-Box -Text "Backup không khớp kích thước. KHÔNG xoá:`r`n$fullPath" -Title 'Xoá (có backup máy)' -Icon 'Error'
      exit 1
    }
    [Microsoft.VisualBasic.FileIO.FileSystem]::DeleteFile(
      $stagedFile,
      [Microsoft.VisualBasic.FileIO.UIOption]::OnlyErrorDialogs,
      [Microsoft.VisualBasic.FileIO.RecycleOption]::SendToRecycleBin
    )
    Remove-Item -LiteralPath $stageDir -Force -ErrorAction SilentlyContinue
    $inBin = $true
    Remove-Item -LiteralPath $fullPath -Force
  }
} else {
  $srcFileCount = @(Get-ChildItem -LiteralPath $fullPath -Recurse -File -Force -ErrorAction Stop).Count
  $stageDir = Join-Path $stageRoot $stamp
  $stagedFolder = Join-Path $stageDir $item.Name
  Copy-DirectoryRecursive -SrcDir $fullPath -DstDir $stagedFolder
  $dstFileCount = @(Get-ChildItem -LiteralPath $stagedFolder -Recurse -File -Force -ErrorAction Stop).Count
  if ($dstFileCount -ne $srcFileCount) {
    Show-Box -Text "Backup thư mục chưa đủ tệp ($dstFileCount/$srcFileCount). KHÔNG xoá:`r`n$fullPath" -Title 'Xoá (có backup máy)' -Icon 'Error'
    exit 1
  }
  [Microsoft.VisualBasic.FileIO.FileSystem]::DeleteDirectory(
    $stagedFolder,
    [Microsoft.VisualBasic.FileIO.UIOption]::OnlyErrorDialogs,
    [Microsoft.VisualBasic.FileIO.RecycleOption]::SendToRecycleBin
  )
  Remove-Item -LiteralPath $stageDir -Force -ErrorAction SilentlyContinue
  $inBin = $true
  Remove-Item -LiteralPath $fullPath -Recurse -Force
}

$logLine = "{0} inBin={1} path={2} remote={3}" -f (Get-Date -Format 's'), $inBin, $fullPath, $remotePath
[System.IO.File]::AppendAllText((Join-Path $logDir 'trash.log'), $logLine + "`r`n", [System.Text.UTF8Encoding]::new($false))

Show-Box -Text ("Đã xoá và lưu bản sao vào Recycle Bin (Windows).`r`nTệp: {0}`r`nRemote: {1}" -f $fullPath, $remotePath) -Title 'Xoá (có backup máy)' -Icon 'Information'
exit 0
