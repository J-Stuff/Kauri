// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/repo"
)

// kitNeedsAdmin is only changed by tests.
var kitNeedsAdmin = "yes"

// restoreWithKit lists the backups in a kit's repository, or restores one if
// args are its ID and a folder. It doesn't use the service, because the kit may
// be all that is left.
func restoreWithKit(kitFile string, flags *targetFlags, args []string, overwrite bool) error {
	if len(args) == 3 || len(args) == 0 && overwrite {
		return errUsage
	}
	// Restoring through the service needs them too. Without them, files also
	// couldn't be given back to their owners.
	if kitNeedsAdmin == "yes" && !isAdmin() {
		return errNotAdmin()
	}
	text, err := os.ReadFile(kitFile)
	if err != nil {
		return err
	}
	kit, err := agent.ReadKit(string(text))
	if err != nil {
		return fmt.Errorf("%s: %w", kitFile, err)
	}
	if err := flags.fillIn(kit.Target); err != nil {
		return err
	}
	req, err := flags.request("")
	if err != nil {
		return err
	}
	err = cancellable(func(ctx context.Context) error {
		return kit.Use(ctx, req.Target, req.Credentials, func(r *repo.Repo) error {
			if len(args) == 0 {
				list, err := r.Backups(ctx)
				if err != nil {
					return err
				}
				return printBackups(list)
			}
			folder, err := filepath.Abs(args[1])
			if err != nil {
				return err
			}
			if err := r.Restore(ctx, args[0], folder, repo.RestoreOptions{Overwrite: overwrite}); err != nil {
				return err
			}
			fmt.Printf("Restored to %s.\n", folder)
			return nil
		})
	})
	for _, elsewhere := range []error{repo.ErrTargetMissing, repo.ErrNotARepository, repo.ErrWrongRepository} {
		if errors.Is(err, elsewhere) {
			return fmt.Errorf("%w\nIf the backups are somewhere else now, say where, such as with --path FOLDER", err)
		}
	}
	return err
}

// fillIn uses the kit's target unless the flags name another.
func (t *targetFlags) fillIn(kit agent.Target) error {
	switch s3 := kit.S3; {
	case t.path != "" || t.s3.Endpoint != "" || t.s3.Bucket != "" || t.s3.Prefix != "":
	case s3 != nil:
		t.s3.Endpoint, t.s3.Bucket, t.s3.Prefix = s3.Endpoint, s3.Bucket, s3.Prefix
		if t.s3.Region == "" {
			t.s3.Region = s3.Region
		}
	case !filepath.IsAbs(kit.Path):
		return fmt.Errorf("the kit was made on another system, where the backups were in %s: say where they are now, with --path FOLDER", show(kit.Path))
	default:
		t.path = kit.Path
	}
	return nil
}
