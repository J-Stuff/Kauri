#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Copyright The Kauri Authors
#
# usage: packaging/build-gui.sh VERSION
#
# Puts packages of Kauri's window for this kind of processor in dist/, and a list
# of the Go modules in it. VERSION is like 0.1.0 or 0.1.0-beta.1. Needs
# go-licenses, cyclonedx-gomod, nfpm, a C++ compiler and Qt 6.4 or later. The
# packages work on systems whose glibc and Qt aren't older than those here, so
# build them on the oldest one: Debian 12.
set -euo pipefail
cd "$(dirname "$0")/.."

export VERSION=$1
GOARCH=$(go env GOARCH) BUILD=$(mktemp -d)
# How nfpm writes the version in a package: 0.1.0-beta.1 becomes 0.1.0~beta.1.
PACKAGE_VERSION=${VERSION/-/"~"}
export GOARCH BUILD PACKAGE_VERSION
export CGO_ENABLED=1 GOFLAGS="${GOFLAGS:-} -tags=qt"
mkdir -p dist

go build -trimpath -ldflags="-s -w" -o "$BUILD/kauri-gui" ./cmd/kauri-gui

# As in build.sh. Qt isn't a Go module, so it isn't listed.
cyclonedx-gomod bin -json -std -version "v$VERSION" \
  -output "dist/kauri-gui_${VERSION}_linux_$GOARCH.cdx.json" "$BUILD/kauri-gui"

# As in build.sh. Qt itself isn't in the packages: it comes with the system.
GOROOT=$(go env GOROOT) go-licenses save ./cmd/kauri-gui \
  --ignore github.com/j-stuff/kauri --save_path "$BUILD/licenses/third-party" 2> "$BUILD/go-licenses.log" ||
  { cat "$BUILD/go-licenses.log"; exit 1; }
cp LICENSE "$BUILD/licenses/"
cp "$BUILD/licenses/third-party/golang.org/x/sys/LICENSE" "$BUILD/licenses/GO-LICENSE"

nfpm package --config packaging/nfpm-gui.yaml --packager deb --target dist/
nfpm package --config packaging/nfpm-gui.yaml --packager rpm --target dist/
