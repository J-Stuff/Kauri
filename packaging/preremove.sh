#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright The Kauri Authors
#
# dpkg calls this with "remove" or "upgrade". rpm calls it with how many
# versions will be left.
#
# There is no script for after removal: with one, dpkg would treat installing
# Kauri again as an upgrade, and the service would stay off.
set -e

case "$1" in
  remove | 0) ;;
  *) exit 0 ;;
esac

if [ -d /run/systemd/system ]; then
  systemctl disable --now kauri.service
fi
echo "Your backups are untouched. Kauri's settings and recovery keys are still in"
echo "/var/lib/kauri. Delete that folder only if you have saved your recovery kits."
