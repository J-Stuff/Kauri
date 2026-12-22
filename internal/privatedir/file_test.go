// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package privatedir

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestCreateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kit.txt")
	f, err := CreateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("key"); err != nil {
		t.Error(err)
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		t.Error(err)
	}
	checkPrivateFile(t, path)
	if f, err := CreateFile(path); !errors.Is(err, fs.ErrExist) {
		t.Errorf("creating it again gave %v, %v", f, err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "key" {
		t.Errorf("the file has %q, %v", got, err)
	}
}
