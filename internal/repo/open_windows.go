// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"os"

	"github.com/kopia/kopia/fs"
)

// openLive opens a file or folder that Kopia found.
//
// shortcut: it doesn't check whether a user has put a link in the place of one of
// its folders meanwhile. Shadow copies don't have the problem.
func openLive(_ context.Context, e fs.Entry) (*os.File, error) {
	return os.Open(e.LocalFilesystemPath())
}
