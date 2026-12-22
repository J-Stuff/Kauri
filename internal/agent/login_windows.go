// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"path/filepath"
	"strings"

	"github.com/j-stuff/kauri/internal/smb"
)

func newLogins() logins {
	return logins{share: shareOf, connect: smb.Connect, disconnect: smb.Disconnect}
}

// shareOf returns \\nas\backup for \\nas\backup\kauri.
func shareOf(path string) string {
	if v := filepath.VolumeName(path); strings.HasPrefix(v, `\\`) {
		return v
	}
	return ""
}
