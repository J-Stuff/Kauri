// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import "context"

// Identify returns the ID of the repository at a target. It only reads. Anyone
// who can write to the target can change the ID, so use it only when a person
// is adding an existing repository, and check the recovery key with Open.
func Identify(ctx context.Context, cfg Config) (string, error) {
	if err := cfg.check(); err != nil {
		return "", err
	}
	return repositoryID(ctx, cfg)
}
