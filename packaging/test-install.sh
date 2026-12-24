#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright The Kauri Authors
#
# usage: test-install.sh OLD NEW
#
# Installs one package, upgrades to another, uninstalls and installs again, and
# checks that settings, keys and backups survive all of it. Give it two .deb,
# .rpm or .msi files with different versions. Run it as root, or in Git Bash as
# an administrator, on a computer you can throw away.
set -euo pipefail

old=$(realpath "$1") new=$(realpath "$2")
kauri=/usr/bin/kauri state=/var/lib/kauri

case "$new" in
  *.deb)
    install() { dpkg -i "$1"; }
    remove() { dpkg -r kauri; }
    ;;
  *.rpm)
    # Fedora 45 and later refuse unsigned packages without --nosignature.
    install() { rpm -U --nosignature "$1"; }
    remove() { rpm -e kauri; }
    ;;
  *.msi)
    kauri="$(cygpath "$PROGRAMFILES")/Kauri/kauri.exe"
    state="$(cygpath --folder 35)/Kauri" # 35 is ProgramData
    # Git Bash must not turn /i into a path. With an option it doesn't know,
    # msiexec opens a window and waits for ever, so there is a time limit too.
    msi() { # a needed restart (3010) also counts as a failure
      MSYS_NO_PATHCONV=1 timeout 300 \
        msiexec "$1" "$(cygpath -w "$2")" /qn /norestart '/l*v' install.log || {
        echo "msiexec exited with $?"
        iconv -f UTF-16LE -t UTF-8 install.log | tail -n 100
        exit 1
      }
    }
    install() { msi /i "$1"; }
    remove() { msi /x "$new"; }
    ;;
esac

fail() { echo "FAILED: $*" >&2; exit 1; }

step() { echo; echo "== $*"; }

wait_until_ready() {
  for _ in $(seq 50); do
    if "$kauri" status; then return; fi
    sleep 0.2
  done
  fail "the service doesn't answer"
}

work=$(mktemp -d)
cd "$work"
mkdir docs target
echo "keep me" > docs/file.txt
target_files() { (cd target && find . -type f -exec sha256sum {} + | sort); }

step "Install"
install "$old"
wait_until_ready

step "Back up"
# Stops at the question about the key. The answers come next: every group in
# turn, because it asks again after a wrong one.
"$kauri" repo create disk --path target --kit kit.txt < /dev/null || true
grep -oE '([0-9A-Z]{4}-){7}[0-9A-Z]{4}' kit.txt | tr - '\n' > groups.txt
"$kauri" repo confirm disk < groups.txt
"$kauri" job set docs --repo disk --source docs
"$kauri" backup docs | tee backup.txt
if [[ "$new" = *.msi ]]; then
  grep -F "Read from a snapshot (vss)" backup.txt || fail "the backup didn't use a shadow copy"
fi
first=$("$kauri" backups disk | grep -oE '\b[0-9a-f]{32}\b' | head -n 1)

step "Upgrade"
old_version=$("$kauri" version)
install "$new"
wait_until_ready
"$kauri" version
[ "$("$kauri" version)" != "$old_version" ] || fail "the program wasn't replaced"
if [ -d /run/systemd/system ]; then
  exe=$(readlink "/proc/$(systemctl show --property MainPID --value kauri)/exe")
  [ "$exe" = "$kauri" ] || fail "the old version is still running: $exe"
fi
"$kauri" backup docs
"$kauri" restore disk "$first" restored
[ "$(cat restored/file.txt)" = "keep me" ] || fail "the restored file is different"

if [ -d /run/systemd/system ]; then
  step "People who aren't administrators"
  # ask USER REQUEST BODY, at the members' address
  ask() {
    runuser -u "$1" -- curl --silent --show-error --fail-with-body \
      --unix-socket /run/kauri-members/kauri.sock --data "$3" "http://kauri/v1/members/$2"
  }
  [ ! -e /run/kauri-members ] || fail "members have an address, but there is no group"
  groupadd --system kauri
  useradd --groups kauri kauri-member
  useradd kauri-outsider
  systemctl restart kauri
  wait_until_ready
  ask kauri-member overview '{}' | grep '"name":"docs"' || fail "a member can't see the jobs"
  if ask kauri-outsider overview '{}'; then fail "someone outside the group got in"; fi
  if runuser -u kauri-member -- ls /run/kauri; then fail "a member can get at the administrators' address"; fi
  ask kauri-member run '{"name":"docs"}'
  for _ in $(seq 100); do
    count=$("$kauri" backups disk | grep -cE '\b[0-9a-f]{32}\b')
    [ "$count" != 3 ] || break
    sleep 0.2
  done
  [ "$count" = 3 ] || fail "a member's request didn't make a backup"
