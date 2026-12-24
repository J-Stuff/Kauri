// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf16"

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
var ErrNotAKit = errors.New("this isn't a complete recovery kit (if you do have the key, " +
	"\"kauri repo connect\" works without the rest of the kit)")

// ErrLeftBehind means that temporary files are still there. They can hold the
// login for the backups, but never the recovery key.
var ErrLeftBehind = errors.New("temporary files that can hold the login for the backups couldn't be deleted")

// The lines of kitTemplate. Mail programs add "> " and spaces before them, start
// new lines where there is a space, and turn addresses into links.
var (
	kitKey      = kitLine(`Recovery key:[>\s]+(\S.*?)`)
	kitID       = kitLine(`Repository ID:[>\s]+([0-9a-f]+)`)
	kitLocation = kitLine(`Location:[>\s]+(\S.*?)`)
	kitEndpoint = kitLine(`Location:[>\s]+` + kitS3 + `[>\s]+(\S+)(?: <\S+>)?`)
	kitBucket   = kitLine(`bucket ([^\s,]+)(?:,[>\s]+folder (.+?))?`)
	kitRegion   = regexp.MustCompile(`\s--region=(\S+)`)
)

const kitS3 = "S3 storage at"

func kitLine(pattern string) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^[> \t]*` + pattern + `[ \t\r]*$`)
}

// ReadKit reads the text of a recovery kit.
func ReadKit(text string) (SavedKit, error) {
	text = strings.ReplaceAll(decodeText(text), "\u00a0", " ")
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
	if !strings.HasPrefix(location[1], kitS3) {
		kit.Target.Path = location[1]
		return kit, nil
	}
	endpoint, bucket := only(kitEndpoint), only(kitBucket)
	if endpoint == nil || bucket == nil {
		return SavedKit{}, ErrNotAKit
	}
	kit.Target.S3 = &S3Target{Endpoint: endpoint[1], Bucket: bucket[1], Prefix: bucket[2]}
	if region := only(kitRegion); region != nil {
		kit.Target.S3.Region = region[1]
	}
	return kit, nil
}

// decodeText turns UTF-16, which some Windows programs save, into UTF-8.
func decodeText(s string) string {
	var order binary.ByteOrder
	switch {
	case strings.HasPrefix(s, "\xff\xfe"):
		order = binary.LittleEndian
	case strings.HasPrefix(s, "\xfe\xff"):
		order = binary.BigEndian
	default:
		return s
	}
	var units []uint16
	for b := []byte(s[2:]); len(b) >= 2; b = b[2:] {
		units = append(units, order.Uint16(b))
	}
	return string(utf16.Decode(units))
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
	defer func() {
		if left := os.RemoveAll(temp); left != nil {
			err = errors.Join(err, fmt.Errorf("%w: %w", ErrLeftBehind, left))
		}
	}()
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
