// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/j-stuff/kauri/internal/repo"
)

// TestStockKopiaRestoresKauriBackup proves that a user who has lost Kauri can
// still restore with the official kopia tool, the target and the key. Set
// KAURI_STOCK_KOPIA to the tool's path to run it.
func TestStockKopiaRestoresKauriBackup(t *testing.T) {
	t.Parallel()
	tool := os.Getenv("KAURI_STOCK_KOPIA")
	if tool == "" {
		t.Skip("KAURI_STOCK_KOPIA is not set")
	}
	ctx := context.Background()
	src := sourceTree(t)
	cfg, id := createRepo(t)
	r, err := repo.Open(ctx, cfg, id, testKey)
	if err != nil {
		t.Fatal(err)
	}
	b := backup(t, r, src)
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}

	state := t.TempDir()
	kopia := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(tool, append(args,
			"--config-file="+filepath.Join(state, "kopia.config"),
			"--log-dir="+filepath.Join(state, "logs"))...)
		cmd.Env = append(os.Environ(), "KOPIA_PASSWORD="+testKey.Reveal(), "KOPIA_CHECK_FOR_UPDATES=false",
			"KOPIA_CACHE_DIRECTORY="+filepath.Join(state, "cache"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("kopia %s: %v\n%s", args[0], err, out)
		}
		return string(out)
	}
	kopia("repository", "connect", "filesystem", "--path="+cfg.Path)
	if list := kopia("snapshot", "list", "--all", "--show-identical"); !strings.Contains(list, src) {
		t.Errorf("kopia doesn't list the backup of %s:\n%s", src, list)
	}
	dest := filepath.Join(t.TempDir(), "restored")
	kopia("snapshot", "restore", b.ID, dest)
	assertSameTree(t, src, dest)
	kopia("snapshot", "verify", "--verify-files-percent=100")
}
