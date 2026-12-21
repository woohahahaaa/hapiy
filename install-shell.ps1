# hapiy desktop shell installer for Windows. Run in PowerShell:
#
#   $env:HAPIY_SHELL_URL='https://…'; irm https://raw.githubusercontent.com/woohahahaaa/hapiy/main/install-shell.ps1 | iex
#
# 只装那个桌面外壳（WinForms + WebView2 的小浏览器），前后端和自启一样不动。
# 壳要打开的地址由 HAPIY_SHELL_URL 给，写进 %USERPROFILE%\.hapiy\shell-url；
# 壳开机先读它，读不到才退回它在构建时预设的地址，再退回本机 18009 端口的服务。
#
# 环境变量：
#   $env:HAPIY_SHELL_URL   壳要打开的地址（不填=沿用壳里预设的那一个）
#   $env:HAPIY_HOME        安装根目录（默认 %LOCALAPPDATA%\hapiy）
#
# 本文件由 woohkit 在 release 时按项目配置渲染生成，勿手改。
$ErrorActionPreference = "Stop"

$Base = "https://github.com/woohahahaaa/hapiy/releases/latest/download"
$Asset = ""
$Name = "hapiy"
$Root = if ($env:HAPIY_HOME) { $env:HAPIY_HOME } else { Join-Path $env:LOCALAPPDATA $Name }
$ShellDst = Join-Path $Root $Name
$StateDir = Join-Path $env:USERPROFILE ".hapiy"

function Say([string]$Message) { Write-Host "[hapiy] $Message" }

if (-not $Asset) { throw "这个项目还没有单独的壳包；完整版用 install.ps1" }

$Work = Join-Path $env:TEMP ("hapiy-shell-" + [guid]::NewGuid().ToString("n"))
New-Item -ItemType Directory -Path $Work -Force | Out-Null
try {
    Say "downloading the desktop shell ($Asset) ..."
    Invoke-WebRequest -UseBasicParsing -Uri "$Base/$Asset" -OutFile (Join-Path $Work $Asset)
    Invoke-WebRequest -UseBasicParsing -Uri "$Base/SHA256SUMS" -OutFile (Join-Path $Work "SHA256SUMS")

    Say "verifying checksum ..."
    $Line = Select-String -Path (Join-Path $Work "SHA256SUMS") -Pattern ("\s+" + [regex]::Escape($Asset) + "$") | Select-Object -First 1
    if (-not $Line) { throw "$Asset is not listed in SHA256SUMS" }
    $Expected = ($Line.Line.Trim() -split '\s+')[0].ToLower()
    $Actual = (Get-FileHash (Join-Path $Work $Asset) -Algorithm SHA256).Hash.ToLower()
    if ($Actual -ne $Expected) { throw "checksum mismatch (got $Actual)" }

    Expand-Archive -Path (Join-Path $Work $Asset) -DestinationPath $Work -Force
    $Src = Join-Path $Work $Name
    $ShellExe = Join-Path $ShellDst "$Name.exe"
    if (-not (Test-Path (Join-Path $Src "$Name.exe"))) { throw "archive is missing $Name.exe" }

    # 升级时先关掉正在运行的外壳；只关路径匹配的那个。
    Get-Process -Name $Name -ErrorAction SilentlyContinue | ForEach-Object {
        try { if ($_.Path -eq $ShellExe) { Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue } } catch { }
    }

    Say "installing to $ShellDst ..."
    Remove-Item $ShellDst -Recurse -Force -ErrorAction SilentlyContinue
    New-Item -ItemType Directory -Path $ShellDst -Force | Out-Null
    # 拷目录内容而不是整个目录：目标已存在时 Copy-Item 会再套一层。
    Copy-Item (Join-Path $Src "*") $ShellDst -Recurse -Force

    $Missing = @()
    foreach ($f in "$Name.exe", "Microsoft.Web.WebView2.Core.dll", "Microsoft.Web.WebView2.WinForms.dll", "WebView2Loader.dll") {
        $p = Join-Path $ShellDst $f
        if (-not (Test-Path $p) -or (Get-Item $p).Length -le 0) { $Missing += $f }
    }
    if ($Missing.Count -gt 0) { throw ("desktop shell files are incomplete (" + ($Missing -join ", ") + ")") }

    $Desktop = [Environment]::GetFolderPath("Desktop")
    $Link = $ShellExe
    if (Test-Path $Desktop) {
        $Link = Join-Path $Desktop "$Name.lnk"
        $Ws = New-Object -ComObject WScript.Shell
        $Shortcut = $Ws.CreateShortcut($Link)
        $Shortcut.TargetPath = $ShellExe
        $Shortcut.WorkingDirectory = $ShellDst
        $Shortcut.IconLocation = "$ShellExe,0"
        $Shortcut.Description = "hapiy 控制台"
        $Shortcut.Save()
        Say "desktop shortcut: $Link"
    }

    # 壳要打开的地址：写进运行时那一份，壳开机先读它。
    if ($env:HAPIY_SHELL_URL) {
        New-Item -ItemType Directory -Path $StateDir -Force | Out-Null
        Set-Content -LiteralPath (Join-Path $StateDir "shell-url") -Value $env:HAPIY_SHELL_URL -Encoding ASCII
        Say "the shell will open $env:HAPIY_SHELL_URL"
    } else {
        Say "no HAPIY_SHELL_URL given - 壳沿用自己预设的那个地址"
    }

    Say "done - open $Link"
} finally {
    Remove-Item $Work -Recurse -Force -ErrorAction SilentlyContinue
}
