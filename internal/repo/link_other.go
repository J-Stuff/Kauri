// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

package repo

import (
	"os"
	"time"

	"golang.org/x/sys/unix"
)

func symlink(at *os.Root, target, name string) error { return at.Symlink(target, name) }

// setLinkTime sets the time of a link, not of what it leads to.
func setLinkTime(at *os.Root, name string, t time.Time) error {
	folder, err := at.Open(".")
	if err != nil {
		return err
	}
	defer folder.Close() //nolint:errcheck // nothing is written to it
	ts, err := unix.TimeToTimespec(t)
	if err != nil {
		return err
	}
	return unix.UtimesNanoAt(int(folder.Fd()), name, []unix.Timespec{ts, ts}, unix.AT_SYMLINK_NOFOLLOW)
}
