// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCloudCheckTakesEveryPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("a", 200), strings.Repeat("b", 200))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	disk := filepath.VolumeName(dir)
	paths := []string{
		dir + `\f`,
		disk + `\` + dir[len(disk):] + `\f`, // as in D:\\file
		`\\?\` + dir + `\f`,
	}
	if os.Getenv("KAURI_TEST_VSS") != "" { // only administrators can use this share
		paths = append(paths, `\\localhost\`+strings.Replace(disk, ":", "$", 1)+dir[len(disk):]+`\f`)
	}
	for _, path := range paths {
		if a, err := readAttributes(path); err != nil || a.bits == 0 || a.onlineOnly(false) {
			t.Errorf("%s: %+v, %v", path, a, err)
		}
	}
}
