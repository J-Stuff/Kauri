// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package window

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/privatedir"
)

// KitFile is where a recovery kit will be saved. It's made before the
// repository, so that a place that can't be used is found out while there is
// nothing to lose.
type KitFile struct {
	file  *os.File
	saved bool
}

// NewKitFile creates the file. It never replaces one, which could be the only
// kit of another repository. backups is where that kit's backups will be.
func NewKitFile(path string, backups Place) (*KitFile, error) {
	if err := fullPath("the recovery kit", path); err != nil {
		return nil, err
	}
	if inside, err := filepath.Rel(backups.Path, path); backups.Path != "" && err == nil && filepath.IsLocal(inside) {
		return nil, errors.New("the recovery kit can't be in the folder with the backups: whoever finds that folder could read them")
	}
	file, err := privatedir.CreateFile(path)
	if errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("%s already exists, and could be the only recovery kit of other backups: choose another name", Show(path))
	}
	if err != nil {
		return nil, fmt.Errorf("the recovery kit can't be saved there: %w", err)
	}
	return &KitFile{file: file}, nil
}

// Path is where the file is.
func (k *KitFile) Path() string { return k.file.Name() }

// Save writes the kit.
func (k *KitFile) Save(kit agent.Kit) error {
	_, err := io.WriteString(k.file, kit.Text)
	if err == nil {
		err = k.file.Sync()
	}
	if err != nil {
		return fmt.Errorf("the recovery kit wasn't saved: %w", err)
	}
	k.saved = true
	return nil
}

// Saved reports whether the kit is in the file.
func (k *KitFile) Saved() bool { return k.saved }

// Close is needed whether or not there was a kit. Without one it removes the
// file.
func (k *KitFile) Close() error {
	err := k.file.Close()
	if !k.saved {
		err = errors.Join(err, os.Remove(k.file.Name()))
	}
	return err
}

// OpenKit reads a saved kit, and returns where it says that the backups are.
func OpenKit(path string) (Place, error) {
	f, err := os.Open(path)
	if err != nil {
		return Place{}, err
	}
	defer f.Close()
	const most = 1 << 20 // a kit is much shorter
	text, err := io.ReadAll(io.LimitReader(f, most))
	if err != nil {
		return Place{}, err
	}
	kit, err := agent.ReadKit(string(text))
	if err != nil {
		return Place{}, fmt.Errorf("%s: %w", Show(filepath.Base(path)), err)
	}
	return Place{Path: strings.TrimSpace(kit.Target.Path), S3: kit.Target.S3}, nil
}
