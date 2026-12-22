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
	cfg, id := createRepo(t)
	stockKopiaRestores(t, cfg, id, nil, "filesystem", "--path="+cfg.Path)
}

// The same with S3, where the user also needs the storage credentials and, for
// a private certificate authority, its certificate.
func TestStockKopiaRestoresKauriBackupFromS3(t *testing.T) {
	t.Parallel()
	s := s3ForTest(t)
	cfg, id := s.createRepo(t)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	write(t, ca, s.ca)
	stockKopiaRestores(t, cfg, id,
		[]string{"AWS_ACCESS_KEY_ID=" + s.accessKey, "AWS_SECRET_ACCESS_KEY=" + s.secretKey},
		"s3", "--endpoint="+s.addr, "--bucket="+cfg.S3.Bucket, "--prefix=kauri/", "--root-ca-pem-path="+ca)
}

// stockKopiaRestores backs up with Kauri, then restores with only the official
// tool, which finds the repository with the connect arguments.
func stockKopiaRestores(t *testing.T, cfg repo.Config, id string, env []string, connect ...string) {
	t.Helper()
	kopia := stockKopia(t, env, connect...)
	ctx := context.Background()
	src := sourceTree(t)
	r, err := repo.Open(ctx, cfg, id, testKey)
	if err != nil {
		t.Fatal(err)
	}
	b := backup(t, r, src)
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}

	if list := kopia("snapshot", "list", "--all", "--show-identical"); !strings.Contains(list, src) {
		t.Errorf("kopia doesn't list the backup of %s:\n%s", src, list)
	}
	dest := filepath.Join(t.TempDir(), "restored")
	kopia("snapshot", "restore", b.ID, dest)
	assertSameTreeFromKopia(t, src, dest)
	kopia("snapshot", "verify", "--verify-files-percent=100")
}

func TestStockKopiaRestoresAfterPruneAndMaintenance(t *testing.T) {
	t.Parallel()
	cfg, id, src, kept := prunedRepo(t)
	kopia := stockKopia(t, nil, "filesystem", "--path="+cfg.Path)
	if err := openRepo(t, cfg, id).Maintain(context.Background()); err != nil {
		t.Fatal(err)
	}
	reclaim(t, cfg, id)

	dest := filepath.Join(t.TempDir(), "restored")
	kopia("snapshot", "restore", kept.ID, dest)
	assertSameTreeFromKopia(t, src, dest)
	kopia("snapshot", "verify", "--verify-files-percent=100")
}

// assertSameTreeFromKopia ignores folder times: the kopia tool gives a restored
// folder the time of the newest thing in it, not the one stored in the backup.
func assertSameTreeFromKopia(t *testing.T, want, got string) {
	t.Helper()
	compareTrees(t, want, got, false)
}

// stockKopia connects the official tool to a repository that already exists,
// and returns a function that runs it.
func stockKopia(t *testing.T, env []string, connect ...string) func(args ...string) string {
	t.Helper()
	tool := os.Getenv("KAURI_STOCK_KOPIA")
	if tool == "" {
		t.Skip("KAURI_STOCK_KOPIA is not set")
	}
	state := t.TempDir()
	kopia := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(tool, append(args,
			"--config-file="+filepath.Join(state, "kopia.config"),
			"--log-dir="+filepath.Join(state, "logs"))...)
		cmd.Env = append(os.Environ(), "KOPIA_PASSWORD="+testKey.Reveal(), "KOPIA_CHECK_FOR_UPDATES=false",
			"KOPIA_CACHE_DIRECTORY="+filepath.Join(state, "cache"))
		cmd.Env = append(cmd.Env, env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("kopia %s: %v\n%s", args[0], err, out)
		}
		return string(out)
	}
	kopia(append([]string{"repository", "connect"}, connect...)...)
	return kopia
}
