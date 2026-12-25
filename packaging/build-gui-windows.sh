#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright The Kauri Authors
#
# usage: packaging/build-gui-windows.sh VERSION
#
# Puts Kauri's window for Windows in window/, where build.sh takes it from, with
# the parts of Qt that it needs. Puts a list of the Go modules in it in dist/.
# VERSION is like 0.1.0 or 0.1.0-beta.1. Run it in Git Bash with the variables that
# get-qt.sh printed. Needs go-licenses and cyclonedx-gomod.
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION=$1
qt=$(cygpath "$QT_FOLDER")
BUILD=$(mktemp -d)
export GOFLAGS="${GOFLAGS:-} -tags=qt"
mkdir -p dist window/platforms window/licenses/qt/source

# Go puts a .syso file that is next to the code in the program: the icon, and what
# Windows shows about the program.
numbers=${VERSION%%-*}
cat > "$BUILD/kauri-gui.rc" <<EOF
IDI_ICON1 ICON "$(cygpath -m "$PWD")/packaging/kauri-gui.ico"
1 24 "$(cygpath -m "$PWD")/packaging/kauri-gui.manifest"
1 VERSIONINFO
FILEVERSION ${numbers//./,},0
PRODUCTVERSION ${numbers//./,},0
BEGIN
  BLOCK "StringFileInfo"
  BEGIN
    BLOCK "040904B0"
    BEGIN
      VALUE "CompanyName", "The Kauri Authors"
      VALUE "FileDescription", "Kauri"
      VALUE "FileVersion", "$VERSION"
      VALUE "ProductName", "Kauri"
      VALUE "ProductVersion", "$VERSION"
      VALUE "LegalCopyright", "Copyright The Kauri Authors. AGPL-3.0-or-later."
    END
  END
  BLOCK "VarFileInfo"
  BEGIN
    VALUE "Translation", 0x409, 1200
  END
END
EOF
trap 'rm -f cmd/kauri-gui/kauri-gui_windows_amd64.syso' EXIT
PATH="$qt/mingw/bin:$PATH" windres "$(cygpath -m "$BUILD/kauri-gui.rc")" \
  cmd/kauri-gui/kauri-gui_windows_amd64.syso
go build -trimpath -ldflags="-s -w -H=windowsgui" -o window/kauri-gui.exe ./cmd/kauri-gui

# As they are: see QT-NOTICE.txt.
cp "$qt"/qt/bin/Qt6{Core,Gui,Widgets}.dll window/
cp "$qt/qt/plugins/platforms/qwindows.dll" window/platforms/
cp "$qt"/mingw/bin/{libgcc_s_seh-1,libstdc++-6,libwinpthread-1}.dll window/

# As in build.sh. Qt isn't a Go module, so it isn't listed.
cyclonedx-gomod bin -json -std -version "v$VERSION" \
  -output "dist/kauri-gui_${VERSION}_windows_amd64.cdx.json" window/kauri-gui.exe
GOROOT=$(go env GOROOT) go-licenses save ./cmd/kauri-gui \
  --ignore github.com/j-stuff/kauri --save_path "$BUILD/licenses" 2> "$BUILD/go-licenses.log" ||
  { cat "$BUILD/go-licenses.log"; exit 1; }
cp -R "$BUILD/licenses" window/licenses/third-party

cp packaging/QT-NOTICE.txt window/licenses/qt/
cp -R "$qt/source/LICENSES" "$qt/mingw/licenses/gcc" "$qt/mingw/licenses/winpthreads" window/licenses/qt/
cp -R "$qt/source/src" window/licenses/qt/source/
