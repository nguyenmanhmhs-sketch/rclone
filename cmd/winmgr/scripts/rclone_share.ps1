param(
  [Parameter(Mandatory=$true)][string]$Path,
  [ValidateSet('view','edit')][string]$Type = 'view',
  [ValidateSet('organization','anonymous')][string]$Scope = 'organization',
  [string]$Expire = '',
  [switch]$Quiet
)

$ErrorActionPreference = 'Stop'
try {
  $OutputEncoding = [System.Text.UTF8Encoding]::new($false)
  [Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)
} catch { }

Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing

function Find-RcloneExe {
  $candidates = @(
    (Join-Path $env:LOCALAPPDATA 'rclone-winmgr\rclone.exe'),
    (Join-Path (Split-Path $PSScriptRoot -Parent) 'rclone.exe')
  )
  foreach ($c in $candidates) {
    if ($c -and (Test-Path -LiteralPath $c)) { return $c }
  }
  $cmd = Get-Command rclone.exe -ErrorAction SilentlyContinue
  if ($cmd -and $cmd.Source) { return $cmd.Source }
  $pkg = Get-ChildItem -Path (Join-Path $env:LOCALAPPDATA 'Microsoft\WinGet\Packages') -Recurse -Filter rclone.exe -ErrorAction SilentlyContinue | Select-Object -First 1
  if ($pkg) { return $pkg.FullName }
  return $null
}

function Get-MountMap {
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
            $map[$dl] = $m.remote.TrimEnd(':')
          }
        }
        if ($map.Count -gt 0) { return $map }
      } catch { }
    }
  }
  Get-CimInstance Win32_Process -Filter "name='rclone.exe'" -ErrorAction SilentlyContinue | ForEach-Object {
    if ($_.CommandLine -match 'mount\s+(\S+?):?\s+([A-Za-z]):') {
      $map[$Matches[2].ToUpper()] = $Matches[1].TrimEnd(':')
    }
  }
  if (-not $map.ContainsKey('X')) { $map['X'] = 'onedrive' }
  if (-not $map.ContainsKey('Y')) { $map['Y'] = 'emc-va' }
  return $map
}

function Invoke-RcloneLink {
  param([string]$ExePath, [string[]]$LinkArgs)
  $prevPref = $ErrorActionPreference
  $ErrorActionPreference = 'Continue'
  $out = & $ExePath @LinkArgs 2>&1 | ForEach-Object { $_.ToString() }
  $code = $LASTEXITCODE
  $ErrorActionPreference = $prevPref
  return @{ Code = $code; Output = $out }
}

$exe = Find-RcloneExe
if (-not $exe) {
  $errMsg = 'Không tìm thấy rclone.exe.'
  if ($Quiet) { Write-Output "ERROR: $errMsg"; exit 1 }
  [System.Windows.Forms.MessageBox]::Show($errMsg, 'Chia sẻ - rclone', 'OK', 'Error') | Out-Null
  exit 1
}

try {
  $full = (Resolve-Path -LiteralPath $Path -ErrorAction Stop).Path
} catch {
  $errMsg = "Không tìm thấy đường dẫn:`n$Path"
  if ($Quiet) { Write-Output "ERROR: $errMsg"; exit 1 }
  [System.Windows.Forms.MessageBox]::Show($errMsg, 'Chia sẻ - rclone', 'OK', 'Error') | Out-Null
  exit 1
}

if ($full.Length -lt 2 -or $full[1] -ne ':') {
  $errMsg = "Chỉ hỗ trợ ổ đĩa đã mount (X:, Y:).`nĐường dẫn: $full"
  if ($Quiet) { Write-Output "ERROR: $errMsg"; exit 1 }
  [System.Windows.Forms.MessageBox]::Show($errMsg, 'Chia sẻ - rclone', 'OK', 'Error') | Out-Null
  exit 1
}

$map = Get-MountMap
$letter = $full.Substring(0, 1).ToUpper()
if (-not $map.ContainsKey($letter)) {
  $errMsg = "Ổ $letter`: không phải ổ mount rclone.`nCác ổ hỗ trợ: $($map.Keys -join ', ')"
  if ($Quiet) { Write-Output "ERROR: $errMsg"; exit 1 }
  [System.Windows.Forms.MessageBox]::Show($errMsg, 'Chia sẻ - rclone', 'OK', 'Error') | Out-Null
  exit 1
}

$remote = $map[$letter]
$rel = if ($full.Length -gt 3) { $full.Substring(3) -replace '\\', '/' } else { '' }
$target = if ($rel -eq '') { "$remote`:" } else { "$remote`:$rel" }

$baseArgs = @('link', $target, '--onedrive-link-scope', $Scope, '--onedrive-link-type', $Type, '--onedrive-link-web-url')
$effectiveExpire = ''
$argsToRun = @($baseArgs)
if ($Scope -eq 'anonymous') {
  $effectiveExpire = if ([string]::IsNullOrWhiteSpace($Expire)) { '7d' } else { $Expire }
  $argsToRun += @('--expire', $effectiveExpire)
} elseif (-not [string]::IsNullOrWhiteSpace($Expire)) {
  $effectiveExpire = $Expire
  $argsToRun += @('--expire', $effectiveExpire)
}