elif [[ "$new" = *.msi ]]; then
  step "People who aren't administrators"
  pipes() { powershell -NoProfile -Command '[IO.Directory]::GetFiles("\\.\pipe\")'; }
  if pipes | grep kauri-members; then fail "members have a pipe, but there is no group"; fi
  MSYS_NO_PATHCONV=1 net localgroup "Kauri Operators" /add
  powershell -NoProfile -Command 'Restart-Service Kauri'
  wait_until_ready
  pipes | grep kauri-members || fail "members have no pipe"

  step "Someone who isn't an administrator can't stop the service"
  password="Aa1!$(openssl rand -hex 4)"
  export password
  MSYS_NO_PATHCONV=1 net user kauri-outsider "$password" /add
  as_outsider() { # runs PowerShell code
    local result=0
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
  make_pipe kauri-control || fail "this test can't make any pipe"
  powershell -NoProfile -Command 'Stop-Service Kauri'
  if make_pipe 'ProtectedPrefix\Administrators\kauri'; then fail "anyone can take the service's pipe"; fi
  powershell -NoProfile -Command 'Start-Service Kauri'
  wait_until_ready
  pid() { sc.exe queryex Kauri | grep -w PID; }
  before=$(pid)
  # Without the \r that PowerShell ends a line with: msiexec would open a window.
  product=$(powershell -NoProfile -Command '
    (Get-ItemProperty HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\* |
      Where-Object DisplayName -eq Kauri).PSChildName' | tr -d '\r')
  [[ "$product" =~ ^\{[0-9A-F-]{36}\}$ ]] || fail "this isn't a product code: $product"
  echo "The product code is $product"
  as_outsider "exit (Start-Process msiexec -ArgumentList '/fa $product /qn /norestart' -Wait -PassThru).ExitCode" ||
    echo "the repair exited with $?"
  [ "$(pid)" = "$before" ] || fail "a repair stopped the service"
fi

step "Uninstall"
backups=$("$kauri" backups disk | grep -cE '\b[0-9a-f]{32}\b')
before=$(target_files)
cp "$kauri" ./kauri-alone.exe
remove
[ ! -e "$kauri" ] || fail "$kauri is still there"
if [ -d /run/systemd/system ]; then
  ! systemctl is-active kauri || fail "the service is still running"
elif [[ "$new" = *.msi ]]; then
  ! sc.exe query Kauri || fail "the service is still there"
fi
[ "$before" = "$(target_files)" ] || fail "uninstalling changed the backups"
[ -s "$state/disk.secret" ] || fail "uninstalling deleted the recovery key"

step "Restore with only the recovery kit"
./kauri-alone.exe restore --kit kit.txt | grep "$first" || fail "the backup isn't listed"
./kauri-alone.exe restore --kit kit.txt "$first" from-kit
[ "$(cat from-kit/file.txt)" = "keep me" ] || fail "the restored file is different"
[ "$before" = "$(target_files)" ] || fail "restoring changed the backups"

step "Install again"
install "$new"
wait_until_ready
[ "$("$kauri" backups disk | grep -cE '\b[0-9a-f]{32}\b')" = "$backups" ] || fail "the backups aren't listed"

if [ -d /run/systemd/system ]; then
  step "Upgrade a service that was turned off"
  systemctl disable --now kauri
  if [[ "$new" = *.rpm ]]; then rpm -U --nosignature --replacepkgs "$new"; else install "$new"; fi
  ! systemctl is-enabled kauri || fail "the upgrade turned the service back on"
  ! systemctl is-active kauri || fail "the upgrade started the service"
fi

echo
echo "All good."
