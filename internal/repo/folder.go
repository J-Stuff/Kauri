// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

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
	// Kopia reads its layout file when it first needs it, and writes one if it's
	// missing. Have it do that here, between two checks, and not in a folder left
	// behind later. The first keeps it from writing to another folder, and the
	// second from using the layout of one.
	g := guardedFolder{w: w, path: opt.Path}
	if err := g.check(ctx); err != nil {
		return nil, err
	}
	if err := checkLayout(opt.Path); err != nil {
		return nil, err
	}
	st, err := filesystem.New(ctx, opt, create)
	if err != nil {
		return nil, err
	}
	files, ok := st.(dividedFolder)
	if !ok {
		return nil, fmt.Errorf("%T doesn't say where its files are", st)
	}
	g.Storage, g.files = st, files
	_, err = g.fileOf(ctx, "p")
	if lost := g.check(ctx); lost != nil {
		return nil, lost
	}
	if err != nil {
		return nil, err
	}
	return g, nil
}

// dividedFolder is a folder whose files Kopia divides over smaller ones.
type dividedFolder interface {
	GetShardedPathAndFilePath(context.Context, blob.ID) (dir, file string, err error)
}

// guardedFolder checks that the folder still holds the expected repository. If
// a disk drops out, its folder may be left behind empty. Kopia would carry on
// there, on another disk, and report a good backup.
type guardedFolder struct {
	blob.Storage
	w     *watch
	path  string
	files dividedFolder
}

// afterCheck lets a test do something between the check and the writing.
var afterCheck = func() {}

// check gives up on the repository if it isn't there any more.
func (g guardedFolder) check(ctx context.Context) error {
	return g.verify(func() (string, error) { return repositoryID(ctx, Config{Path: g.path}) })
}

func (g guardedFolder) verify(readID func() (string, error)) error {
	if g.w.dead.Err() == nil {
		id, err := readID()
		if err != nil {
			g.w.kill(fmt.Errorf("%w: it disappeared while in use: %w", ErrTargetMissing, err))
		} else if id != g.w.id {
			g.w.kill(fmt.Errorf("%w: it changed while in use: %s", ErrWrongRepository, g.path))
		}
	}
	return context.Cause(g.w.dead)
}

// PutBlob does what Kopia's own does, except that it can't write to another
// disk. Kopia opens the folder by its path for each step, so if the disk drops
// out after the check, it creates the file in the folder left behind. Here the
// folder stays open from the check until the file is written.
func (g guardedFolder) PutBlob(ctx context.Context, id blob.ID, data blob.Bytes, opt blob.PutOptions) error {
	if opt.HasRetentionOptions() || opt.DoNotRecreate {
		return blob.ErrUnsupportedPutBlobOption
	}
	path, err := g.fileOf(ctx, id)
	if err != nil {
		return err
	}
	if err := g.try(ctx, 3, func(root *os.Root) error { return g.write(root, path, data) }); err != nil {
		return err
	}
	full := filepath.Join(g.path, path)
	if t := opt.SetModTime; !t.IsZero() {
		if err := os.Chtimes(full, t, t); err != nil {
			return err
		}
	}
	if opt.GetModTime != nil {
		info, err := os.Stat(full)
		if err != nil {
			return err
		}
		*opt.GetModTime = info.ModTime()
	}
	return nil
}

// fileOf returns the path of a blob's file in the repository's folder.
func (g guardedFolder) fileOf(ctx context.Context, id blob.ID) (string, error) {
	_, file, err := g.files.GetShardedPathAndFilePath(ctx, id)
	if err != nil {
		return "", err
	}
	return filepath.Rel(g.path, filepath.FromSlash(file))
}

// mayPass reports whether trying again can help, for example because another
// program had the file open.
func mayPass(err error) bool {
	var p *fs.PathError
	var l *os.LinkError
	return (errors.As(err, &p) || errors.As(err, &l)) &&
		!errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrExist)
}

// try opens the folder and changes something in it, up to a number of times.
func (g guardedFolder) try(ctx context.Context, attempts int, change func(*os.Root) error) error {
	var err error
	for i := 1; ; i++ {
		err = g.change(change)
		if err == nil || i == attempts || g.w.dead.Err() != nil || !mayPass(err) {
			break
		}
		select {
		case <-time.After(time.Duration(i) * 200 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if lost := g.check(ctx); lost != nil {
		return lost // the disk that was changed is gone
	}
	return err
}

// change opens the folder and calls change if it holds the expected repository.
// Whatever happens to the disk after that, root is still the same folder.
func (g guardedFolder) change(change func(root *os.Root) error) error {
	root, err := os.OpenRoot(g.path)
	if errors.Is(err, fs.ErrNotExist) {
		err = fmt.Errorf("%w: %s", ErrTargetMissing, g.path)
	}
	if err == nil {
		defer root.Close()
	}
	lost := g.verify(func() (string, error) {
		if err != nil {
			return "", err
		}
		data, err := readFolderFormat(root)
		if err != nil {
			return "", err
		}
		return parseID(data)
	})
	if lost != nil {
		return lost
	}
	afterCheck()
	return change(root)
}

// write stores a file in the folder.
func (g guardedFolder) write(root *os.Root, path string, data blob.Bytes) error {
	temp := path + ".tmp." + strings.ToLower(rand.Text()) // Kopia ignores names without .f at the end
	f, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrNotExist) {
		if err := root.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		f, err = root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	}
	if err != nil {
		return err
	}
	_, err = data.WriteTo(f)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		// By path, which not every file server can do otherwise. That's safe: only
		// the right disk has the temporary file.
		err = os.Rename(filepath.Join(g.path, temp), filepath.Join(g.path, path))
	}
	if err != nil {
		root.Remove(temp)
	}
	return err
}

// DeleteBlob is like PutBlob: another repository can have a file with the same
// name. Kopia tries ten times too.
func (g guardedFolder) DeleteBlob(ctx context.Context, id blob.ID) error {
	path, err := g.fileOf(ctx, id)
	if err != nil {
		return err
	}
	return g.try(ctx, 10, func(root *os.Root) error {
		if err := root.Remove(path); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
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
