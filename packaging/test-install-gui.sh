#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright The Kauri Authors
#
# usage: test-install-gui.sh FOLDER
#
# Installs the kauri and kauri-gui packages in FOLDER with what they need from the
# system's own repositories, and checks that the window starts. Run it as root, on
# a computer or in a container you can throw away.
set -euo pipefail
cd "$1"

if command -v apt-get > /dev/null; then
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -q
  apt-get install -qy ./kauri_*_amd64.deb ./kauri-gui_*_amd64.deb desktop-file-utils libxml2-utils
else
  dnf install -qy ./kauri-[0-9]*.x86_64.rpm ./kauri-gui-*.x86_64.rpm desktop-file-utils libxml2 util-linux
fi

desktop-file-validate /usr/share/applications/kauri-gui.desktop
xmllint --nonet --noout /usr/share/polkit-1/actions/io.github.j-stuff.kauri.policy

# A window that is still there after a while didn't fail to start.
start() { runuser -u nobody -- env HOME=/tmp QT_QPA_PLATFORM=offscreen timeout 5 kauri-gui; }
code=0
start || code=$?
[ "$code" = 124 ] || { echo "FAILED: the window stopped with exit code $code" >&2; exit 1; }

# It must not run as root, whoever starts it.
said=$(QT_QPA_PLATFORM=offscreen timeout 5 kauri-gui 2>&1) || true
grep "doesn't run as root" <<< "$said" || { echo "FAILED: the window runs as root" >&2; exit 1; }
echo "All good."
