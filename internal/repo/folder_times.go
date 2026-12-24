// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sync"
	"time"

	"github.com/kopia/kopia/fs"
	kopia "github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/restore"
)

// folderTimes gives restored folders their own modified time. A backup holds
// that time, but Kopia replaces it with the newest time found inside the folder
// when it lists the parent. So this reads the parent's list itself.
type folderTimes struct {
	restore.Output
	rep kopia.Repository

	mu    sync.Mutex
	times map[string]time.Time // by path in the backup, until the folder is done
}

func newFolderTimes(out restore.Output, rep kopia.Repository, root *snapshot.DirEntry) *folderTimes {
	return &folderTimes{Output: out, rep: rep, times: map[string]time.Time{"": root.ModTime.ToTime()}}
}

// BeginDirectory notes the times of the folders in dir. Kopia calls it before it
// starts on any of them.
func (f *folderTimes) BeginDirectory(ctx context.Context, rel string, dir fs.Directory) error {
	if err := f.Output.BeginDirectory(ctx, rel, dir); err != nil {
		return err
	}
	de, ok := dir.(snapshot.HasDirEntry)
	if !ok {
		return errors.New("a folder in the backup has no details")
	}
	r, err := f.rep.OpenObject(ctx, de.DirEntry().ObjectID)
	if err != nil {
		return fmt.Errorf("reading folder %q from the backup: %w", rel, err)
	}
	defer r.Close() //nolint:errcheck // only read from

	var list snapshot.DirManifest
	if err := json.NewDecoder(r).Decode(&list); err != nil {
		return fmt.Errorf("reading folder %q from the backup: %w", rel, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, e := range list.Entries {
		if e.Type == snapshot.EntryTypeDirectory {
			f.times[path.Join(rel, e.Name)] = e.ModTime.ToTime()
		}
	}
	return nil
}

// FinishDirectory sets the folder's details once everything in it is restored.
func (f *folderTimes) FinishDirectory(ctx context.Context, rel string, dir fs.Directory) error {
	f.mu.Lock()
	mtime, ok := f.times[rel]
	delete(f.times, rel)
	f.mu.Unlock()
	if ok {
		dir = datedFolder{dir, mtime}
	}
	return f.Output.FinishDirectory(ctx, rel, dir)
}

type datedFolder struct {
	fs.Directory
	mtime time.Time
}

func (d datedFolder) ModTime() time.Time { return d.mtime }
