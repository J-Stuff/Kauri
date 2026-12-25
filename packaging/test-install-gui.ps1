# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright The Kauri Authors
#
# usage: powershell -File packaging\test-install-gui.ps1 PICTURES
#
# Uses the installed window for Windows as a screen reader would, and saves
# pictures of it in the folder PICTURES. Run it after test-install.sh,
# which leaves a backup behind, on a computer you can throw away, as an
# administrator whom Windows doesn't ask for approval.
param([Parameter(Mandatory)][string]$Pictures)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version 3
Add-Type -AssemblyName UIAutomationClient, UIAutomationTypes, System.Windows.Forms, System.Drawing
$null = New-Item -ItemType Directory -Force $Pictures
$kauri = Join-Path $env:ProgramFiles 'Kauri'
$folder = Join-Path $kauri 'window'

Add-Type -Namespace Kauri -Name Native -MemberDefinition @'
[DllImport("user32.dll")] public static extern bool PrintWindow(IntPtr window, IntPtr target, uint flags);
'@

function Save-Screen($name) {
  $area = [Windows.Forms.Screen]::PrimaryScreen.Bounds
  $picture = New-Object Drawing.Bitmap $area.Width, $area.Height
  [Drawing.Graphics]::FromImage($picture).CopyFromScreen($area.Location, [Drawing.Point]::Empty, $area.Size)
  $picture.Save((Join-Path $Pictures "$name.png"))
}

# Saves the window that has this part in it. Windows draws it for this, so that
# it doesn't matter what covers it: on a new Windows 11 that is a welcome screen.
function Save-Window($name, $part) {
  $walker = [Windows.Automation.TreeWalker]::ControlViewWalker
  while ($part.Current.ControlType -ne [Windows.Automation.ControlType]::Window) { $part = $walker.GetParent($part) }
  $area = $part.Current.BoundingRectangle
  $picture = New-Object Drawing.Bitmap ([int]$area.Width), ([int]$area.Height)
  $graphics = [Drawing.Graphics]::FromImage($picture)
  $target = $graphics.GetHdc()
  $drawn = [Kauri.Native]::PrintWindow([IntPtr]$part.Current.NativeWindowHandle, $target, 3) # 3: without title bar and borders, as in $area; and all of its content
  $graphics.ReleaseHdc($target)
  if (!$drawn) { Stop-Test "Windows can't draw the window for the picture $name" }
  $picture.Save((Join-Path $Pictures "$name.png"))
}

function Stop-Test($why) {
  Save-Screen 'failed'
  Write-Host "The window has:"
  Get-Parts | ForEach-Object { Write-Host "  $($_.Current.ControlType.ProgrammaticName): $($_.Current.Name)" }
  throw "FAILED: $why"
}

# Everything in the windows of this program that a screen reader can find.
function Get-Parts {
  $condition = New-Object Windows.Automation.PropertyCondition(
    [Windows.Automation.AutomationElement]::ProcessIdProperty, $script:window.Id)
  [Windows.Automation.AutomationElement]::RootElement.FindAll('Children', $condition) | ForEach-Object {
    $_
    $_.FindAll('Descendants', [Windows.Automation.Condition]::TrueCondition)
  }
}

function Wait-Part($name, $type = '*') {
  foreach ($try in 1..60) {
    $found = Get-Parts | Where-Object {
      $_.Current.Name -like $name -and $_.Current.ControlType.ProgrammaticName -like "ControlType.$type" -and $_.Current.IsEnabled
    } | Select-Object -First 1
    if ($found) { return $found }
    Start-Sleep -Milliseconds 500
  }
  Stop-Test "there is no $type named $name"
}

function Push-Button($name) {
  (Wait-Part $name 'Button').GetCurrentPattern([Windows.Automation.InvokePattern]::Pattern).Invoke()
}

Write-Host '== What is installed'
$dlls = Get-ChildItem $kauri -Filter *.dll
if ($dlls) { throw "FAILED: these are in a folder that is in PATH: $dlls" }
$shortcut = Join-Path $env:ProgramData 'Microsoft\Windows\Start Menu\Programs\Kauri.lnk'
$target = (New-Object -ComObject WScript.Shell).CreateShortcut($shortcut).TargetPath
if ($target -ne "$folder\kauri-gui.exe") { throw "FAILED: the shortcut is for $target" }
(Get-Item $target).VersionInfo | Format-List FileDescription, ProductVersion, CompanyName
if ((Get-Item $target).VersionInfo.FileDescription -ne 'Kauri') { throw 'FAILED: the window has no description' }

Write-Host '== Open it from the Start menu'
Start-Process $shortcut
foreach ($try in 1..60) {
  $window = Get-Process kauri-gui -ErrorAction SilentlyContinue | Where-Object MainWindowTitle -eq 'Kauri' | Select-Object -First 1
  if ($window) { break }
  Start-Sleep -Milliseconds 500
}
if (!$window) { Save-Screen 'failed'; throw "FAILED: the window didn't open" }
$null = $window.Handle # without this, PowerShell can't tell its exit code later
Save-Window 'jobs' (Wait-Part '*docs*')
$strange = $window.Modules | Where-Object { $_.ModuleName -match '^(Qt6|lib|qwindows)' -and $_.FileName -notlike "$folder\*" }
if ($strange) { Stop-Test "it uses $($strange.FileName)" }

Write-Host '== Memory when nothing happens'
Start-Sleep 10
$memory = (Get-CimInstance Win32_PerfFormattedData_PerfProc_Process -Filter "IDProcess=$($window.Id)").WorkingSetPrivate / 1MB
Write-Host ('{0:n1} MB' -f $memory)
if ($memory -gt 50) { Stop-Test 'that is more than 50 MB' }

Write-Host '== Use the kauri command as an administrator'
Push-Button 'Restore files*'
$null = Wait-Part 'Restore files from disk'
$restore = Wait-Part 'Restore' 'Button' # there is a backup to restore
Save-Window 'restore' $restore
Push-Button 'Restore'
$said = Wait-Part 'The files are in*'
Save-Window 'restored' $said
$restored = $said.Current.Name -replace '^The files are in (.*)\.$', '$1'
Get-ChildItem -LiteralPath $restored -Recurse | ForEach-Object { Write-Host "  $($_.FullName)" }
$file = Join-Path $restored 'file.txt'
if (!(Test-Path -LiteralPath $file) -or (Get-Content -LiteralPath $file) -ne 'keep me') { Stop-Test 'the file was not restored' }
# The window behind the message has a button with the same name.
$message = [Windows.Automation.TreeWalker]::ControlViewWalker.GetParent($said)
$close = $message.FindFirst('Descendants', (New-Object Windows.Automation.PropertyCondition(
      [Windows.Automation.AutomationElement]::NameProperty, 'Close')))
$close.GetCurrentPattern([Windows.Automation.InvokePattern]::Pattern).Invoke()
Push-Button 'Close'

Write-Host '== Close it'
$null = $window.CloseMainWindow()
if (!$window.WaitForExit(10000)) { Stop-Test "it doesn't close" }
if ($window.ExitCode -ne 0) { throw "FAILED: it stopped with exit code $($window.ExitCode)" }
Write-Host 'All good.'
