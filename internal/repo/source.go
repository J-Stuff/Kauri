// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/kopia/kopia/fs"
	"github.com/kopia/kopia/fs/localfs"
	"github.com/kopia/kopia/fs/virtualfs"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/upload"
)

// firstFew is how many files a backup's result names.
const firstFew = 10

var (
	errOnlineOnly = errors.New("it is only online: a cloud service has it, but this computer doesn't")
	errReserved   = errors.New("can't back up names that end in " + localfs.ShallowEntrySuffix + ", which the backup format uses itself")
	errNotUTF8    = errors.New("can't back up this name: it isn't valid UTF-8, so a restore would give it another name")
)

// reading takes note of what happens while the files of one backup are read.
type reading struct {
	upload.NullUploadProgress

	mu       sync.Mutex
	changed  map[string]bool
	online   []string
	problems []Problem
}

// Error is called by Kopia for everything that it leaves out.
func (r *reading) Error(path string, err error, _ bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if errors.Is(err, errOnlineOnly) {
		r.online = append(r.online, path)
	} else {
		r.problems = append(r.problems, Problem{Path: path, Message: err.Error()})
	}
}

func (r *reading) hasChanged(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.changed == nil {
		r.changed = map[string]bool{}
	}
	r.changed[path] = true
}

// describe adds the notes to a backup.
func (r *reading) describe(b *Backup) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var changed []string
	for path := range r.changed {
		changed = append(changed, path)
	}
	b.Changed, b.OnlineOnly = somePaths(changed), somePaths(r.online)
	slices.SortFunc(r.problems, func(a, b Problem) int { return strings.Compare(a.Path, b.Path) })
	b.Problems = r.problems[:min(len(r.problems), firstFew)]
}

func somePaths(list []string) Paths {
	slices.Sort(list)
	return Paths{Count: len(list), First: list[:min(len(list), firstFew)]}
}

// openDir opens a folder to back up. in is told about what is read from it. live
// says that programs can change its files meanwhile.
func openDir(dir string, in *reading, live bool) (fs.Directory, error) {
	var e fs.Entry
	e, err := localfs.Directory(dir)
	if err != nil {
		// Kopia doesn't take a cloud program's folder for one.
		var other error
		if e, other = localfs.NewEntry(dir); other != nil {
			return nil, err
		}
	}
	switch e := in.entry(e, "", live).(type) {
	case fs.Directory:
		return e, nil
	case missing:
		return nil, fmt.Errorf("%s: %w", dir, e.err)
	}
	return nil, err
}

// entry returns e in a form that never downloads anything and that takes notes.
// rel is its path from the source folder on.
func (r *reading) entry(e fs.Entry, rel string, live bool) fs.Entry {
	if isReserved(e) {
		return missing{reserved{e}, errReserved}
	}
	if !utf8.ValidString(e.Name()) {
		return missing{e, errNotUTF8}
	}
	switch e := localPlaceholder(e).(type) {
	case fs.Directory:
		return sourceDir{e, r, rel, live}
	case fs.File:
		return sourceFile{e, r, rel, live}
	default:
		return e
	}
}

// reserved is something whose name has the ending that Kopia uses for files of its
// own. Kopia cuts that off, and takes the contents for its own too.
type reserved struct{ fs.Entry }

func (e reserved) Name() string { return e.Entry.Name() + localfs.ShallowEntrySuffix }

func isReserved(e fs.Entry) bool {
	switch e.(type) {
	case snapshot.HasDirEntryOrNil:
		return true
	case fs.ErrorEntry: // links, for one: then only the missing ending shows it
		path := e.LocalFilesystemPath()
		if _, err := os.Lstat(path); !errors.Is(err, iofs.ErrNotExist) {
			return false
		}
		_, err := os.Lstat(path + localfs.ShallowEntrySuffix)
		return err == nil
	}
	return false
}

type sourceDir struct {
	fs.Directory
	in   *reading
	rel  string
	live bool
}

func (d sourceDir) child(e fs.Entry) fs.Entry {
	return d.in.entry(e, path.Join(d.rel, e.Name()), d.live)
}

func (d sourceDir) Child(ctx context.Context, name string) (fs.Entry, error) {
	e, err := d.Directory.Child(ctx, name)
	if err != nil {
		return nil, err
	}
	return d.child(e), nil
}

func (d sourceDir) Iterate(ctx context.Context) (fs.DirectoryIterator, error) {
	// Windows can't tell this for the top folder of a disk, which is never one.
	if a, err := attributesOf(d.LocalFilesystemPath()); err == nil && a.onlineOnly(true) {
		return nil, errOnlineOnly
	}
	if d.live {
		dir, err := openLive(ctx, d)
		if err != nil {
			return nil, err
		}
		return childIterator{&listing{dir: dir}, d.child}, nil
	}
	it, err := d.Directory.Iterate(ctx)
	if err != nil {
		return nil, err
	}
	return childIterator{it, d.child}, nil
}

