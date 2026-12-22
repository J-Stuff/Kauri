#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright The Kauri Authors
#
# dpkg calls this with "configure" and the version it replaces, if any. rpm calls
# it with how many versions are now installed.
set -e

first=no
case "$1" in
  configure) if [ -z "$2" ]; then first=yes; fi ;;
  1) first=yes ;;
esac

command -v systemctl > /dev/null || exit 0
if [ "$first" = yes ]; then systemctl enable kauri.service; fi
[ -d /run/systemd/system ] || exit 0 # a container or an image being built
systemctl daemon-reload
if [ "$first" = yes ]; then
  systemctl start kauri.service
else
  systemctl try-restart kauri.service # leaves it off if someone turned it off
fi
