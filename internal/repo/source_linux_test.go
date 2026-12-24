// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/j-stuff/kauri/internal/repo"
)

func TestFilesWithNamesThatAreNotUTF8AreLeftOutAndNamed(t *testing.T) {
	t.Parallel()
	for _, snapshot := range []bool{false, true} {
		live, snap := frozen(t)
		opt, from := repo.BackupOptions{}, live
		if snapshot {
			opt.Snapshot, from = snap, snap.Path
		}
		write(t, filepath.Join(from, "docs", "x\xfe"), []byte("1"))
		write(t, filepath.Join(from, "docs", "x\xff"), []byte("2"))
		write(t, filepath.Join(from, "docs", "y\xff", "a.txt"), []byte("3"))
		cfg, id := createRepo(t)
		r := openRepo(t, cfg, id)
		b, err := r.Backup(context.Background(), live, opt)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, p := range b.Problems {
			got = append(got, p.Path)
		}
		if want := []string{"docs/x\xfe", "docs/x\xff", "docs/y\xff"}; !slices.Equal(got, want) || b.ProblemCount != 3 {
			t.Errorf("snapshot %t: %d problems, with %q; want %q", snapshot, b.ProblemCount, got, want)
		}
		if got, want := restoredFiles(t, r, b.ID), []string{"a.txt", "docs/b.txt", "docs/disk/c.txt", "docs/disk/deep/d.txt"}; !slices.Equal(got, want) {
			t.Errorf("snapshot %t: backed up %q, want %q", snapshot, got, want)
		}
	}
}
