// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/j-stuff/kauri/internal/repo"
)

// restoredFiles restores a backup and lists the files in it.
func restoredFiles(t *testing.T, r *repo.Repo, id string) []string {
	t.Helper()
	dest := filepath.Join(t.TempDir(), "restored")
	if err := r.Restore(context.Background(), id, dest, repo.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	var files []string
	for p, e := range readTree(t, dest) {
		if e.mode.IsRegular() {
			files = append(files, filepath.ToSlash(p))
		}
	}
	slices.Sort(files)
	return files
}

func TestExcludeLeavesOutOnlyWhatItNames(t *testing.T) {
	t.Parallel()
	const cacheTag = "Signature: 8a477f597d28d172789f06886806bc55"
	excluded := map[string]string{
		"a.tmp":                   "",
		"sub/b.tmp":               "",
		"cache/c.txt":             "",
		"node_modules/x/y.js":     "",
		"sub/node_modules/z.json": "",
	}
	kept := map[string]string{
		"keep.txt":       "",
		"sub/cache/d":    "", // /cache is only the one at the top
		"sub/keep.tmp":   "", // !keep.tmp
		"sub/tmp.a":      "",
		".kopiaignore":   "keep.txt", // someone else's rules don't count
		"t/CACHEDIR.TAG": cacheTag,
		"t/tagged.txt":   "",
	}
	src := t.TempDir()
	all := maps.Clone(kept)
	maps.Copy(all, excluded)
	for name, content := range all {
		write(t, filepath.Join(src, filepath.FromSlash(name)), []byte(content))
	}
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)

	// Without excludes before and after: the files must come back.
	for _, step := range []struct {
		exclude []string
		want    map[string]string
	}{
		{nil, all},
		{[]string{"*.tmp", "!keep.tmp", "/cache", "node_modules/"}, kept},
		{nil, all},
	} {
		b, err := r.Backup(context.Background(), src, repo.BackupOptions{Exclude: step.exclude})
		if err != nil {
			t.Fatalf("Backup without %q: %v", step.exclude, err)
		}
		want := slices.Sorted(maps.Keys(step.want))
		if got := restoredFiles(t, r, b.ID); !slices.Equal(got, want) {
			t.Errorf("without %q the backup has\n%q, want\n%q", step.exclude, got, want)
		}
		if b.Files != len(want) || b.ProblemCount != 0 {
			t.Errorf("without %q: %d files and %d problems, want %d and 0", step.exclude, b.Files, b.ProblemCount, len(want))
		}
	}
}

func TestCheckExclude(t *testing.T) {
	t.Parallel()
	for _, p := range []string{"*.tmp", "!keep.tmp", "/cache", "node_modules/", "a/**/b", "[ab].txt", "with space.txt"} {
		if err := repo.CheckExclude([]string{p}); err != nil {
			t.Errorf("CheckExclude(%q) = %v", p, err)
		}
	}
	for _, list := range [][]string{
		{"/cache/*", "!/cache/keep.txt"},
		{"*", "!*/", "!/a/b.txt"},
		{"*", "!/a/", "!/a/b.txt"},
		{"!/a/b.txt"},
		{"/a/*", "!/a/*/c.txt"},
	} {
		if err := repo.CheckExclude(list); err != nil {
			t.Errorf("CheckExclude(%q) = %v", list, err)
		}
	}
	// A folder that is left out isn't even opened, so nothing in it can be kept.
	for _, list := range [][]string{
		{"cache/", "!cache/keep.txt"},
		{"!/cache/keep.txt", "/cache"},
		{"*", "!/a/b.txt"},
		{"/a/b", "!/a/b/c/*.txt"},
	} {
		if err := repo.CheckExclude(list); err == nil {
			t.Errorf("CheckExclude(%q) allowed it", list)
		}
	}
	bad := []string{"", "  ", "!", "/", "[ab", "./cache", "a/../b", "..", "a//b", "//a", "cache//", "!./a"}
	if runtime.GOOS == "windows" {
		bad = append(bad, `AppData\Local\Temp`) // \ doesn't separate folders here
	}
	for _, p := range bad {
		if err := repo.CheckExclude([]string{"*.tmp", p}); err == nil {
			t.Errorf("CheckExclude(%q) allowed it", p)
		}
		cfg, id := createRepo(t)
		if _, err := openRepo(t, cfg, id).Backup(context.Background(), t.TempDir(), repo.BackupOptions{Exclude: []string{p}}); err == nil {
			t.Errorf("Backup without %q worked", p)
		}
	}
}
