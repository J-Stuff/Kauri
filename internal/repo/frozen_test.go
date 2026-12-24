// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/volume"
)

// frozen returns a folder, and a stand-in for its snapshot. The folder has
// changed since, and its "disk" is another file system.
func frozen(t *testing.T) (live string, snap *volume.Snapshot) {
	t.Helper()
	live = filepath.Join(t.TempDir(), "live")
	at := filepath.Join(t.TempDir(), "snapshot")
	write(t, filepath.Join(live, "a.txt"), []byte("new"))
	write(t, filepath.Join(live, "docs", "b.txt"), []byte("new"))
	write(t, filepath.Join(live, "docs", "disk", "c.txt"), []byte("other disk"))
	write(t, filepath.Join(live, "docs", "disk", "deep", "d.txt"), []byte("other disk"))
	write(t, filepath.Join(at, "a.txt"), []byte("old"))
	write(t, filepath.Join(at, "docs", "b.txt"), []byte("old"))
	if err := os.Mkdir(filepath.Join(at, "docs", "disk"), 0o700); err != nil {
		t.Fatal(err)
	}
	return live, &volume.Snapshot{
		Path: at,
		Live: func(rel string) string {
			if rel == "docs/disk" {
				return filepath.Join(live, "docs", "disk")
			}
			return ""
		},
		Check: func(context.Context) error { return nil },
	}
}

func TestBackupReadsFromTheSnapshot(t *testing.T) {
	t.Parallel()
	live, snap := frozen(t)
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	b, err := r.Backup(context.Background(), live, repo.BackupOptions{Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	if b.Source != live {
		t.Errorf("the backup is of %s, want %s", b.Source, live)
	}
	if want := []string{filepath.Join(live, "docs", "disk")}; !slices.Equal(b.Live, want) {
		t.Errorf("read live: %q, want %q", b.Live, want)
	}
	dest := filepath.Join(t.TempDir(), "d")
	if err := r.Restore(context.Background(), b.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"a.txt": "old", "docs/b.txt": "old", "docs/disk/c.txt": "other disk", "docs/disk/deep/d.txt": "other disk",
	} {
		if got, err := os.ReadFile(filepath.Join(dest, name)); err != nil || string(got) != want {
			t.Errorf("%s holds %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestSnapshotThatCannotBeTrustedIsNotABackup(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		opt  repo.BackupOptions
		full bool
		ok   bool
	}{
		{name: "ran out of space", full: true},
		{name: "doesn't have a folder", opt: repo.BackupOptions{RequireSnapshot: true}},
		{name: "doesn't have an excluded folder", opt: repo.BackupOptions{RequireSnapshot: true, Exclude: []string{"/docs/disk"}}, ok: true},
	} {
		live, snap := frozen(t)
		cfg, id := createRepo(t)
		r := openRepo(t, cfg, id)
		if c.full {
			snap.Check = func(context.Context) error { return errors.New("no space") }
		}
		c.opt.Snapshot = snap
		_, err := r.Backup(context.Background(), live, c.opt)
		if c.ok {
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		if !errors.Is(err, repo.ErrSnapshotFailed) {
			t.Errorf("%s: err = %v, want ErrSnapshotFailed", c.name, err)
		}
		if list, err := r.Backups(context.Background()); err != nil || len(list) > 0 {
			t.Errorf("%s: backups = %v, %v; want none", c.name, list, err)
		}
	}
}

// A disk can drop out after the snapshot was made. Its folder must not look empty.
func TestLiveFolderThatIsGoneIsReported(t *testing.T) {
	t.Parallel()
	live, snap := frozen(t)
	if err := os.RemoveAll(filepath.Join(live, "docs", "disk")); err != nil {
		t.Fatal(err)
	}
	cfg, id := createRepo(t)
	b, err := openRepo(t, cfg, id).Backup(context.Background(), live, repo.BackupOptions{Snapshot: snap})
	if err != nil {
		t.Fatal(err)
	}
	if b.ProblemCount != 1 || len(b.Problems) != 1 || !strings.Contains(b.Problems[0].Path, "disk") {
		t.Errorf("problems = %+v, want one about the disk", b.Problems)
	}
}

// Another folder's backup can see its own snapshot. It would hold everything twice.
func TestSnapshotFoldersAreNotBackedUp(t *testing.T) {
	t.Parallel()
	src := sourceTree(t)
	write(t, filepath.Join(src, "sub", volume.Prefix+"1", "a.txt"), []byte("again"))
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	for _, exclude := range [][]string{nil, {"*.tmp"}, {"*.tmp", "!*"}} {
		b, err := r.Backup(context.Background(), src, repo.BackupOptions{Exclude: exclude})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range restoredFiles(t, r, b.ID) {
			if strings.Contains(f, volume.Prefix) {
				t.Errorf("exclude %q: %s was backed up", exclude, f)
			}
		}
	}
}
