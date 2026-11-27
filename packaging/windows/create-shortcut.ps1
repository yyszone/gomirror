param(
    [string]$ExePath = (Join-Path (Split-Path -Parent $PSScriptRoot) 'dist\gomirror-windows-amd64.exe'),
    [string]$IconPath = (Join-Path (Split-Path -Parent $PSScriptRoot) 'assets\icons\gomirror.ico')
)
$ErrorActionPreference = 'Stop'
if (-not (Test-Path $ExePath)) { throw "找不到程序：$ExePath；请先在项目目录运行 make windows。" }
if (-not (Test-Path $IconPath)) { throw "找不到图标：$IconPath" }
$ExePath = (Resolve-Path $ExePath).Path
$IconPath = (Resolve-Path $IconPath).Path
$desktop = [Environment]::GetFolderPath('Desktop')
$linkPath = Join-Path $desktop 'GoMirror.lnk'
$shell = New-Object -ComObject WScript.Shell
$link = $shell.CreateShortcut($linkPath)
$link.TargetPath = $ExePath
$link.WorkingDirectory = Split-Path -Parent $ExePath
$link.IconLocation = $IconPath
$link.Description = 'GoMirror Android 投屏与远程控制'
$link.Save()
Write-Host "已创建桌面快捷方式：$linkPath"
