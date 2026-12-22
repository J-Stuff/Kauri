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
    install() { rpm -U "$1"; }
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
"$kauri" backup docs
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

step "Uninstall"
before=$(target_files)
remove
[ ! -e "$kauri" ] || fail "$kauri is still there"
if [ -d /run/systemd/system ]; then
  ! systemctl is-active kauri || fail "the service is still running"
elif [[ "$new" = *.msi ]]; then
  ! sc.exe query Kauri || fail "the service is still there"
fi
[ "$before" = "$(target_files)" ] || fail "uninstalling changed the backups"
[ -s "$state/disk.secret" ] || fail "uninstalling deleted the recovery key"

step "Install again"
install "$new"
wait_until_ready
[ "$("$kauri" backups disk | grep -cE '\b[0-9a-f]{32}\b')" = 2 ] || fail "the backups aren't listed"

if [ -d /run/systemd/system ]; then
  step "Upgrade a service that was turned off"
  systemctl disable --now kauri
  if [[ "$new" = *.rpm ]]; then rpm -U --replacepkgs "$new"; else install "$new"; fi
  ! systemctl is-enabled kauri || fail "the upgrade turned the service back on"
  ! systemctl is-active kauri || fail "the upgrade started the service"
fi

echo
echo "All good."
