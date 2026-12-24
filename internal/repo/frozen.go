// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"path"
	"path/filepath"
	"slices"
	"sync"

	"github.com/j-stuff/kauri/internal/volume"
	"github.com/kopia/kopia/fs"
	"github.com/kopia/kopia/fs/localfs"
)

// frozenDir is a folder in a snapshot. What the snapshot doesn't have is read
// from the real folder instead.
type frozenDir struct {
	fs.Directory
	snap *volume.Snapshot
	rel  string // from the source folder
	name string
	live *liveFolders
	in   *reading
}

// liveFolders collects what was read without a snapshot.
type liveFolders struct {
	mu   sync.Mutex
	list []string
}

func (l *liveFolders) add(rel string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !slices.Contains(l.list, rel) {
		l.list = append(l.list, rel)
	}
}

// paths returns the full paths, for people to read.
func (l *liveFolders) paths(source string) (list []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, rel := range l.list {
		list = append(list, filepath.Join(source, filepath.FromSlash(rel)))
	}
	return list
}

func openFrozen(snap *volume.Snapshot, name string, in *reading) (frozenDir, error) {
	dir, err := openDir(snap.Path, in, false)
	return frozenDir{Directory: dir, snap: snap, name: name, live: new(liveFolders), in: in}, err
}

// Name is the real folder's name, which the snapshot's may differ from.
func (d frozenDir) Name() string { return d.name }

func (d frozenDir) Child(ctx context.Context, name string) (fs.Entry, error) {
	e, err := d.Directory.Child(ctx, name)
	if err != nil {
		return nil, err
	}
	return d.child(e), nil
}

func (d frozenDir) Iterate(ctx context.Context) (fs.DirectoryIterator, error) {
	it, err := d.Directory.Iterate(ctx)
	if err != nil {
		return nil, err
	}
	return childIterator{it, d.child}, nil
}

// childIterator replaces each entry by what child returns for it.
type childIterator struct {
	fs.DirectoryIterator
	child func(fs.Entry) fs.Entry
}

func (it childIterator) Next(ctx context.Context) (fs.Entry, error) {
	e, err := it.DirectoryIterator.Next(ctx)
	if e == nil || err != nil {
		return nil, err
	}
	return it.child(e), nil
}

func (d frozenDir) child(e fs.Entry) fs.Entry {
	rel := path.Join(d.rel, e.Name())
	if real := d.snap.Live(rel); real != "" {
		now, err := localfs.NewEntry(real)
		if err != nil {
			return missing{e, err}
		}
		switch now := d.in.entry(now, rel, true, nil).(type) {
		case fs.Directory:
			return liveDir{now, d.live, rel}
		case fs.File:
			return liveFile{now, d.live, rel}
		}
		return now
	}
	if dir, ok := e.(fs.Directory); ok {
		return frozenDir{dir, d.snap, rel, e.Name(), d.live, d.in}
	}
	return e
}

// liveDir and liveFile take note when they're read. Until then they may still be
// excluded.
type liveDir struct {
	fs.Directory
	live *liveFolders
	rel  string
}

func (d liveDir) Iterate(ctx context.Context) (fs.DirectoryIterator, error) {
	d.live.add(d.rel)
	return d.Directory.Iterate(ctx)
}

type liveFile struct {
	fs.File
	live *liveFolders
	rel  string
}

func (f liveFile) Open(ctx context.Context) (fs.Reader, error) {
	f.live.add(f.rel)
	return f.File.Open(ctx)
}

// missing is something that couldn't be read. Kopia lists it as a problem.
type missing struct {
	fs.Entry
	err error
}

func (m missing) ErrorInfo() error { return m.err }
