#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright The Kauri Authors
#
# usage: packaging/build.sh VERSION linux|windows ARCH
#
# Puts installers and a list of the Go modules in the program in dist/. VERSION is
# like 0.1.0 or 0.1.0-beta.1. Needs go-licenses, cyclonedx-gomod, and nfpm for
# Linux or WiX 5 for Windows, which only runs there. For Windows, first put the
# window in window/ with build-gui-windows.sh.
set -euo pipefail
cd "$(dirname "$0")/.."

goos=$2
export VERSION=$1 GOARCH=$3
BUILD=$(mktemp -d)
export BUILD
mkdir -p dist

exe=kauri
if [ "$goos" = windows ]; then exe=kauri.exe; fi
CGO_ENABLED=0 GOOS=$goos go build -trimpath -ldflags="-s -w -X main.packageVersion=$VERSION" -o "$BUILD/$exe" ./cmd/kauri

# Read from the program itself, so it lists what is really in there.
cyclonedx-gomod bin -json -std -version "v$VERSION" \
  -output "dist/kauri_${VERSION}_${goos}_$GOARCH.cdx.json" "$BUILD/$exe"

# Their licenses ask for a copy of the notices with every program that has the
# code in it. go-licenses uses GOROOT to recognize the standard library.
GOROOT=$(go env GOROOT) GOOS=$goos go-licenses save ./cmd/kauri \
  --ignore github.com/j-stuff/kauri --save_path "$BUILD/licenses/third-party" 2> "$BUILD/go-licenses.log" ||
  { cat "$BUILD/go-licenses.log"; exit 1; }
cp LICENSE "$BUILD/licenses/"
# The standard library has the same license, word for word, as x/sys.
cp "$BUILD/licenses/third-party/golang.org/x/sys/LICENSE" "$BUILD/licenses/GO-LICENSE"

if [ "$goos" = linux ]; then
  nfpm package --config packaging/nfpm.yaml --packager deb --target dist/
  nfpm package --config packaging/nfpm.yaml --packager rpm --target dist/
else
  # An MSI version is only numbers, so 0.1.0-beta.1 becomes 0.1.0. Betas can
  # still replace each other.
  wix build packaging/kauri.wxs -arch x64 -define "Version=${VERSION%%-*}" \
    -bindpath "build=$(cygpath -w "$BUILD")" -bindpath "window=$(cygpath -w "$PWD/window")" \
    -bindpath "packaging=$(cygpath -w "$PWD/packaging")" -pdbtype none -out "dist/kauri_${VERSION}_$GOARCH.msi"
fi
