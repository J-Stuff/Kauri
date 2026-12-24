#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright The Kauri Authors
#
# usage: test-users.sh prepare MSI, then with pipe, repair-stopped, repair, show
#
# Checks that someone who isn't an administrator can't stop the Windows service
# or take its place. Run it in Git Bash as an administrator, on a computer you can
# throw away.
set -euo pipefail

kauri="$(cygpath "$PROGRAMFILES")/Kauri/kauri.exe"
work="$(cygpath "$PUBLIC")/kauri-test"

fail() { echo "FAILED: $*" >&2; exit 1; }

as_outsider() { # runs PowerShell code
  local result=0
  password=$(cat "$HOME/outsider") \
    code=$(printf %s "$1" | iconv -t UTF-16LE | base64 -w 0) timeout 120 powershell -NoProfile -Command '
    $secret = ConvertTo-SecureString $env:password -AsPlainText -Force
    $who = New-Object Management.Automation.PSCredential("kauri-outsider", $secret)
    $p = Start-Process powershell -Credential $who -WorkingDirectory C:\ -Wait -PassThru `
      -ArgumentList "-NoProfile", "-EncodedCommand", $env:code
    exit $p.ExitCode' || result=$?
  [ "$result" != 124 ] || fail "still not done after two minutes: $1"
  return "$result"
}

make_pipe() {
  as_outsider "\$ErrorActionPreference = 'Stop'; (New-Object IO.Pipes.NamedPipeServerStream('$1')).Dispose()"
}

wait_until_ready() {
  for _ in $(seq 50); do
    if "$kauri" status; then return; fi
    sleep 0.2
  done
  fail "the service doesn't answer"
}

service() { powershell -NoProfile -Command "$1-Service Kauri"; }
pid() { sc.exe queryex Kauri | grep -w PID; }

repair() { # LOG
  local product
  # Without the \r that PowerShell ends a line with.
  product=$(powershell -NoProfile -Command '
    (Get-ItemProperty HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\* |
      Where-Object DisplayName -eq Kauri).PSChildName' | tr -d '\r')
  [[ "$product" =~ ^\{[0-9A-F-]{36}\}$ ]] || fail "this isn't a product code: $product"
  echo "The product code is $product"
  as_outsider "exit (Start-Process msiexec -Wait -PassThru -ArgumentList \
    '/fa $product /qn /norestart /l*v $(cygpath -w "$work/$1")').ExitCode" ||
    echo "the repair exited with $?"
}

case "$1" in
  prepare)
    MSYS_NO_PATHCONV=1 timeout 300 msiexec /i "$(cygpath -w "$(realpath "$2")")" /qn /norestart
    wait_until_ready
    password="Aa1!$(openssl rand -hex 4)"
    printf %s "$password" > "$HOME/outsider"
    MSYS_NO_PATHCONV=1 net user kauri-outsider "$password" /add
    mkdir "$work"
    MSYS_NO_PATHCONV=1 icacls "$(cygpath -w "$work")" /grant '*S-1-5-32-545:(OI)(CI)M'
    ;;
  pipe)
    make_pipe kauri-control || fail "this test can't make any pipe"
    service Stop
    if make_pipe 'ProtectedPrefix\Administrators\kauri'; then fail "anyone can take the service's pipe"; fi
    ;;
  repair-stopped)
    service Stop
    repair stopped.log
    ;;
  repair)
    service Start
    wait_until_ready
    before=$(pid)
    repair running.log
    [ "$(pid)" = "$before" ] || fail "a repair stopped the service"
    ;;
  show)
    for log in "$work"/*.log; do
      echo "== $log"
      iconv -f UTF-16LE -t UTF-8 "$log" | grep -iE 'restart|reboot|in use|REINSTALL|Return value 3|error|StopServices|StartServices' | tail -n 80 || true
    done
    powershell -NoProfile -Command '
      Get-WinEvent -MaxEvents 60 -ErrorAction SilentlyContinue -FilterHashtable @{
        LogName = "Application", "System"; StartTime = (Get-Date).AddMinutes(-15)
        ProviderName = "MsiInstaller", "Microsoft-Windows-RestartManager", "User32", "Service Control Manager" } |
        Sort-Object TimeCreated | Format-Table TimeCreated, Id, Message -Wrap | Out-String -Width 200'
    ;;
  *) fail "no such part: $1" ;;
esac
