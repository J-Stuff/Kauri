// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/recoverykey"
	"github.com/j-stuff/kauri/internal/repo"
)

var testKey = newKey()

func newKey() recoverykey.Key {
	k, err := recoverykey.Generate()
	if err != nil {
		panic(err)
	}
	return k
}

func newConfig(t *testing.T) repo.Config {
	t.Helper()
	return repo.Config{Path: t.TempDir(), StateDir: t.TempDir()}
}

func createRepo(t *testing.T) (repo.Config, string) {
	t.Helper()
	cfg := newConfig(t)
	id, err := repo.Create(context.Background(), cfg, testKey)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return cfg, id
}

func openRepo(t *testing.T, cfg repo.Config, id string) *repo.Repo {
	t.Helper()
	r, err := repo.Open(context.Background(), cfg, id, testKey)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := r.Close(context.Background()); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return r
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// sourceTree builds a folder covering the cases a restore can get wrong.
func sourceTree(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "source")
	big := make([]byte, 9<<20) // spans several content chunks
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "big.bin"), big)
	write(t, filepath.Join(root, "empty.txt"), nil)
	write(t, filepath.Join(root, "docs", "naïve café 日本.txt"), []byte("unicode"))
	write(t, filepath.Join(root, "docs", "read-only.txt"), []byte("ro"))
	if err := os.MkdirAll(filepath.Join(root, "empty dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		write(t, filepath.Join(root, "run.sh"), []byte("#!/bin/sh\n"))
		if err := os.Chmod(filepath.Join(root, "run.sh"), 0o751); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("docs/missing", filepath.Join(root, "dangling")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(filepath.Join(root, "docs", "read-only.txt"), 0o444); err != nil {
		t.Fatal(err)
	}
	// The folders come last, and are older than the files in them.
	old := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	for i, name := range []string{"empty.txt", "docs", "empty dir", "."} {
		mtime := old.AddDate(i, 0, 0)
		if err := os.Chtimes(filepath.Join(root, name), mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

type entry struct {
	mode  fs.FileMode
	mtime time.Time
	data  string
}

func readTree(t *testing.T, root string) map[string]entry {
	t.Helper()
	tree := map[string]entry{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Not d.Info: on Windows that has the times from the listing of the
		// parent folder, which can be out of date.
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		e := entry{mode: info.Mode()}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			e.data, err = os.Readlink(p)
		case info.Mode().IsRegular():
			var b []byte
			b, err = os.ReadFile(p)
			e.data, e.mtime = string(b), info.ModTime()
		default:
			e.mtime = info.ModTime()
		}
		tree[rel] = e
		return err
	})
	if err != nil {
		t.Fatalf("reading %s: %v", root, err)
	}
	return tree
}

func assertSameTree(t *testing.T, want, got string) {
	t.Helper()
	compareTrees(t, want, got, true)
}

func compareTrees(t *testing.T, want, got string, folderTimes bool) {
	t.Helper()
	w, g := readTree(t, want), readTree(t, got)
	for p, we := range w {
		ge, ok := g[p]
		switch {
		case !ok:
			t.Errorf("%q is missing from the restore", p)
		case we.data != ge.data:
			t.Errorf("%q has different contents", p)
		case we.mode != ge.mode:
			t.Errorf("%q mode = %v, want %v", p, ge.mode, we.mode)
		case we.mode.IsDir() && !folderTimes:
		case !we.mtime.Equal(ge.mtime):
			t.Errorf("%q modified %v, want %v", p, ge.mtime, we.mtime)
		}
	}
	for p := range g {
		if _, ok := w[p]; !ok {
			t.Errorf("restore has unexpected %q", p)
		}
	}
}

func backup(t *testing.T, r *repo.Repo, src string) repo.Backup {
	t.Helper()
	b, err := r.Backup(context.Background(), src, repo.BackupOptions{})
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	return b
}

func TestRestoreMatchesSourceAfterReopening(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := sourceTree(t)
	cfg, id := createRepo(t)
	r, err := repo.Open(ctx, cfg, id, testKey)
	if err != nil {
		t.Fatal(err)
	}
	b := backup(t, r, src)
	if len(b.Problems) != 0 {
		t.Fatalf("problems = %v", b.Problems)
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// A different machine: same target and key, no local state.
	cfg.StateDir = t.TempDir()
	r = openRepo(t, cfg, id)
	dest := filepath.Join(t.TempDir(), "restored")
	if err := r.Restore(ctx, b.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	assertSameTree(t, src, dest)
}

func TestBackupsListsEachBackupNewestLast(t *testing.T) {
	t.Parallel()
	src := sourceTree(t)
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	first := backup(t, r, src)
	write(t, filepath.Join(src, "new.txt"), []byte("new"))
	second := backup(t, r, src)

	list, err := r.Backups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != first.ID || list[1].ID != second.ID {
		t.Fatalf("Backups = %+v, want %s then %s", list, first.ID, second.ID)
	}
	if list[1].Source != src || list[1].Files != first.Files+1 {
		t.Errorf("second backup = %+v", list[1])
	}
}

func TestOldBackupRestoresOldContents(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "s")
	f := filepath.Join(src, "f.txt")
	write(t, f, []byte("version 1"))
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	first := backup(t, r, src)
	write(t, f, []byte("version two"))
	backup(t, r, src)

	dest := filepath.Join(t.TempDir(), "d")
	if err := r.Restore(context.Background(), first.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "f.txt")); string(got) != "version 1" {
		t.Errorf("restored %q", got)
	}
}

// Kopia skips files named in a .kopiaignore. Kauri users never asked for that.
func TestKopiaIgnoreFilesDoNotHideData(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "s")
	write(t, filepath.Join(src, ".kopiaignore"), []byte("*\n"))
	write(t, filepath.Join(src, "important.txt"), []byte("keep me"))
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	b := backup(t, r, src)
	dest := filepath.Join(t.TempDir(), "d")
	if err := r.Restore(context.Background(), b.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	assertSameTree(t, src, dest)
}

func TestUnreadableFileIsReportedAndTheRestIsBackedUp(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file the current user cannot read")
	}
	src := filepath.Join(t.TempDir(), "s")
	write(t, filepath.Join(src, "ok.txt"), []byte("ok"))
	secret := filepath.Join(src, "secret.txt")
	write(t, secret, []byte("x"))
	if err := os.Chmod(secret, 0); err != nil {
		t.Fatal(err)
	}
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	b := backup(t, r, src)
	if len(b.Problems) != 1 || b.Problems[0].Path != "secret.txt" || b.Problems[0].Message == "" {
		t.Fatalf("Problems = %+v, want one for secret.txt", b.Problems)
	}
	list, err := r.Backups(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || len(list[0].Problems) != 1 {
		t.Errorf("listed backup lost its problems: %+v", list)
	}
	dest := filepath.Join(t.TempDir(), "d")
	if err := r.Restore(context.Background(), b.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "ok.txt")); string(got) != "ok" {
		t.Errorf("ok.txt = %q", got)
	}
}

func TestBackupOfMissingSourceFails(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	_, err := r.Backup(context.Background(), filepath.Join(t.TempDir(), "gone"), repo.BackupOptions{})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want not-exist", err)
	}
	if list, err := r.Backups(context.Background()); err != nil || len(list) != 0 {
		t.Errorf("Backups = %v, %v; want none", list, err)
	}
}

func TestCancelledBackupIsNotRecorded(t *testing.T) {
	t.Parallel()
	src := sourceTree(t)
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Backup(ctx, src, repo.BackupOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if list, err := r.Backups(context.Background()); err != nil || len(list) != 0 {
		t.Errorf("Backups = %v, %v; want none", list, err)
	}
}

func TestRequiredSnapshotIsNeverSilentlySkipped(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	_, err := r.Backup(context.Background(), sourceTree(t), repo.BackupOptions{RequireSnapshot: true})
	if !errors.Is(err, repo.ErrSnapshotUnsupported) {
		t.Errorf("err = %v, want ErrSnapshotUnsupported", err)
	}
}

func TestCreateRefusesUnsafeTargets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("folder with files", func(t *testing.T) {
		cfg := newConfig(t)
		write(t, filepath.Join(cfg.Path, "photo.jpg"), []byte("mine"))
		if _, err := repo.Create(ctx, cfg, testKey); !errors.Is(err, repo.ErrTargetNotEmpty) {
			t.Errorf("err = %v, want ErrTargetNotEmpty", err)
		}
		if n := len(readTree(t, cfg.Path)); n != 2 {
			t.Errorf("target was changed: %d entries", n)
		}
	})
	t.Run("missing folder is not created", func(t *testing.T) {
		cfg := newConfig(t)
		cfg.Path = filepath.Join(cfg.Path, "unmounted")
		if _, err := repo.Create(ctx, cfg, testKey); !errors.Is(err, repo.ErrTargetMissing) {
			t.Errorf("err = %v, want ErrTargetMissing", err)
		}
		if _, err := os.Stat(cfg.Path); !os.IsNotExist(err) {
			t.Error("the missing folder was created")
		}
	})
	t.Run("empty key", func(t *testing.T) {
		if _, err := repo.Create(ctx, newConfig(t), recoverykey.Key{}); err == nil {
			t.Error("a repository was created without a key")
		}
	})
}

func TestOpenRefusesAnythingButTheExpectedRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg, id := createRepo(t)
	other, _ := createRepo(t)

	missing := newConfig(t)
	missing.Path = filepath.Join(missing.Path, "gone")
	tests := []struct {
		name string
		cfg  repo.Config
		id   string
		key  recoverykey.Key
		want error
	}{
		{"missing folder", missing, id, testKey, repo.ErrTargetMissing},
		{"empty folder, as when a disk is unmounted", newConfig(t), id, testKey, repo.ErrNotARepository},
		{"someone else's repository", other, id, testKey, repo.ErrWrongRepository},
		{"no expected ID", cfg, "", testKey, repo.ErrWrongRepository},
		{"no key", cfg, id, recoverykey.Key{}, repo.ErrWrongKey},
		{"wrong key", cfg, id, newKey(), repo.ErrWrongKey},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var before map[string]entry
			if tc.cfg.Path != missing.Path {
				before = readTree(t, tc.cfg.Path)
			}
			r, err := repo.Open(ctx, tc.cfg, tc.id, tc.key)
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if r != nil {
				r.Close(ctx)
			}
			if before == nil {
				if _, err := os.Stat(missing.Path); !os.IsNotExist(err) {
					t.Error("the missing folder was created")
				}
				return
			}
			if after := readTree(t, tc.cfg.Path); len(after) != len(before) {
				t.Errorf("target went from %d to %d entries", len(before), len(after))
			}
		})
	}
}

