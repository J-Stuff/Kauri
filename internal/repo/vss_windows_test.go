// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/j-stuff/kauri/internal/repo"
)

// TestVSSBacksUpFileLockedByAnotherProgram needs administrator rights. Set
// KAURI_TEST_VSS=1 to run it.
func TestVSSBacksUpFileLockedByAnotherProgram(t *testing.T) {
	if os.Getenv("KAURI_TEST_VSS") == "" {
		t.Skip("KAURI_TEST_VSS is not set")
	}
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "s")
	locked := filepath.Join(src, "mail.pst")
	write(t, locked, []byte("open in another program"))
	name, err := syscall.UTF16PtrFromString(locked)
	if err != nil {
		t.Fatal(err)
	}
	// Share mode 0: nobody else can open the file until it is closed.
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(h)
	if data, err := os.ReadFile(locked); err == nil {
		t.Fatalf("the lock doesn't work: read %q", data)
	} else {
		t.Logf("reading the locked file: %v", err)
	}

	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)

	// Without a snapshot the file can't be backed up, and Kauri must say so.
	if live := backup(t, r, src); live.ProblemCount != 1 || live.Files != 0 {
		t.Errorf("live backup = %+v, want one problem and no files", live)
	}

	b, err := r.Backup(ctx, src, repo.BackupOptions{RequireSnapshot: true})
	if err != nil {
		t.Fatal(err)
	}
	if b.ProblemCount != 0 || b.Source != src {
		t.Fatalf("backup = %+v, want no problems and source %s", b, src)
	}
	dest := filepath.Join(t.TempDir(), "d")
	if err := r.Restore(ctx, b.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dest, "mail.pst"))
	if err != nil || string(got) != "open in another program" {
		t.Errorf("restored %q, %v", got, err)
	}
}
