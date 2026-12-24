// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kopia/kopia/repo/blob"
	"github.com/kopia/kopia/repo/blob/filesystem"

	"github.com/j-stuff/kauri/internal/recoverykey"
)

// hooked is a folder where something happens just before a call to it, too late
// for a check made beforehand.
type hooked struct {
	blob.Storage
	before  func()
	listErr error
}

func (h hooked) DeleteBlob(ctx context.Context, id blob.ID) error {
	h.before()
	return h.Storage.DeleteBlob(ctx, id)
}

func (h hooked) ListBlobs(ctx context.Context, prefix blob.ID, callback func(blob.Metadata) error) error {
	h.before()
	if h.listErr != nil {
		return h.listErr
	}
	return h.Storage.ListBlobs(ctx, prefix, callback)
}

type text string

type textReader struct{ *strings.Reader }

func (textReader) Close() error { return nil }

func (s text) Length() int                        { return len(s) }
func (s text) Reader() io.ReadSeekCloser          { return textReader{strings.NewReader(string(s))} }
func (s text) WriteTo(w io.Writer) (int64, error) { return strings.NewReader(string(s)).WriteTo(w) }

// unplug moves the folder away. Windows can refuse that while Kauri has the
// folder open to write in it, and then unplug returns false.
func unplug(t *testing.T, path string) bool {
	err := os.Rename(path, path+".unplugged")
	if err != nil && runtime.GOOS != "windows" {
		t.Error(err)
	}
	return err == nil
}

// These are moments that TestTargetThatDisappears can't hit on purpose.
func TestGuardedFolder(t *testing.T) {
	ctx := context.Background()
	key, err := recoverykey.Generate()
	if err != nil {
		t.Fatal(err)
	}
	newRepo := func(t *testing.T) (path, id string) {
		path = t.TempDir()
		id, err := Create(ctx, Config{Path: path, StateDir: t.TempDir()}, key)
		if err != nil {
			t.Fatal(err)
		}
		return path, id
	}
	list := func(g guardedFolder) error {
		return g.ListBlobs(ctx, "", func(blob.Metadata) error { return nil })
	}
	uses := map[string]func(guardedFolder) error{
		"delete": func(g guardedFolder) error { return g.DeleteBlob(ctx, "p123") },
		"list":   list,
		"write": func(g guardedFolder) error {
			return g.PutBlob(ctx, "p123", text("data"), blob.PutOptions{})
		},
	}
	open := func(t *testing.T, path, id string, before func(), listErr error) guardedFolder {
		w := newWatch()
		w.id = id
		st, err := newGuardedFolder(withWatch(ctx, w), &filesystem.Options{Path: path}, false)
		if err != nil {
			t.Fatal(err)
		}
		g := st.(guardedFolder)
		g.Storage = hooked{g.Storage, before, listErr}
		afterCheck = before
		t.Cleanup(func() { afterCheck = func() {} })
		return g
	}

	for name, use := range uses {
		t.Run(name+" with nothing wrong", func(t *testing.T) {
			path, id := newRepo(t)
			g := open(t, path, id, func() {}, nil)
			if err := use(g); err != nil || g.w.dead.Err() != nil {
				t.Errorf("got %v, given up: %v", err, g.w.dead.Err())
			}
		})
		t.Run(name+" as the disk drops out", func(t *testing.T) {
			path, id := newRepo(t)
			stays := false
			g := open(t, path, id, func() {
				if stays = !unplug(t, path); !stays {
					if err := os.Mkdir(path, 0o700); err != nil {
						t.Error(err)
					}
				}
			}, nil)
			err := use(g)
			if stays {
				if err != nil {
					t.Errorf("got %v, but the folder never went away", err)
				}
				return
			}
			if !errors.Is(err, ErrTargetMissing) {
				t.Errorf("got %v, want ErrTargetMissing", err)
			}
			if g.w.dead.Err() == nil {
				t.Error("the repository can still be used")
			}
			if left, err := os.ReadDir(path); err != nil || len(left) > 0 {
				t.Errorf("the folder left behind has %v in it, %v", left, err)
			}
		})
		t.Run(name+" as another disk takes its place", func(t *testing.T) {
			path, id := newRepo(t)
			other, _ := newRepo(t)
			stays := false
			g := open(t, path, id, func() {
				if stays = !unplug(t, path); !stays {
					if err := os.Rename(other, path); err != nil {
						t.Error(err)
					}
				}
			}, nil)
			err := use(g)
			if stays {
				if err != nil {
					t.Errorf("got %v, but the folder never went away", err)
				}
				return
			}
			if !errors.Is(err, ErrWrongRepository) {
				t.Errorf("got %v, want ErrWrongRepository", err)
			}
			if _, err := os.Stat(filepath.Join(path, "p")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("something was written to the other repository: %v", err)
			}
		})
	}

	// Kopia would try again for ever.
	t.Run("a listing that fails", func(t *testing.T) {
		path, id := newRepo(t)
		broken := errors.New("disk error")
		g := open(t, path, id, func() {}, broken)
		if err := list(g); !errors.Is(err, broken) {
			t.Errorf("got %v, want the disk error", err)
		}
		if g.w.dead.Err() == nil {
			t.Error("didn't give up")
		}
	})
	t.Run("a listing that its caller stops", func(t *testing.T) {
		path, id := newRepo(t)
		g := open(t, path, id, func() {}, nil)
		enough := errors.New("enough")
		if err := g.ListBlobs(ctx, "", func(blob.Metadata) error { return enough }); !errors.Is(err, enough) {
			t.Errorf("got %v, want the caller's own error", err)
		}
		if g.w.dead.Err() != nil {
			t.Error("gave up on a repository that works")
		}
	})
}
