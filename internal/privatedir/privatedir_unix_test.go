// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

package privatedir

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMake(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "a", "b")
	for range 2 { // the second time, it already exists
		if err := Make(dir); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(dir)
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("got %v, %v, want a folder with mode 0700", info, err)
		}
	}

	open := filepath.Join(base, "open")
	link := filepath.Join(base, "link")
	file := filepath.Join(base, "file")
	for _, err := range []error{
		os.Mkdir(open, 0o700), os.Chmod(open, 0o750),
		os.Symlink(dir, link),
		os.WriteFile(file, nil, 0o600),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{open, link, file} {
		if err := Make(bad); err == nil {
			t.Errorf("Make(%s) succeeded", bad)
		}
	}
	if os.Geteuid() != 0 {
		if err := Make("/etc"); err == nil {
			t.Error("a folder that belongs to someone else was accepted")
		}
	}
}

func checkPrivateFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("got %v, %v, want a file with mode 0600", info, err)
	}
}
