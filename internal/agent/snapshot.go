// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/volume"
)

// backUpFolder backs up one folder, from a snapshot if the job allows it and the
// system can make one.
func (a *Agent) backUpFolder(ctx context.Context, opened *repo.Repo, job Job, source string) (Result, error) {
	var res Result
	opt := repo.BackupOptions{Exclude: job.Exclude}
	if !job.NoSnapshot {
		b, err := a.fromSnapshot(ctx, opened, job, source, opt, &res)
		if err == nil {
			res.fill(b)
			return res, nil
		}
		none := errors.Is(err, volume.ErrNoSnapshots) || errors.Is(err, repo.ErrSnapshotUnsupported)
		if ctx.Err() != nil || job.RequireSnapshot || !none && !errors.Is(err, repo.ErrSnapshotFailed) {
			return res, err
		}
		if none {
			res.NoSnapshot = err.Error()
		} else {
			res.Warning = err.Error()
		}
	}
	b, err := opened.Backup(ctx, source, opt)
	res.fill(b)
	return res, err
}

func (a *Agent) fromSnapshot(ctx context.Context, opened *repo.Repo, job Job, source string, opt repo.BackupOptions, res *Result) (repo.Backup, error) {
	if a.takeSnapshot == nil {
		opt.RequireSnapshot = true
		b, err := opened.Backup(ctx, source, opt)
		if err == nil {
			res.Snapshot = "vss"
		}
		return b, err
	}
	folder, err := filepath.EvalSymlinks(source)
	if err != nil {
		return repo.Backup{}, err
	}
	snap, err := a.takeSnapshot(ctx, folder)
	if errors.Is(err, volume.ErrNoSnapshots) {
		return repo.Backup{}, err
	} else if err != nil {
		return repo.Backup{}, fmt.Errorf("%w: %w", repo.ErrSnapshotFailed, err)
	}
	opt.Snapshot, opt.RequireSnapshot = snap, job.RequireSnapshot
	b, err := opened.Backup(ctx, source, opt)
	if left := snap.Release(); left != nil {
		// The service tries again when it next starts.
		if err != nil {
			return b, errors.Join(err, left)
		}
		res.Warning = left.Error()
	}
	if err == nil {
		res.Snapshot = snap.Kind
	}
	return b, err
}

func (r *Result) fill(b repo.Backup) {
	r.BackupID, r.Files, r.Bytes, r.Live = b.ID, b.Files, b.Bytes, b.Live
	r.ProblemCount, r.Problems = b.ProblemCount, b.Problems
}
