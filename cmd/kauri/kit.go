// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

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
	return useKit(kitFile, flags, func(ctx context.Context, r *repo.Repo) error {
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
		opt := repo.RestoreOptions{Overwrite: overwrite, ForSomeoneElse: forSomeoneElse()}
		if err := r.Restore(ctx, args[0], folder, opt); err != nil {
			return err
		}
		fmt.Printf("Restored to %s.\n", folder)
		return nil
	})
}

// useKit opens a kit's repository without the service. Ctrl+C cancels do.
func useKit(kitFile string, flags *targetFlags, do func(context.Context, *repo.Repo) error) error {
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
		return kit.Use(ctx, req.Target, req.Credentials, func(r *repo.Repo) error { return do(ctx, r) })
	})
	return kitAdvice(err, req.Target, req.Credentials.SMBUser)
}

// kitAdvice adds to an error what may help against it.
func kitAdvice(err error, target agent.Target, smbUser string) error {
	missing := errors.Is(err, repo.ErrTargetMissing)
	if strings.HasPrefix(target.Path, `\\`) && smbUser == "" && (missing || errors.Is(err, fs.ErrPermission)) {
		err = fmt.Errorf("%w\nIf that file share needs a login, %s", err,
			say("add --smb-user USER", "fill in the user name and password"))
	}
	if missing || errors.Is(err, repo.ErrNotARepository) || errors.Is(err, repo.ErrWrongRepository) {
		err = fmt.Errorf("%w\nIf the backups are somewhere else now, %s", err,
			say("say where, such as with --path FOLDER", "say where they are"))
	}
	if errors.As(err, new(x509.UnknownAuthorityError)) {
		err = fmt.Errorf("%w\nIf the storage server has its own certificate authority, %s", err,
			say("add --s3-ca FILE with its certificate", "choose the file with its certificate"))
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
		return fmt.Errorf("the kit was made on another system, where the backups were in %s: say where they are now%s", show(kit.Path),
			say(", with --path FOLDER", ""))
	default:
		t.path = kit.Path
	}
	return nil
}
