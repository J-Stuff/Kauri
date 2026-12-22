// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const shortTemp = "/tmp"

func serviceAddress(base string) string { return filepath.Join(base, "run", "s") }

func requireServiceRights(*testing.T) {}

func TestBackupsShowsWhatWasLeftOut(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a file that the service can't read")
	}
	c := startService(t)
	c.repository("disk")
	docs := filepath.Join(c.dir, "docs")
	if err := os.Mkdir(docs, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(docs, "good"), "x")
	write(t, filepath.Join(docs, "secret"), "x")
	c.must("", "job", "set", "docs", "--repo", "disk", "--source", "docs")
	c.must("", "backup", "docs")
	if out := c.must("", "backups", "disk"); strings.Contains(out, "left out") {
		t.Errorf("a complete backup is listed as:\n%s", out)
	}
	if err := os.Chmod(filepath.Join(docs, "secret"), 0); err != nil {
		t.Fatal(err)
	}
	c.must("", "backup", "docs")
	if out := c.must("", "backups", "disk"); strings.Count(out, "1 left out") != 1 {
		t.Errorf("a backup without one file is listed as:\n%s", out)
	}
}
