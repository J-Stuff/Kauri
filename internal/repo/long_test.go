// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/upload"
	"github.com/minio/minio-go/v7"
)

// TestLongBackup backs up over a line so slow that Kopia saves a checkpoint, a
// record of how far it got. Set KAURI_TEST_LONG to the time until that happens.
// It is 45m for real backups, which is why this isn't part of a normal run.
func TestLongBackup(t *testing.T) {
	setting := os.Getenv("KAURI_TEST_LONG")
	if setting == "" {
		t.Skip("KAURI_TEST_LONG is not set")
	}
	interval, err := time.ParseDuration(setting)
	if err != nil || interval <= 0 {
		t.Fatalf("KAURI_TEST_LONG=%s: want a duration such as 45m", setting)
	}
	usual := *repo.CheckpointInterval
	*repo.CheckpointInterval = interval
	t.Cleanup(func() { *repo.CheckpointInterval = usual })
	s := s3ForTest(t)

	// More than the line can carry in that time. The extra is for what Kopia
	// reads ahead: one pack of about 20 MB for each processor.
	const rate = 512 << 10
	size := int64(interval.Seconds()*rate*1.1) + 300<<20
	src := manyRandomFiles(t, size)
	want := treeHashes(t, src)
	t.Logf("the folder has %d files, %d MB", len(want), size>>20)

	// start begins a backup and returns when its checkpoint is in the bucket.
	start := func(t *testing.T) (direct repo.Config, id string, p *proxy, done chan error) {
		direct, id = s.createRepo(t)
		cfg, p := throughProxy(t, s, direct)
		r, err := repo.Open(context.Background(), cfg, id, testKey)
		if err != nil {
			t.Fatal(err)
		}
		p.limitRate(rate)
		done = make(chan error, 1)
		began := time.Now()
		go func() {
			_, err := r.Backup(context.Background(), src, repo.BackupOptions{})
			closeErr := r.Close(context.Background())
			done <- cmp.Or(err, closeErr)
		}()
		for wait := interval; checkpoints(t, direct, id) == 0; wait = interval / 20 {
			select {
			case err := <-done:
				t.Fatalf("the backup ended after %v without a checkpoint: %v", time.Since(began), err)
			case <-time.After(wait):
			}
		}
		t.Logf("a checkpoint was there after %v", time.Since(began).Round(time.Second))
		return direct, id, p, done
	}
	// check restores the only backup there should be, and then makes sure that
	// nothing is left of the checkpoint.
	check := func(t *testing.T, cfg repo.Config, id string) {
		ctx := context.Background()
		cfg.StateDir = t.TempDir()
		r := openRepo(t, cfg, id)
		list, err := r.Backups(ctx)
		if err != nil || len(list) != 1 {
			t.Fatalf("Backups = %+v, %v, want one", list, err)
		}
		if _, err := r.Prune(ctx, src, repo.Retention{Latest: 1}, nil); err != nil {
			t.Fatal(err)
		}
		if n := checkpoints(t, cfg, id); n != 0 {
			t.Errorf("%d checkpoints are left", n)
		}
		if err := r.Maintain(ctx); err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(t.TempDir(), "restored")
		if err := r.Restore(ctx, list[0].ID, dest, repo.RestoreOptions{}); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(treeHashes(t, dest), want) {
			t.Error("the restored files are different")
		}
	}

	t.Run("finishes", func(t *testing.T) {
		t.Parallel()
		cfg, id, p, done := start(t)
		p.limitRate(0)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		check(t, cfg, id)
	})
	t.Run("is cut off", func(t *testing.T) {
		t.Parallel()
		cfg, id, p, done := start(t)
		p.set(proxyCut)
		if err := <-done; err == nil {
			t.Fatal("the backup reported success without a connection")
		}
		before := s.bytesIn(t, cfg.S3.Bucket)
		again := cfg
		again.StateDir = t.TempDir()
		backup(t, openRepo(t, again, id), src)
		// Without the checkpoint, everything would be sent once more. A little is:
		// what arrived after the checkpoint.
		sent := s.bytesIn(t, cfg.S3.Bucket) - before
		t.Logf("%d MB were there, and the next backup added %d MB", before>>20, sent>>20)
		if missing := size - before; sent > missing+size/10 {
			t.Errorf("the next backup sent %d MB, but only %d MB were missing", sent>>20, missing>>20)
		}
		check(t, cfg, id)
	})
}

// manyRandomFiles makes files of 1 MB each, which can't be compressed.
func manyRandomFiles(t *testing.T, size int64) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "many")
	random := rand.NewChaCha8([32]byte{1})
	data := make([]byte, 1<<20)
	for i := range size >> 20 {
		random.Read(data) //nolint:errcheck // never fails
		write(t, filepath.Join(src, fmt.Sprint(i/100), fmt.Sprint(i)), data)
	}
	return src
}

// treeHashes is for trees that are too big to hold in memory.
func treeHashes(t *testing.T, root string) map[string][32]byte {
	t.Helper()
	hashes := map[string][32]byte{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		hashes[rel] = [32]byte(h.Sum(nil))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return hashes
}

// checkpoints counts the checkpoints on the target, as a machine that has never
// opened it before sees them.
func checkpoints(t *testing.T, cfg repo.Config, id string) (n int) {
	t.Helper()
	cfg.StateDir = t.TempDir()
	openRepo(t, cfg, id)
	ctx := context.Background()
	rep := openKopia(t, cfg, id)
	ids, err := snapshot.ListSnapshotManifests(ctx, rep, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	found, err := snapshot.LoadSnapshots(ctx, rep, ids)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range found {
		if m.IncompleteReason == upload.IncompleteReasonCheckpoint {
			n++
		}
	}
	return n
}

func (s *s3Server) bytesIn(t *testing.T, bucket string) (n int64) {
	t.Helper()
	for o := range s.client.ListObjects(context.Background(), bucket, minio.ListObjectsOptions{Recursive: true}) {
		if o.Err != nil {
			t.Fatalf("listing %s: %v", bucket, o.Err)
		}
		n += o.Size
	}
	return n
}
