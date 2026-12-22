// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

const shortTemp = "" // the usual place

func serviceAddress(base string) string { return `\\.\pipe\` + filepath.Base(base) }

func requireServiceRights(t *testing.T) {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("not running as an administrator")
	}
}
