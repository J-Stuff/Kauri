// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/kopia/kopia/fs"
	"github.com/kopia/kopia/snapshot/restore"
)

// newOutput says how files are written to dest. A file that replaces another one
// is written under another name first, and stored on the disk before it takes the
// old one's place. That costs far too much time for every file of a restore into
// an empty folder, which has nothing to lose: wholeFiles is enough there.
func newOutput(dest string, empty bool, opt RestoreOptions) *restore.FilesystemOutput {
	return &restore.FilesystemOutput{
		TargetPath:           dest,
		OverwriteDirectories: opt.Overwrite,
		OverwriteFiles:       opt.Overwrite,
		OverwriteSymlinks:    opt.Overwrite,
		WriteFilesAtomically: !empty,
		SkipOwners:           os.Geteuid() != 0, // only root can give files away
	}
}

// wholeFiles removes a file that couldn't be restored completely. Kopia gives a
// file its full size before it writes the contents, so half a file looks whole.
type wholeFiles struct {
	restore.Output
	dir string
}

func (w wholeFiles) WriteFile(ctx context.Context, rel string, f fs.File, progress restore.FileWriteProgress) error {
	p := filepath.Join(w.dir, filepath.FromSlash(rel))
	_, statErr := os.Lstat(p)
	err := w.Output.WriteFile(ctx, rel, f, progress)
	if err != nil && errors.Is(statErr, os.ErrNotExist) { // else it isn't ours
		if rmErr := os.Remove(p); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return errors.Join(err, fmt.Errorf("%s is incomplete: %w", p, rmErr))
		}
	}
	return err
}
