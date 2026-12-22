// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
)

// A backup that doesn't fit has to fail, and must not harm the ones that did.
func TestFullDisk(t *testing.T) {
	disk := os.Getenv("KAURI_TEST_SMALL_DISK")
	if disk == "" {
		t.Skip("KAURI_TEST_SMALL_DISK is not set to a folder on a disk of 50 to 200 MB")
	}
	dir, err := os.MkdirTemp(disk, "kauri")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	cfg := repo.Config{Path: filepath.Join(dir, "repo"), StateDir: t.TempDir()}
	if err := os.Mkdir(cfg.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	id, err := repo.Create(context.Background(), cfg, testKey)
	if err != nil {
		t.Fatal(err)
	}
	small, big := sourceTree(t), t.TempDir()
	write(t, filepath.Join(dir, "other"), random(t, 10<<20)) // someone else's file on the disk
	for _, f := range []string{"1", "2", "3", "4", "5"} {
		write(t, filepath.Join(big, f), random(t, 50<<20))
	}
	first := backup(t, openRepo(t, cfg, id), small)

	r, err := repo.Open(context.Background(), cfg, id, testKey)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	start := time.Now()
	if b, err := r.Backup(ctx, big, repo.BackupOptions{}); err == nil {
		t.Errorf("a backup that can't fit succeeded: %+v", b)
	} else if ctx.Err() != nil {
		t.Error("still going after five minutes")
	} else {
		t.Logf("failed after %v: %v", time.Since(start).Round(time.Second), err)
	}
	t.Logf("Close: %v", r.Close(ctx))

	r = openRepo(t, cfg, id) // which has to work on a full disk
	list, err := r.Backups(context.Background())
	if err != nil || len(list) != 1 || list[0].ID != first.ID {
		t.Fatalf("Backups = %+v, %v, want only the first", list, err)
	}
	dest := t.TempDir()
	if err := r.Restore(context.Background(), first.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	assertSameTree(t, small, dest)

	// Backups work again once there is space.
	if err := os.Remove(filepath.Join(dir, "other")); err != nil {
		t.Fatal(err)
	}
	again := backup(t, r, small)
	dest = t.TempDir()
	if err := r.Restore(context.Background(), again.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	assertSameTree(t, small, dest)
}