$res = Invoke-RcloneLink -ExePath $exe -LinkArgs $argsToRun
$link = ($res.Output | Where-Object { $_ -match '^https?://' } | Select-Object -Last 1)
if (($res.Code -ne 0 -or -not $link) -and $Scope -eq 'organization' -and $effectiveExpire -ne '') {
  $msgText = ($res.Output | Out-String)
  if ($msgText -match '400|expir|invalidRequest') {
    $effectiveExpire = ''
    $res = Invoke-RcloneLink -ExePath $exe -LinkArgs $baseArgs
    $link = ($res.Output | Where-Object { $_ -match '^https?://' } | Select-Object -Last 1)
  }
}

if ($res.Code -ne 0 -or -not $link) {
  $msg = ($res.Output | Out-String).Trim()
  if ($Scope -eq 'anonymous' -and $msg -match 'invalidRequest|400|not permitted|disabled|accessDenied') {
    $msg = "Tài khoản/tổ chức không cho phép tạo link công khai (ai có link). Hãy dùng link trong tổ chức.`n`nChi tiết: $msg"
  }
  if ($Quiet) { Write-Output "ERROR: $msg"; exit 1 }
  [System.Windows.Forms.MessageBox]::Show("Tạo link thất bại (exit $($res.Code)).`n`n$msg", 'Chia sẻ - rclone', 'OK', 'Error') | Out-Null
  exit 1
}

try {
  [System.Windows.Forms.Clipboard]::SetText($link)
} catch {
  try { Set-Clipboard -Value $link } catch { }
}

if ($Quiet) {
  Write-Output $link
  exit 0
}

$scopeLabel = if ($Scope -eq 'anonymous') { 'Ai có link' } else { 'Trong tổ chức' }
$typeLabel = if ($Type -eq 'edit') { 'Chỉnh sửa' } else { 'Chỉ xem' }
$expLabel = if ($effectiveExpire) { $effectiveExpire } else { 'Không đặt' }

$form = New-Object System.Windows.Forms.Form
$form.Text = 'Link chia sẻ - rclone'
$form.Width = 640
$form.Height = 195
$form.StartPosition = 'CenterScreen'
$form.TopMost = $true
$form.FormBorderStyle = 'FixedDialog'
$form.MaximizeBox = $false
$form.MinimizeBox = $false

$icoCandidates = @(
  (Join-Path $env:LOCALAPPDATA 'rclone-winmgr\rclone.ico'),
  (Join-Path (Split-Path $PSScriptRoot -Parent) 'rclone.ico')
)
foreach ($icoPath in $icoCandidates) {
  if ($icoPath -and (Test-Path -LiteralPath $icoPath)) {
    try { $form.Icon = New-Object System.Drawing.Icon($icoPath); break } catch { }
  }
}

$lbl = New-Object System.Windows.Forms.Label
$lbl.Text = "Đã copy vào clipboard. Phạm vi: $scopeLabel | Quyền: $typeLabel | Hết hạn: $expLabel"
$lbl.Left = 12; $lbl.Top = 12; $lbl.Width = 600; $lbl.Height = 20
$form.Controls.Add($lbl)

$tb = New-Object System.Windows.Forms.TextBox
$tb.Text = $link
$tb.Left = 12; $tb.Top = 38; $tb.Width = 600; $tb.Height = 24
$tb.ReadOnly = $true
$form.Controls.Add($tb)

$btnCopy = New-Object System.Windows.Forms.Button
$btnCopy.Text = 'Copy lại'
$btnCopy.Left = 12; $btnCopy.Top = 78; $btnCopy.Width = 95
$btnCopy.Add_Click({
  try { [System.Windows.Forms.Clipboard]::SetText($tb.Text) } catch { Set-Clipboard -Value $tb.Text }
  $lbl.Text = 'Đã copy lại vào clipboard.'
})
$form.Controls.Add($btnCopy)

$btnOpen = New-Object System.Windows.Forms.Button
$btnOpen.Text = 'Mở link'
$btnOpen.Left = 116; $btnOpen.Top = 78; $btnOpen.Width = 95
$btnOpen.Add_Click({ Start-Process $tb.Text })
$form.Controls.Add($btnOpen)

$btnClose = New-Object System.Windows.Forms.Button
$btnClose.Text = 'Đóng'
$btnClose.Left = 517; $btnClose.Top = 78; $btnClose.Width = 95
$btnClose.Add_Click({ $form.Close() })
$form.Controls.Add($btnClose)

$form.Add_Shown({
  $wa = [System.Windows.Forms.Screen]::PrimaryScreen.WorkingArea
  $form.Location = New-Object System.Drawing.Point(
    [int](($wa.Width - $form.Width) / 2),
    [int](($wa.Height - $form.Height) / 2))
  $tb.SelectAll(); $tb.Focus()
})
[void]$form.ShowDialog()
