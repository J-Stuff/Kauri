// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"errors"
	"io"
	"os"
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

func (h hooked) PutBlob(ctx context.Context, id blob.ID, data blob.Bytes, opt blob.PutOptions) error {
	h.before()
	return h.Storage.PutBlob(ctx, id, data, opt)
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
		st, err := filesystem.New(ctx, &filesystem.Options{Path: path}, false)
		if err != nil {
			t.Fatal(err)
		}
		w := newWatch()
		w.id = id
		return guardedFolder{hooked{st, before, listErr}, w, path}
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
			g := open(t, path, id, func() {
				if err := errors.Join(os.Rename(path, path+".unplugged"), os.Mkdir(path, 0o700)); err != nil {
					t.Error(err)
				}
			}, nil)
			if err := use(g); !errors.Is(err, ErrTargetMissing) {
				t.Errorf("got %v, want ErrTargetMissing", err)
			}
			if g.w.dead.Err() == nil {
				t.Error("the repository can still be used")
			}
		})
		t.Run(name+" as another disk takes its place", func(t *testing.T) {
			path, id := newRepo(t)
			other, _ := newRepo(t)
			g := open(t, path, id, func() {
				if err := errors.Join(os.Rename(path, path+".unplugged"), os.Rename(other, path)); err != nil {
					t.Error(err)
				}
			}, nil)
			if err := use(g); !errors.Is(err, ErrWrongRepository) {
				t.Errorf("got %v, want ErrWrongRepository", err)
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
