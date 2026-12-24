// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Other systems and WSL can make such files on a disk or file share. Windows looks
// for notes instead, unless the path starts with \\?\.
func TestNamesThatWindowsChangesAreLeftOutAndNamed(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "notes"), []byte("notes"))
	names := []string{"alone.", "notes ", "notes."}
	for _, name := range names {
		if err := os.WriteFile(`\\?\`+src+`\`+name, []byte("other"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(`\\?\` + src + `\` + name) }) // RemoveAll can't
	}
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	b := backup(t, r, src)
	var got []string
	for _, p := range b.Problems {
		got = append(got, p.Path)
	}
	if strings.Join(got, "|") != strings.Join(names, "|") || b.ProblemCount != len(names) || b.Files != 1 {
		t.Errorf("backup = %+v, want one file, and problems with %q", b, names)
	}
}
