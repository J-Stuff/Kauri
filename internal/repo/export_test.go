// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/kopia/kopia/fs"
	"github.com/kopia/kopia/snapshot/restore"
)

// CheckpointInterval lets a test get checkpoints from a short backup.
var CheckpointInterval = &checkpointInterval

// SetS3Limits shortens the waits for a server that doesn't answer. Call it
// before any test runs.
func SetS3Limits(d time.Duration) { s3CheckTimeout, s3StallLimit = d, d }

// RestoresAtomically says whether a restore replaces each file in one step,
// which makes the disk store every file before the next one.
func RestoresAtomically(dest string, empty bool) bool {
	return newOutput(dest, empty, RestoreOptions{Overwrite: true}).WriteFilesAtomically
}

// Guarded returns a context that Kopia can open the repository id with, which
// only this package can do otherwise.
func Guarded(ctx context.Context, id string) context.Context {
	w := newWatch()
	w.id = id
	return withWatch(ctx, w)
}

// FailToWrite restores a file named rel to dir, which fails halfway.
func FailToWrite(dir, rel string) error {
	return wholeFiles{halfWriter{dir: dir}, dir}.WriteFile(context.Background(), rel, nil, nil)
}

type halfWriter struct {
	restore.Output
	dir string
}

func (h halfWriter) WriteFile(_ context.Context, rel string, _ fs.File, _ restore.FileWriteProgress) error {
	f, err := os.OpenFile(filepath.Join(h.dir, rel), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(f.Truncate(10), f.Close(), errors.New("reading the backup failed"))
}
