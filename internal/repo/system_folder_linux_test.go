// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"errors"
	"testing"

	"github.com/j-stuff/kauri/internal/repo"
)

func TestSystemFoldersAreRefused(t *testing.T) {
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	for _, source := range []string{"/", "/proc", "/sys/kernel"} {
		if _, err := r.Backup(context.Background(), source, repo.BackupOptions{}); !errors.Is(err, repo.ErrSystemFolder) {
			t.Errorf("%s: %v", source, err)
		}
	}
}