func TestRestoreRefusesToOverwriteUnlessAsked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "s")
	write(t, filepath.Join(src, "f.txt"), []byte("from backup"))
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	b := backup(t, r, src)

	dest := t.TempDir()
	write(t, filepath.Join(dest, "f.txt"), []byte("newer work"))
	write(t, filepath.Join(dest, "extra.txt"), []byte("extra"))
	if err := r.Restore(ctx, b.ID, dest, repo.RestoreOptions{}); !errors.Is(err, repo.ErrDestinationNotEmpty) {
		t.Errorf("err = %v, want ErrDestinationNotEmpty", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "f.txt")); string(got) != "newer work" {
		t.Errorf("f.txt was changed to %q", got)
	}

	if err := r.Restore(ctx, b.ID, dest, repo.RestoreOptions{Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "f.txt")); string(got) != "from backup" {
		t.Errorf("f.txt = %q after overwrite", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "extra.txt")); string(got) != "extra" {
		t.Error("restore removed a file that isn't in the backup")
	}
}

func TestRestoreOfDamagedRepositoryFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := sourceTree(t)
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	b := backup(t, r, src)
	damaged := 0
	err := filepath.WalkDir(cfg.Path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil || len(data) < 1<<20 { // only the packs holding file data
			return err
		}
		for i := 0; i < len(data); i += 4096 {
			data[i] ^= 0xff
		}
		damaged++
		if err := os.Chmod(p, 0o600); err != nil {
			return err
		}
		return os.WriteFile(p, data, 0o600)
	})
	if err != nil || damaged == 0 {
		t.Fatalf("damaged %d packs, err %v", damaged, err)
	}

	cfg.StateDir = t.TempDir() // no cached copies
	r2 := openRepo(t, cfg, id)
	dest := filepath.Join(t.TempDir(), "d")
	if err := r2.Restore(ctx, b.ID, dest, repo.RestoreOptions{}); err == nil {
		t.Error("restoring damaged data reported success")
	}
	want := readTree(t, src)
	for p, got := range readTree(t, dest) {
		if got.data != want[p].data {
			t.Errorf("%s was left behind with the wrong contents", p)
		}
	}
}

