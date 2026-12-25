#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright The Kauri Authors
#
# usage: packaging/get-qt.sh FOLDER
#
# Downloads Qt for Windows, the compiler that it was made with and Qt's source
# code from the Qt project, and unpacks them in FOLDER. Run it in Git Bash. It
# prints the variables that Go needs to build Kauri's window with them.
#
# Qt 6.12 is the last version for Windows 10. For another one, take the files and the sum of the compiler (.sha256)
# from https://download.qt.io, and change packaging/QT-NOTICE.txt.
set -euo pipefail
mkdir -p "$1"
cd "$1"

get() { # FILE SHA256 URL
  curl --fail --silent --show-error --location --retry 5 --retry-all-errors --output "$1" "$3"
  echo "$2  $1" | sha256sum --check --strict - >&2
}
site=https://download.qt.io
repository=$site/online/qtsdkrepository/windows_x86/desktop
get qt.7z 3331d18efd754166872246e04e32e25809f748a487f04cf2ca3d7d37945e21ae \
  $repository/qt6_6121/qt6_6121_mingw/qt.qt6.6121.win64_mingw/6.12.1-0-202611180427qtbase-Windows-Windows_11_24H2-Mingw-Windows-Windows_11_24H2-X86_64.7z
get mingw.7z 23250e2bb68d8e9a54170975d0027a405175c7ed01b397ffe72e2e89bfe00ed3 \
  $repository/tools_mingw1510/qt.tools.win64_mingw1510/15.1.0-202610271023mingw1510.7z
get source.tar.xz cd837bb9fd631e20439a04eaa0c2f252f19ad92fdf5adf10229d0fbc2fab2d53 \
  $site/official_releases/qt/6.12/6.12.1/submodules/qtbase-everywhere-src-6.12.1.tar.xz

7z x -bso0 -oqt qt.7z
7z x -bso0 -omingw '-x!opt' mingw.7z
# Only what the notices need. Unpacking all of it takes minutes on Windows.
mkdir source
7z x -bso0 -so source.tar.xz | tar -xf - -C source --strip-components=1 --wildcards \
  '*/LICENSES/*' '*/qt_attribution.json' '*/src/*LICEN[CS]E*' '*/src/*license*.txt' '*/src/*COPYING*'

# These say where Qt was when it was made.
here=$(cygpath -m "$PWD")
sed -i "s|^prefix=.*|prefix=$here/qt|" qt/lib/pkgconfig/*.pc

# GitHub's Windows has pkg-config only as a program for Strawberry Perl. Git
# Bash would run it with its own Perl, which doesn't know paths such as C:\.
perl='C:\Strawberry\perl\bin'
printf '@"%s\perl.exe" -x "%s\pkg-config.bat" %%*\r\n' "$perl" "$perl" >pkg-config.cmd
PKG_CONFIG_PATH=$here/qt/lib/pkgconfig ./pkg-config.cmd --exists --print-errors Qt6Widgets >&2

cat <<EOF
CGO_ENABLED=1
CC=$here/mingw/bin/gcc.exe
CXX=$here/mingw/bin/g++.exe
PKG_CONFIG=$here/pkg-config.cmd
PKG_CONFIG_PATH=$here/qt/lib/pkgconfig
QT_FOLDER=$here
EOF
