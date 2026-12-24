// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
)

func appendTo(t *testing.T, path, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(data); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOnlineOnlyFilesAreLeftOutAndNamed(t *testing.T) {
	t.Parallel()
	for _, snapshot := range []bool{false, true} {
		live, snap := frozen(t)
		opt, from := repo.BackupOptions{}, live
		if snapshot {
			opt.Snapshot, from = snap, snap.Path
		}
		var want []string
		for i := range 12 {
			name := fmt.Sprintf("docs/cloud%02d.jpg", i)
			want = append(want, name)
			write(t, filepath.Join(from, name), []byte("zeros, or a download"))
			repo.PretendOnlineOnly(t, filepath.Join(from, name))
		}
		// The many files above must not push this one off the list.
		write(t, filepath.Join(from, "z.txt"), []byte("z"))
		repo.PretendUnreadable(t, filepath.Join(from, "z.txt"), errors.New("no access"))

		cfg, id := createRepo(t)
		r := openRepo(t, cfg, id)
		b, err := r.Backup(context.Background(), live, opt)
		if err != nil {
			t.Fatal(err)
		}
		if b.ProblemCount != 13 || b.OnlineOnly.Count != 12 || !slices.Equal(b.OnlineOnly.First, want[:10]) {
			t.Errorf("snapshot %t: %d problems, only online: %+v; want 13, and 12 starting with %q",
				snapshot, b.ProblemCount, b.OnlineOnly, want[:10])
		}
		if len(b.Problems) != 1 || b.Problems[0].Path != "z.txt" {
			t.Errorf("snapshot %t: problems = %+v, want only z.txt", snapshot, b.Problems)
		}
		if got, want := restoredFiles(t, r, b.ID), []string{"a.txt", "docs/b.txt", "docs/disk/c.txt", "docs/disk/deep/d.txt"}; !slices.Equal(got, want) {
			t.Errorf("snapshot %t: backed up %q, want %q", snapshot, got, want)
		}
	}
}

// Freeing up space on the computer must not remove a file from the backups.
func TestOnlineOnlyFileKeepsItsEarlierContents(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	file := filepath.Join(src, "photo.jpg")
	write(t, file, []byte("photo"))
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	backup(t, r, src)

	repo.PretendOnlineOnly(t, file)
	for range 2 { // the second one builds on a backup that never read the file
		b := backup(t, r, src)
		if b.ProblemCount != 0 || b.OnlineOnly.Count != 0 {
			t.Fatalf("backup = %+v, want no problems", b)
		}
		dest := filepath.Join(t.TempDir(), "d")
		if err := r.Restore(context.Background(), b.ID, dest, repo.RestoreOptions{}); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(dest, "photo.jpg")); err != nil || string(got) != "photo" {
			t.Errorf("restored %q, %v", got, err)
		}
	}

	// Once it's another version, the earlier contents would be wrong.
	if err := os.Chtimes(file, time.Time{}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if b := backup(t, r, src); b.OnlineOnly.Count != 1 || b.Files != 0 {
		t.Errorf("backup = %+v, want the changed file left out", b)
	}
}

// The first backup of a month reads every file, but these can't be read.
func TestOnlineOnlyFileKeepsItsEarlierContentsInANewMonth(t *testing.T) {
	t.Parallel()
	names := []string{"a/b/photo.jpg", "top.jpg", "a/changed.jpg"}
	h := newHistory(t, names...)
	h.add(t, time.Now().AddDate(0, -1, -3))
	for _, name := range names {
		repo.PretendOnlineOnly(t, filepath.Join(h.src, name))
	}
	if err := os.Chtimes(filepath.Join(h.src, "a", "changed.jpg"), time.Time{}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	r := openRepo(t, h.cfg, h.id)
	b := backup(t, r, h.src)
	if b.ProblemCount != 1 || !slices.Equal(b.OnlineOnly.First, []string{"a/changed.jpg"}) {
		t.Errorf("backup = %+v, want only a/changed.jpg left out", b)
	}
	dest := filepath.Join(t.TempDir(), "d")
	if err := r.Restore(context.Background(), b.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range names[:2] {
		if got, err := os.ReadFile(filepath.Join(dest, name)); err != nil || string(got) != "hello" {
			t.Errorf("%s: restored %q, %v", name, got, err)
		}
	}
}

func TestOnlineOnlyFolderIsNotListed(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	write(t, filepath.Join(src, "a.txt"), []byte("a"))
	write(t, filepath.Join(src, "cloud", "b.txt"), []byte("b"))
	repo.PretendOnlineOnly(t, filepath.Join(src, "cloud"))
	cfg, id := createRepo(t)
	b := backup(t, openRepo(t, cfg, id), src)
	if b.Files != 1 || b.ProblemCount != 1 || !slices.Equal(b.OnlineOnly.First, []string{"cloud"}) {
		t.Errorf("backup = %+v, want a.txt, and the folder named", b)
	}
}

// Go and Kopia don't recognize the files and folders that a cloud program made,
// also when they are on this computer.
func TestLocalPlaceholdersAreOrdinaryFiles(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	write(t, filepath.Join(src, "a.txt"), []byte("a"))
	write(t, filepath.Join(src, "sub", "b.txt"), []byte("b"))
	got, err := repo.ReadPlaceholders(src)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a.txt=a", "sub/b.txt=b"}; !slices.Equal(got, want) {
		t.Errorf("read %q, want %q", got, want)
	}
}

func TestFileThatChangesWhileItIsReadIsNamed(t *testing.T) {
	t.Parallel()
	for _, live := range []bool{true, false} {
		for _, change := range []bool{true, false} {
			path := filepath.Join(t.TempDir(), "log.txt")
			write(t, path, []byte("first half, second half"))
			f, changed, err := repo.OpenSource(path, live)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.ReadFull(f, make([]byte, 5)); err != nil {
				t.Fatal(err)
			}
			if change {
				appendTo(t, path, ", more")
			}
			if _, err := io.Copy(io.Discard, f); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			// Nothing changes in a snapshot, so there is no need to look.
			if got, want := changed(), live && change; got != want {
				t.Errorf("live %t, changed %t: reported = %t, want %t", live, change, got, want)
			}
		}
	}
}

func TestBackupNamesChangedFilesAndReadsThemAgainNextTime(t *testing.T) {
	t.Parallel()
	src := t.TempDir()
	busy := filepath.Join(src, "logs", "busy.log")
	write(t, busy, []byte("1"))
	write(t, filepath.Join(src, "quiet.txt"), []byte("q"))
	repo.OnOpen(t, busy, func() { appendTo(t, busy, "2") })
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	b := backup(t, r, src)
	if b.Files != 2 || b.ProblemCount != 0 || b.Changed.Count != 1 || !slices.Equal(b.Changed.First, []string{"logs/busy.log"}) {
		t.Errorf("backup = %+v, want both files, and busy.log named as changed", b)
	}

	repo.OnOpen(t, busy, nil)
	b = backup(t, r, src)
	if b.Changed.Count != 0 {
		t.Errorf("changed = %+v, want none", b.Changed)
	}
	dest := filepath.Join(t.TempDir(), "d")
	if err := r.Restore(context.Background(), b.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "logs", "busy.log")); err != nil || string(got) != "12" {
		t.Errorf("restored %q, %v; want 12", got, err)
	}
}

// Kopia uses this ending for files of its own, so it can't store such a name.
func TestNamesThatKopiaReservesAreLeftOutAndNamed(t *testing.T) {
	t.Parallel()
	for _, snapshot := range []bool{false, true} {
		live, snap := frozen(t)
		opt, from := repo.BackupOptions{Exclude: []string{"skip*"}}, live
		if snapshot {
			opt.Snapshot, from = snap, snap.Path
		}
		want := []string{".kopia-entry", "docs/dir.kopia-entry", "docs/disk/live.kopia-entry", "docs/file.kopia-entry"}
		write(t, filepath.Join(from, ".kopia-entry"), []byte("x"))
		write(t, filepath.Join(from, "docs", "file.kopia-entry"), []byte("{}"))
		write(t, filepath.Join(from, "docs", "dir.kopia-entry", "a.txt"), []byte("x"))
		write(t, filepath.Join(live, "docs", "disk", "live.kopia-entry", "a.txt"), []byte("x"))
		write(t, filepath.Join(from, "skip.kopia-entry"), []byte("x"))
		write(t, filepath.Join(from, "docs", "skip.kopia-entry", "a.txt"), []byte("x"))
		if runtime.GOOS != "windows" { // where making a link needs extra rights
			want = append(want, "docs/link.kopia-entry")
			if err := os.Symlink("b.txt", filepath.Join(from, "docs", "link.kopia-entry")); err != nil {
				t.Fatal(err)
			}
		}

		cfg, id := createRepo(t)
		r := openRepo(t, cfg, id)
		b, err := r.Backup(context.Background(), live, opt)
		if err != nil {
			t.Errorf("snapshot %t: %v", snapshot, err)
			continue
		}
		var got []string
		for _, p := range b.Problems {
			got = append(got, p.Path)
			if !strings.Contains(p.Message, "can't back up names that end in .kopia-entry") {
				t.Errorf("snapshot %t: %s: %s", snapshot, p.Path, p.Message)
			}
		}
		if !slices.Equal(got, want) || b.ProblemCount != len(want) {
			t.Errorf("snapshot %t: %d problems, with %q; want %q", snapshot, b.ProblemCount, got, want)
		}
		if got, want := restoredFiles(t, r, b.ID), []string{"a.txt", "docs/b.txt", "docs/disk/c.txt", "docs/disk/deep/d.txt"}; !slices.Equal(got, want) {
			t.Errorf("snapshot %t: backed up %q, want %q", snapshot, got, want)
		}
	}
}

func TestSourceWithANameThatKopiaReserves(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "docs.kopia-entry")
	write(t, filepath.Join(src, "a.txt"), []byte("a"))
	cfg, id := createRepo(t)
	_, err := openRepo(t, cfg, id).Backup(context.Background(), src, repo.BackupOptions{})
	if err == nil || !strings.Contains(err.Error(), filepath.Base(src)) || !strings.Contains(err.Error(), "can't back up names that end in .kopia-entry") {
		t.Errorf("got %v", err)
	}
}

// The backup format would silently replace the bytes that aren't UTF-8.
func TestNamesThatAreNotUTF8AreAProblem(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "sub", "f"), nil)
	for _, path := range []string{filepath.Join(dir, "sub"), filepath.Join(dir, "sub", "f")} {
		if err := repo.ProblemWithName(path, "a\xff"); err == nil || !strings.Contains(err.Error(), "UTF-8") {
			t.Errorf("a name that isn't UTF-8 gave %v", err)
		}
	}
	if err := repo.ProblemWithName(dir, "Köln 京"); err != nil {
		t.Errorf("a good name gave %v", err)
	}
}
