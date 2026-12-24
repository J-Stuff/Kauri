// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/volume"
)

// KAURI_TEST_SNAPSHOTS lists disks to test with, such as btrfs=/mnt/a:lvm=/mnt/b.
// A folder called "nested" on one of them must be another file system or
// subvolume. The test needs root.
func TestRealSnapshots(t *testing.T) {
	disks := filepath.SplitList(os.Getenv("KAURI_TEST_SNAPSHOTS"))
	if len(disks) == 0 {
		t.Skip("KAURI_TEST_SNAPSHOTS is not set")
	}
	if os.Geteuid() != 0 {
		t.Skip("only root can make snapshots")
	}
	for _, disk := range disks {
		kind, folder, _ := strings.Cut(disk, "=")
		t.Run(disk, func(t *testing.T) {
			testRealSnapshot(t, kind, folder)
		})
	}
}

func testRealSnapshot(t *testing.T, kind, disk string) {
	ctx := context.Background()
	state := t.TempDir()
	a := newAgent(t, state)
	addRepository(t, a, "repo")
	journal := filepath.Join(state, "snapshots")

	// A folder in the disk, because the snapshot is of the whole disk. The nested
	// one can't be moved into it, so back up the whole disk where there is one.
	source := filepath.Join(disk, "docs")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	changing := filepath.Join(source, "f")
	writeFile(t, changing, "before")
	nested := filepath.Join(disk, "nested")
	_, err := os.Stat(nested)
	hasNested := err == nil
	if hasNested {
		writeFile(t, filepath.Join(nested, "g"), "nested")
		source = disk
	}

	// The programs that use the disk change it while the backup runs.
	var last *volume.Snapshot
	a.takeSnapshot = func(ctx context.Context, folder string) (*volume.Snapshot, error) {
		snap, err := volume.TakeSnapshot(ctx, journal, folder)
		if err == nil {
			writeFile(t, changing, "after")
			writeFile(t, filepath.Join(disk, "docs", "new"), "after")
		}
		last = snap
		return snap, err
	}
	if err := a.SetJob(Job{Name: "j", Repository: "repo", Sources: []string{source}}); err != nil {
		t.Fatal(err)
	}
	run, err := a.RunJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	res := run.Results[0]
	if res.Snapshot != kind || res.Warning != "" || res.ProblemCount != 0 {
		t.Fatalf("result = %+v; want a good backup from a snapshot of kind %s", res, kind)
	}
	var live []string
	if hasNested {
		live = []string{nested}
	}
	if !slices.Equal(res.Live, live) {
		t.Errorf("read live: %q, want %q", res.Live, live)
	}

	dest := filepath.Join(t.TempDir(), "d")
	if err := a.Restore(ctx, "repo", res.BackupID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	docs := dest
	if hasNested {
		docs = filepath.Join(dest, "docs")
		if got, err := os.ReadFile(filepath.Join(dest, "nested", "g")); err != nil || string(got) != "nested" {
			t.Errorf("the nested folder has %q, %v", got, err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(docs, "f")); err != nil || string(got) != "before" {
		t.Errorf("restored %q, %v; want what the file had when the snapshot was made", got, err)
	}
	if _, err := os.Stat(filepath.Join(docs, "new")); err == nil {
		t.Error("the backup has a file that is newer than the snapshot")
	}
	if err := last.Check(ctx); kind == "lvm" && err == nil {
		t.Error("the snapshot is still there after the backup")
	}
	checkNoSnapshots(t, journal, disk)

	// A service that was killed leaves its snapshot behind.
	snap, err := volume.TakeSnapshot(ctx, journal, source)
	if err != nil {
		t.Fatal(err)
	}
	if kind == "btrfs" {
		// Whoever may write to the disk can put a link in the snapshot's place.
		if err := os.Rename(snap.Path, snap.Path+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(nested, snap.Path); err != nil {
			t.Fatal(err)
		}
		if err := volume.CleanSnapshots(ctx, journal); err == nil {
			t.Error("a link was taken for a snapshot")
		}
		if got, err := os.ReadFile(filepath.Join(nested, "g")); err != nil || string(got) != "nested" {
			t.Fatalf("the subvolume that the link leads to has %q, %v", got, err)
		}
		if err := os.Remove(snap.Path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(snap.Path+".moved", snap.Path); err != nil {
			t.Fatal(err)
		}
	}
	if left := listSnapshots(t, journal, disk); len(left) == 0 {
		t.Fatal("a snapshot in use isn't found, so the check above proves nothing")
	}
	if err := volume.CleanSnapshots(ctx, journal); err != nil {
		t.Fatal(err)
	}
	checkNoSnapshots(t, journal, disk)
	if got, err := os.ReadFile(changing); err != nil || string(got) != "after" {
		t.Errorf("after the clean-up the real file has %q, %v", got, err)
	}
}

func checkNoSnapshots(t *testing.T, journal, disk string) {
	t.Helper()
	if left := listSnapshots(t, journal, disk); len(left) > 0 {
		t.Errorf("snapshots left behind: %q", left)
	}
	if left, err := os.ReadDir(journal); err != nil || len(left) > 0 {
		t.Errorf("the list of snapshots still has %v, %v", left, err)
	}
}

// listSnapshots asks the system itself, not the code under test.
func listSnapshots(t *testing.T, journal, disk string) []string {
	t.Helper()
	var found []string
	for _, args := range [][]string{
		{"btrfs", "subvolume", "list", disk}, // fails on other file systems
		{"zfs", "list", "-H", "-t", "snapshot", "-o", "name"},
		{"lvs", "--noheadings", "-o", "lv_name"},
		{"findmnt", "--noheadings", "--list", "-o", "TARGET"},
	} {
		out, _ := exec.Command(args[0], args[1:]...).Output()
		for _, field := range strings.Fields(string(out)) {
			if strings.Contains(field, volume.Prefix[1:]) {
				found = append(found, field)
			}
		}
	}
	return found
}