// Storing every file on the disk before the next one makes a restore of many
// small files take many times as long. Only a file that replaces another one
// needs it.
func TestRestoreIsOnlyAtomicWhereFilesExist(t *testing.T) {
	t.Parallel()
	if repo.RestoresAtomically(t.TempDir(), true) {
		t.Error("a restore into an empty folder waits for the disk after every file")
	}
	if !repo.RestoresAtomically(t.TempDir(), false) {
		t.Error("a restore over existing files can leave half a file in place of a good one")
	}
}

// Kopia's cache would store all file contents a second time during a restore,
// and wait for the disk after each one.
func TestReadOnlyKeepsNoCache(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	w, err := repo.Open(context.Background(), cfg, id, testKey)
	if err != nil {
		t.Fatal(err)
	}
	b := backup(t, w, sourceTree(t))
	if err := w.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(cfg.StateDir, id+".cache")
	if _, err := os.Stat(cache); err != nil {
		t.Fatalf("a backup keeps a cache: %v", err)
	}
	cfg.ReadOnly = true
	r := openRepo(t, cfg, id)
	if _, err := os.Stat(cache); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the old cache is still there: %v", err)
	}
	if err := r.Restore(context.Background(), b.ID, filepath.Join(t.TempDir(), "d"), repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	for p := range readTree(t, cfg.StateDir) {
		if p != "." && p != id+".config" {
			t.Errorf("%s was left in the state folder", p)
		}
	}
}

