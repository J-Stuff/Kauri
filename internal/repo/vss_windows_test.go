// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/j-stuff/kauri/internal/repo"
	"golang.org/x/sys/windows"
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
	f, err := os.Open(locked)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, math.MaxUint32, math.MaxUint32, &windows.Overlapped{})
	if err != nil {
		t.Fatal(err)
	}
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

// Windows can't make a snapshot of a folder on another computer, and a job
// should get that answer before it tries.
func TestVSSOfANetworkFolder(t *testing.T) {
	if os.Getenv("KAURI_TEST_VSS") == "" {
		t.Skip("KAURI_TEST_VSS is not set")
	}
	src := filepath.Join(t.TempDir(), "s")
	write(t, filepath.Join(src, "f.txt"), []byte("x"))
	share := `\\localhost\` + src[:1] + `$` + src[2:]
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	_, err := r.Backup(context.Background(), share, repo.BackupOptions{RequireSnapshot: true})
	if !errors.Is(err, repo.ErrSnapshotUnsupported) {
		t.Errorf("a snapshot of %s gives %v", share, err)
	}
	if b := backup(t, r, share); b.Files != 1 {
		t.Errorf("without a snapshot: %+v", b)
	}
}
