//go:build unix

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
)

// A user can replace their own files while a backup that runs as root is between
// finding and opening them.
func TestReplacedFilesAreLeftOutAndNamed(t *testing.T) {
	t.Parallel()
	pipe := func(t *testing.T, path, _ string) {
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Error(err)
		}
	}
	link := func(t *testing.T, path, to string) {
		if err := os.Symlink(to, path); err != nil {
			t.Error(err)
		}
	}
	for _, c := range []struct {
		name          string
		opened        string // what the backup opens after the change
		replaced      string
		by            func(t *testing.T, path, secret string)
		secret        string // what a link points to
		problem, left string
	}{
		{"file by a pipe", "c.txt", "c.txt", pipe, "", "docs/disk/c.txt", "docs/disk/deep/d.txt"},
		{"file by a link", "c.txt", "c.txt", link, "d.txt", "docs/disk/c.txt", "docs/disk/deep/d.txt"},
		{"file's folder by a link", "deep/d.txt", "deep", link, ".", "docs/disk/deep/d.txt", "docs/disk/c.txt"},
		{"folder by a pipe", "deep", "deep", pipe, "", "docs/disk/deep", "docs/disk/c.txt"},
		{"folder by a link", "deep", "deep", link, ".", "docs/disk/deep", "docs/disk/c.txt"},
	} {
		for _, snapshot := range []bool{false, true} {
			t.Run(c.name+map[bool]string{true: " outside the snapshot"}[snapshot], func(t *testing.T) {
				live, snap := frozen(t)
				opt := repo.BackupOptions{}
				if snapshot {
					opt.Snapshot = snap
				}
				secrets := t.TempDir()
				secret := filepath.Join(secrets, "d.txt")
				write(t, secret, []byte("secret"))
				if runtime.GOOS != "linux" { // where only this shows that the folder is another one
					if err := os.Chmod(secret, 0o640); err != nil {
						t.Fatal(err)
					}
				}
				disk := filepath.Join(live, "docs", "disk")
				path := filepath.Join(disk, c.replaced)
				var once sync.Once
				repo.OnOpen(t, filepath.Join(disk, c.opened), func() {
					once.Do(func() {
						if err := os.Rename(path, filepath.Join(secrets, "old")); err != nil {
							t.Error(err)
						}
						c.by(t, path, filepath.Join(secrets, c.secret))
					})
				})

				cfg, id := createRepo(t)
				r := openRepo(t, cfg, id)
				var b repo.Backup
				done := make(chan error, 1)
				go func() {
					var err error
					b, err = r.Backup(context.Background(), live, opt)
					done <- err
				}()
				select {
				case err := <-done:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(30 * time.Second):
					// Let the backup go on, so that the test can end.
					if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
						f.Close()
					}
					t.Fatal("the backup hangs")
				}
				if len(b.Problems) != 1 || b.Problems[0].Path != c.problem || b.ProblemCount != 1 {
					t.Errorf("%d problems: %+v; want only %s", b.ProblemCount, b.Problems, c.problem)
				}
				if got, want := restoredFiles(t, r, b.ID), []string{"a.txt", "docs/b.txt", c.left}; !slices.Equal(got, want) {
					t.Errorf("backed up %q, want %q", got, want)
				}
			})
		}
	}
}
