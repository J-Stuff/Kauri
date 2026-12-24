// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/kopia/kopia/fs"
	"github.com/kopia/kopia/fs/localfs"
)

// pretended has a func() (attributes, error) for each path that a test wants to
// have other attributes.
var pretended sync.Map

func init() {
	attributesOf = func(path string) (attributes, error) {
		if f, ok := pretended.Load(path); ok {
			return f.(func() (attributes, error))()
		}
		return readAttributes(path)
	}
}

func pretend(t *testing.T, path string, f func() (attributes, error)) {
	t.Helper()
	real, err := filepath.EvalSymlinks(path) // a backup uses this path
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, real} { // but a snapshot, the first
		pretended.Store(p, f)
		t.Cleanup(func() { pretended.Delete(p) })
	}
}

// PretendOnlineOnly makes a file or folder look as if only a cloud service has it.
func PretendOnlineOnly(t *testing.T, path string) {
	pretend(t, path, func() (attributes, error) { return attributes{bits: recallOnDataAccess}, nil })
}

// PretendUnreadable makes a file fail to open.
func PretendUnreadable(t *testing.T, path string, err error) {
	pretend(t, path, func() (attributes, error) { return attributes{}, err })
}

// OnOpen calls f, if it isn't nil, before a file is opened.
func OnOpen(t *testing.T, path string, f func()) {
	pretend(t, path, func() (attributes, error) {
		if f != nil {
			f()
		}
		return attributes{}, nil
	})
}

// irregular is how Kopia sees an entry with a tag it doesn't know.
type irregular struct{ fs.Entry }

func (e irregular) Mode() os.FileMode { return e.Entry.Mode() | os.ModeIrregular }
func (irregular) ErrorInfo() error    { return fs.ErrUnknown }

// ReadPlaceholders returns the files in dir with their contents, reading dir and
// everything in it as placeholders of a cloud program.
func ReadPlaceholders(dir string) (files []string, err error) {
	ctx := context.Background()
	const cloudTag = 0x9000601A
	var read func(at, rel string) error
	read = func(at, rel string) error {
		pretended.Store(at, func() (attributes, error) { return attributes{bits: reparsePoint, tag: cloudTag}, nil })
		defer pretended.Delete(at)
		e, err := localfs.NewEntry(at)
		if err != nil {
			return err
		}
		switch e := new(reading).entry(irregular{e}, rel, true, nil).(type) {
		case fs.Directory:
			if e.Mode()&os.ModeType != os.ModeDir {
				return os.ErrInvalid
			}
			return fs.IterateEntries(ctx, e, func(_ context.Context, e fs.Entry) error {
				return read(e.LocalFilesystemPath(), path.Join(rel, e.Name()))
			})
		case fs.File:
			if e.Mode()&os.ModeType != 0 {
				return os.ErrInvalid
			}
			r, err := e.Open(ctx)
			if err != nil {
				return err
			}
			defer r.Close()
			data, err := io.ReadAll(r)
			files = append(files, rel+"="+string(data))
			return err
		}
		return fs.ErrUnknown
	}
	err = read(dir, "")
	slices.Sort(files) // a folder is listed in no fixed order
	return files, err
}

// OpenSource opens a file as a backup does. changed says afterwards whether the
// backup would name it as changed.
func OpenSource(path string, live bool) (f io.ReadCloser, changed func() bool, err error) {
	e, err := localfs.NewEntry(path)
	if err != nil {
		return nil, nil, err
	}
	in := new(reading)
	f, err = in.entry(e, "f", live, nil).(fs.File).Open(context.Background())
	return f, func() bool { return len(in.changed) > 0 }, err
}

type renamed struct {
	fs.Entry
	name string
}

func (e renamed) Name() string { return e.name }

// ProblemWithName returns why a file with this name would be left out of a backup.
// Not every system can make a file with such a name.
func ProblemWithName(path, name string) error {
	e, err := localfs.NewEntry(path)
	if err != nil {
		return err
	}
	if e, ok := new(reading).entry(renamed{e, name}, name, true, nil).(fs.ErrorEntry); ok {
		return e.ErrorInfo()
	}
	return nil
}