// An old cache that can't be deleted only takes up space. It must not be what
// stops someone from getting their files back.
func TestRestoreWhenTheOldCacheCannotBeDeleted(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	src := sourceTree(t)
	b := backup(t, openRepo(t, cfg, id), src) // still open: enough on Windows
	cache := filepath.Join(cfg.StateDir, id+".cache")
	if err := os.Chmod(cache, 0o500); err != nil { // enough elsewhere
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(cache, 0o700) }) //nolint:errcheck // so that it can be deleted
	cfg.ReadOnly = true
	dest := filepath.Join(t.TempDir(), "restored")
	if err := openRepo(t, cfg, id).Restore(context.Background(), b.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	assertSameTree(t, src, dest)
	if _, err := os.Stat(cache); err != nil && os.Geteuid() != 0 {
		t.Errorf("this test needs a cache that can't be deleted: %v", err)
	}
}

// A second name for the old file shows whether it was replaced or written over.
func TestRestoreReplacesExistingFilesWhole(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "s")
	write(t, filepath.Join(src, "f.txt"), []byte("from backup"))
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	b := backup(t, r, src)
	dest, other := t.TempDir(), filepath.Join(t.TempDir(), "other name")
	write(t, filepath.Join(dest, "f.txt"), []byte("old"))
	if err := os.Link(filepath.Join(dest, "f.txt"), other); err != nil {
		t.Fatal(err)
	}
	if err := r.Restore(context.Background(), b.ID, dest, repo.RestoreOptions{Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "f.txt")); string(got) != "from backup" {
		t.Errorf("f.txt = %q", got)
	}
	if got, _ := os.ReadFile(other); string(got) != "old" {
		t.Errorf("the old file was written over: %q", got)
	}
}

// A file that was there first isn't the restore's to clean up.
func TestFailedRestoreKeepsAFileThatWasThere(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	write(t, p, []byte("mine"))
	if err := repo.FailToWrite(dir, "f.txt"); err == nil {
		t.Fatal("no error")
	}
	if got, _ := os.ReadFile(p); string(got) != "mine" {
		t.Errorf("f.txt = %q", got)
	}
	if err := repo.FailToWrite(dir, "new.txt"); err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Lstat(filepath.Join(dir, "new.txt")); err == nil {
		t.Error("half a file was left behind")
	}
}

func TestTargetHoldsNoPlaintext(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "s")
	marker := []byte("PLAINTEXT-MARKER-7f3a")
	write(t, filepath.Join(src, "PLAINTEXT-MARKER-7f3a.txt"), marker)
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	backup(t, r, src)
	for p, e := range readTree(t, cfg.Path) {
		if bytes.Contains([]byte(e.data), marker) || bytes.Contains([]byte(p), marker) {
			t.Errorf("%s contains plaintext", p)
		}
	}
}

// A read-only repository may be the last copy of someone's files.
func TestReadOnly(t *testing.T) {
	ctx := context.Background()
	cfg, id := createRepo(t)
	src := sourceTree(t)
	made := backup(t, openRepo(t, cfg, id), src)
	before := readTree(t, cfg.Path)

	cfg.ReadOnly, cfg.StateDir = true, t.TempDir()
	r, err := repo.Open(ctx, cfg, id, testKey)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(src, "new.txt"), []byte("new"))
	if _, err := r.Backup(ctx, src, repo.BackupOptions{}); err == nil {
		t.Error("a backup to a read-only repository reported success")
	}
	dest := filepath.Join(t.TempDir(), "restored")
	if err := r.Restore(ctx, made.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Errorf("Restore: %v", err)
	}
	if list, err := r.Backups(ctx); err != nil || len(list) != 1 {
		t.Errorf("Backups = %+v, %v, want one", list, err)
	}
	if err := r.Close(ctx); err != nil {
		t.Errorf("Close: %v", err)
	}
	after := readTree(t, cfg.Path)
	for p, was := range before {
		if now, ok := after[p]; !ok {
			t.Errorf("%s is gone from the repository", p)
		} else if now != was {
			t.Errorf("%s changed in the repository: mode %v, time %v, %d bytes; now mode %v, time %v, %d bytes",
				p, was.mode, was.mtime, len(was.data), now.mode, now.mtime, len(now.data))
		}
	}
	for p := range after {
		if _, ok := before[p]; !ok {
			t.Errorf("%s is new in the repository", p)
		}
	}
}
