// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// Kopia can't store junctions and other unusual links, and by default leaves
// them out without a word.
func TestUnsupportedLinkIsReported(t *testing.T) {
	t.Parallel()
	src := filepath.Join(t.TempDir(), "s")
	write(t, filepath.Join(src, "ok.txt"), []byte("ok"))
	link := filepath.Join(src, "junction")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, t.TempDir()).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v\n%s", err, out)
	}
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	b := backup(t, r, src)
	if b.Files != 1 || b.ProblemCount != 1 || len(b.Problems) != 1 || b.Problems[0].Path != "junction" {
		t.Errorf("backup = %+v, want ok.txt backed up and one problem for the junction", b)
	}
}