type sourceFile struct {
	fs.File
	in   *reading
	rel  string
	live bool
}

// Open fails if the contents are only online. Kopia doesn't call it for a file that
// has the same size and time as in the last backup: that one keeps its contents.
func (f sourceFile) Open(ctx context.Context) (fs.Reader, error) {
	a, err := attributesOf(f.LocalFilesystemPath())
	if err != nil {
		return nil, err
	}
	if a.onlineOnly(false) {
		return nil, errOnlineOnly
	}
	if !f.live {
		return f.File.Open(ctx)
	}
	opened, err := openLive(ctx, f)
	if err != nil {
		return nil, err
	}
	return &liveReader{Reader: sourceReader{opened, f}, opened: opened, file: f}, nil
}

type sourceReader struct {
	*os.File
	entry fs.Entry
}

func (r sourceReader) Entry() (fs.Entry, error) { return r.entry, nil }

// liveReader checks at the end whether the file is still as it was when the
// backup came across it. Kopia opens a big file several times, so its parts have
// to match each other too.
type liveReader struct {
	fs.Reader
	opened *os.File
	file   sourceFile
	failed bool
}

func (r *liveReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.failed = r.failed || err != nil && !errors.Is(err, io.EOF)
	return n, err
}

func (r *liveReader) Close() error {
	if !r.failed { // or else it's left out
		now, err := r.opened.Stat()
		if err != nil || now.Size() != r.file.Size() || !now.ModTime().Equal(r.file.ModTime()) {
			r.file.in.hasChanged(r.file.rel)
		}
	}
	return r.Reader.Close()
}

// localPlaceholder returns an ordinary file or folder for one that a cloud program
// made. Those have a tag, also if they are on this computer, and Kopia leaves out
// everything with a tag. Links to something else also have one, and stay as is.
func localPlaceholder(e fs.Entry) fs.Entry {
	if e.Mode()&os.ModeIrregular == 0 {
		return e
	}
	a, err := attributesOf(e.LocalFilesystemPath())
	if err != nil || a.tag == 0 || a.tag&nameSurrogate != 0 {
		return e
	}
	if e.IsDir() {
		return placeholderDir{e}
	}
	return placeholderFile{e}
}

type placeholderFile struct{ fs.Entry }

func (f placeholderFile) Mode() os.FileMode { return f.Entry.Mode() &^ os.ModeIrregular }

func (f placeholderFile) Open(context.Context) (fs.Reader, error) {
	// If the tag means something else than expected, Windows refuses this.
	r, err := os.Open(f.LocalFilesystemPath())
	if err != nil {
		return nil, err
	}
	return sourceReader{r, f}, nil
}

type placeholderDir struct{ fs.Entry }

func (d placeholderDir) Mode() os.FileMode                { return d.Entry.Mode() &^ os.ModeIrregular }
func (d placeholderDir) Size() int64                      { return 0 }
func (d placeholderDir) SupportsMultipleIterations() bool { return true }

func (d placeholderDir) Child(_ context.Context, name string) (fs.Entry, error) {
	e, err := localfs.NewEntry(filepath.Join(d.LocalFilesystemPath(), name))
	if errors.Is(err, iofs.ErrNotExist) {
		return nil, fs.ErrEntryNotFound
	}
	return e, err
}

func (d placeholderDir) Iterate(ctx context.Context) (fs.DirectoryIterator, error) {
	dir, err := os.Open(d.LocalFilesystemPath())
	if err != nil {
		return nil, err
	}
	return &listing{dir: dir}, nil
}

// listing lists an open folder.
type listing struct {
	dir  *os.File
	next []os.DirEntry
}

func (l *listing) Next(context.Context) (fs.Entry, error) {
	for {
		if len(l.next) == 0 {
			var err error
			if l.next, err = l.dir.ReadDir(100); len(l.next) == 0 {
				if errors.Is(err, io.EOF) {
					err = nil
				}
				return nil, err
			}
		}
		found := l.next[0]
		l.next = l.next[1:]
		e, err := localfs.NewEntry(filepath.Join(l.dir.Name(), found.Name()))
		if errors.Is(err, iofs.ErrNotExist) {
			continue // deleted meanwhile
		}
		if err != nil {
			e = missing{virtualfs.NewStaticDirectory(found.Name(), nil), err}
		}
		return e, nil
	}
}

func (l *listing) Close() { l.dir.Close() }
