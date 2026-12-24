// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
)

// A disk that drops out leaves its folder missing, or empty if the disk was
// mounted there. Kauri must stop, and must not write to what is left.
func TestTargetThatDisappears(t *testing.T) {
	for name, leavesFolder := range map[string]bool{"missing": false, "empty folder left": true} {
		t.Run(name, func(t *testing.T) {
			vanish := func(cfg repo.Config) error {
				if err := os.Rename(cfg.Path, cfg.Path+".unplugged"); err != nil || !leavesFolder {
					return err
				}
				return os.Mkdir(cfg.Path, 0o700)
			}
			check := func(t *testing.T, cfg repo.Config, use func(context.Context) error) {
				t.Helper()
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				err := use(ctx)
				if ctx.Err() != nil {
					t.Fatal("still going after a minute")
				}
				if !errors.Is(err, repo.ErrTargetMissing) {
					t.Errorf("error = %v, want ErrTargetMissing", err)
				}
				left, err := os.ReadDir(cfg.Path)
				if leavesFolder != (err == nil) || len(left) > 0 {
					t.Errorf("the folder now has %v in it, %v", left, err)
				}
			}

			t.Run("before a backup", func(t *testing.T) {
				t.Parallel()
				cfg, id := createRepo(t)
				src := t.TempDir()
				write(t, filepath.Join(src, "f"), []byte("x"))
				r := openRepo(t, cfg, id)
				if err := vanish(cfg); err != nil {
					t.Fatal(err)
				}
				check(t, cfg, func(ctx context.Context) error {
					_, err := r.Backup(ctx, src, repo.BackupOptions{})
					return err
				})
			})
			t.Run("during a backup", func(t *testing.T) {
				t.Parallel()
				cfg, id := createRepo(t)
				src := t.TempDir()
				data := make([]byte, 30<<20)
				for _, f := range []string{"1", "2", "3", "4", "5", "6"} {
					rand.Read(data)
					write(t, filepath.Join(src, f), data)
				}
				r := openRepo(t, cfg, id)
				gone := make(chan struct{})
				go func() {
					defer close(gone)
					for {
						packs, _ := filepath.Glob(filepath.Join(cfg.Path, "p*"))
						// Windows can't rename a folder while a file in it is open.
						if len(packs) > 0 && vanish(cfg) == nil {
							return
						}
						time.Sleep(time.Millisecond)
					}
				}()
				check(t, cfg, func(ctx context.Context) error {
					_, err := r.Backup(ctx, src, repo.BackupOptions{})
					<-gone
					return err
				})
			})
			t.Run("before a check", func(t *testing.T) {
				t.Parallel()
				cfg, id := createRepo(t)
				closed(t, cfg, id, func(r *repo.Repo) { backup(t, r, sourceTree(t)) })
				r := openToCheck(t, cfg, id)
				if err := vanish(cfg); err != nil {
					t.Fatal(err)
				}
				check(t, cfg, func(ctx context.Context) error {
					_, err := r.Check(ctx, false)
					return err
				})
			})
			t.Run("during a check", func(t *testing.T) {
				t.Parallel()
				cfg, id := createRepo(t)
				closed(t, cfg, id, func(r *repo.Repo) { backup(t, r, sourceTree(t)) })
				r := openToCheck(t, cfg, id)
				gone := make(chan struct{})
				go func() {
					defer close(gone)
					time.Sleep(100 * time.Millisecond)
					for vanish(cfg) != nil { // Windows can't while a file in it is open
						time.Sleep(time.Millisecond)
					}
				}()
				check(t, cfg, func(ctx context.Context) error {
					for {
						res, err := r.Check(ctx, true)
						if err != nil {
							<-gone // the empty folder may not be there yet
							return err
						}
						if len(res.Damaged) != 0 {
							t.Fatalf("a target that is gone was reported as damage: %+v", res.Damaged)
						}
					}
				})
			})
			t.Run("before pruning", func(t *testing.T) {
				t.Parallel()
				cfg, id := createRepo(t)
				src := t.TempDir()
				r := openRepo(t, cfg, id)
				backup(t, r, src)
				backup(t, r, src)
				if err := vanish(cfg); err != nil {
					t.Fatal(err)
				}
				check(t, cfg, func(ctx context.Context) error {
					_, err := r.Prune(ctx, src, repo.Retention{Latest: 1}, nil)
					return err
				})
			})
		})
	}
}
