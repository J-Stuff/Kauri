// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/kopia/kopia/repo/blob"
	"github.com/kopia/kopia/repo/blob/filesystem"
)

// Replaces Kopia's own function for opening a folder, as for S3.
func init() { blob.AddSupportedStorage("filesystem", filesystem.Options{}, newGuardedFolder) }

func newGuardedFolder(ctx context.Context, opt *filesystem.Options, create bool) (blob.Storage, error) {
	w, _ := ctx.Value(watchKey{}).(*watch)
	if w == nil {
		return nil, errors.New("a folder can only be opened with a watch")
	}
	st, err := filesystem.New(ctx, opt, create)
	if err != nil {
		return nil, err
	}
	return guardedFolder{st, w, opt.Path}, nil
}

// guardedFolder checks that the folder still holds the expected repository. If
// a disk drops out, its folder may be left behind empty. Kopia would carry on
// there, on another disk, and report a good backup.
type guardedFolder struct {
	blob.Storage
	w    *watch
	path string
}

// check gives up on the repository if it isn't there any more.
func (g guardedFolder) check(ctx context.Context) error {
	if g.w.dead.Err() == nil {
		id, err := repositoryID(ctx, Config{Path: g.path})
		if err != nil {
			g.w.kill(fmt.Errorf("%w: it disappeared while in use: %w", ErrTargetMissing, err))
		} else if id != g.w.id {
			g.w.kill(fmt.Errorf("%w: it changed while in use: %s", ErrWrongRepository, g.path))
		}
	}
	return context.Cause(g.w.dead)
}

// change runs f, which writes or deletes. The second check is for a disk that
// drops out between the first one and f: Kopia would then create the file in the
// folder left behind. One file can still end up there, but it isn't counted as
// backed up.
func (g guardedFolder) change(ctx context.Context, f func() error) error {
	if err := g.check(ctx); err != nil {
		return err
	}
	err := f()
	if lost := g.check(ctx); lost != nil {
		return lost
	}
	return err
}

func (g guardedFolder) PutBlob(ctx context.Context, id blob.ID, data blob.Bytes, opt blob.PutOptions) error {
	return g.change(ctx, func() error { return g.Storage.PutBlob(ctx, id, data, opt) })
}

func (g guardedFolder) DeleteBlob(ctx context.Context, id blob.ID) error {
	return g.change(ctx, func() error { return g.Storage.DeleteBlob(ctx, id) })
}

// ListBlobs also gives up if the folder can't be listed. It has been tried
// several times by then, and Kopia would go on for ever.
func (g guardedFolder) ListBlobs(ctx context.Context, prefix blob.ID, callback func(blob.Metadata) error) error {
	var stopped error
	err := g.Storage.ListBlobs(ctx, prefix, func(m blob.Metadata) error {
		stopped = callback(m)
		return stopped
	})
	if lost := g.check(ctx); lost != nil {
		return lost // even without an error: an empty folder lists as empty
	}
	if err != nil && stopped == nil && ctx.Err() == nil {
		g.w.kill(fmt.Errorf("listing the files in the repository: %w", err))
	}
	return err
}

func (g guardedFolder) GetBlob(ctx context.Context, id blob.ID, offset, length int64, out blob.OutputBuffer) error {
	return g.explain(ctx, g.Storage.GetBlob(ctx, id, offset, length, out))
}

func (g guardedFolder) GetMetadata(ctx context.Context, id blob.ID) (blob.Metadata, error) {
	m, err := g.Storage.GetMetadata(ctx, id)
	return m, g.explain(ctx, err)
}

// explain replaces an error about one file if the whole repository is gone.
func (g guardedFolder) explain(ctx context.Context, err error) error {
	if err != nil {
		if lost := g.check(ctx); lost != nil {
			return lost
		}
	}
	return err
}

// Contains reports whether path is folder or is somewhere inside it, even if
// path doesn't exist yet. It asks the system about each parent, so links and
// letter case don't fool it.
func Contains(folder, path string) bool {
	want, err := os.Stat(folder)
	if err != nil {
		return false // a missing folder has nothing in it
	}
	for {
		if real, err := filepath.EvalSymlinks(path); err == nil {
			path = real
		}
		if info, err := os.Stat(path); err == nil && os.SameFile(want, info) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}
