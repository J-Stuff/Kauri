// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package volume

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests need administrator rights. Set KAURI_TEST_VSS=1 to run them.
func needVSS(t *testing.T) {
	t.Helper()
	if os.Getenv("KAURI_TEST_VSS") == "" {
		t.Skip("KAURI_TEST_VSS is not set")
	}
}

// take makes a shadow copy of a folder and returns its ID.
func take(t *testing.T, dir, folder string) (*Snapshot, string) {
	t.Helper()
	snap, err := TakeSnapshot(context.Background(), dir, folder)
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("records = %q, %v; want one", files, err)
	}
	var r record
	if data, err := os.ReadFile(files[0]); err != nil {
		t.Fatal(err)
	} else if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	if !listed(t, r.Target) {
		t.Fatalf("Windows doesn't list the shadow copy %s", r.Target)
	}
	return snap, r.Target
}

// listed asks Windows' own tool, not the code under test.
func listed(t *testing.T, id string) bool {
	t.Helper()
	out, err := exec.Command("vssadmin", "list", "shadows").CombinedOutput()
	t.Logf("vssadmin: %v, %d bytes", err, len(out)) // it fails if there are none
	return strings.Contains(strings.ToLower(string(out)), strings.ToLower(id))
}

func TestVSSCopyIsUsedAndRemoved(t *testing.T) {
	needVSS(t)
	ctx := context.Background()
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(folder, "f")
	if err := os.WriteFile(file, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "snapshots")
	snap, id := take(t, dir, folder)
	if err := os.WriteFile(file, []byte("after"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(snap.Path, "f")); err != nil || string(got) != "before" {
		t.Errorf("the shadow copy has %q, %v", got, err)
	}
	if err := snap.Check(ctx); err != nil {
		t.Errorf("Check: %v", err)
	}
	if err := snap.Release(); err != nil || listed(t, id) {
		t.Errorf("Release: %v; still there: %v", err, listed(t, id))
	}
	if err := snap.Check(ctx); err == nil {
		t.Error("Check doesn't notice that the shadow copy is gone")
	}

	// A service that was killed leaves its shadow copy behind.
	_, id = take(t, dir, folder)
	if err := CleanSnapshots(ctx, dir); err != nil || listed(t, id) {
		t.Errorf("CleanSnapshots: %v; still there: %v", err, listed(t, id))
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
		t.Errorf("records left: %v, %v", left, err)
	}
}

// Windows can't copy a folder on another computer, and a job should get that
// answer before it tries.
func TestVSSOfANetworkFolder(t *testing.T) {
	needVSS(t)
	folder := t.TempDir()
	// Not localhost: Windows has one login for each server name, and the tests of
	// internal/smb log in there as someone else at the same time.
	share := `\\127.0.0.1\` + folder[:1] + `$` + folder[2:]
	if _, err := os.Stat(share); err != nil {
		t.Fatal(err)
	}
	if _, err := TakeSnapshot(context.Background(), t.TempDir(), share); !errors.Is(err, ErrNoSnapshots) {
		t.Errorf("a snapshot of %s gives %v, want ErrNoSnapshots", share, err)
	}
}
