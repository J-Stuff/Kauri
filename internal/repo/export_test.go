// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"time"

	"github.com/kopia/kopia/repo/blob/s3"
)

// CheckpointInterval lets a test get checkpoints from a short backup.
var CheckpointInterval = &checkpointInterval

// SetS3Limits shortens the waits for a server that doesn't answer. Call it
// before any test runs.
func SetS3Limits(d time.Duration) { s3CheckTimeout, s3StallLimit = d, d }

// OpenStorage opens the storage that holds a repository.
var OpenStorage = openStorage

// S3Error is how this package reports an error of the S3 client.
func S3Error(err error) error { return s3Error(&s3.Options{}, err) }

// Guarded returns a context that Kopia can open the repository id with, which
// only this package can do otherwise.
func Guarded(ctx context.Context, id string) context.Context {
	w := newWatch()
	w.id = id
	return withWatch(ctx, w)
}

// RestoreOwners lets a test restore owners without the right to. SyncFile lets
// it count how often a restore waits for the disk.
var (
	RestoreOwners = &restoreOwners
	SyncFile      = &syncFile
)

// Path is the repository's folder.
func (r *Repo) Path() string { return r.path }
