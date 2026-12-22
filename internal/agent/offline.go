// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/j-stuff/kauri/internal/privatedir"
	"github.com/j-stuff/kauri/internal/recoverykey"
	"github.com/j-stuff/kauri/internal/repo"
)

// SavedKit is what a recovery kit says. With it, backups can be restored on a
// computer that has nothing else.
type SavedKit struct {
	ID     string
	Target Target // where the repository was; without a certificate authority
	key    recoverykey.Key
}

// ErrNotAKit means that a text isn't one complete recovery kit.
var ErrNotAKit = errors.New("this isn't a complete recovery kit")

// The lines of kitTemplate. Mail programs add "> " and spaces before them.
var (
	kitKey      = kitLine(`Recovery key:\s+(\S.*?)`)
	kitID       = kitLine(`Repository ID:\s+([0-9a-f]+)`)
	kitLocation = kitLine(`Location:\s+(\S.*?)`)
	kitEndpoint = regexp.MustCompile(`^S3 storage at (\S+)$`)
	kitBucket   = kitLine(`bucket ([^\s,]+)(?:, folder (.+?))?`)
	kitRegion   = kitLine(`kopia repository connect s3 .*--region=(\S+).*?`)
)

func kitLine(pattern string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^[> \t]*` + pattern + `[ \t\r]*$`)
}

// ReadKit reads the text of a recovery kit.
func ReadKit(text string) (SavedKit, error) {
	// Two kits in one text could be mixed up.
	only := func(line *regexp.Regexp) []string {
		if found := line.FindAllStringSubmatch(text, 2); len(found) == 1 {
			return found[0]
		}
		return nil
	}
	key, id, location := only(kitKey), only(kitID), only(kitLocation)
	if key == nil || id == nil || location == nil {
		return SavedKit{}, ErrNotAKit
	}
	kit := SavedKit{ID: id[1]}
	var err error
	if kit.key, err = recoverykey.Parse(key[1]); err != nil {
		return SavedKit{}, fmt.Errorf("%w: its recovery key: %w", ErrNotAKit, err)
	}
	endpoint := kitEndpoint.FindStringSubmatch(location[1])
	if endpoint == nil {
		kit.Target.Path = location[1]
		return kit, nil
	}
	bucket := only(kitBucket)
	if bucket == nil {
		return SavedKit{}, ErrNotAKit
	}
	kit.Target.S3 = &S3Target{Endpoint: endpoint[1], Bucket: bucket[1], Prefix: bucket[2]}
	if region := only(kitRegion); region != nil {
		kit.Target.S3.Region = region[1]
	}
	return kit, nil
}

// Use opens the kit's repository at target, runs use with it and closes it
// again. It never writes to the target, and needs neither the service nor its
// settings.
func (k SavedKit) Use(ctx context.Context, target Target, cred Credentials, use func(*repo.Repo) error) (err error) {
	logins := newLogins()
	logout, err := logins.login(target, cred)
	if err != nil {
		return err
	}
	defer logout()
	temp, err := os.MkdirTemp("", "kauri-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(temp)) }()
	// The S3 credentials are written to it.
	private := filepath.Join(temp, "private")
	if err := privatedir.Make(private); err != nil {
		return err
	}
	cfg := repoConfig(target, cred, private)
	cfg.ReadOnly = true
	opened, err := repo.Open(ctx, cfg, k.ID, k.key)
	if err != nil {
		return err
	}
	return errors.Join(use(opened), opened.Close(ctx))
}
