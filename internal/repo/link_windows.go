// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

// symlink makes a link. Windows has separate links for files and for folders, and
// the wrong one doesn't work.
func symlink(at *os.Root, target, name string) error {
	to := filepath.FromSlash(target)
	if to != "" && !filepath.IsAbs(to) && to[0] != '\\' {
		to = filepath.Join(at.Name(), to)
	}
	if st, err := os.Stat(to); err != nil || !st.IsDir() {
		return at.Symlink(target, name)
	}
	// shortcut: at only makes a link to a folder that is inside at. This goes by
	// the path instead, so someone who swaps at for another folder right now gets
	// a link to a folder there. Making the link by handle would close that gap.
	open, err := at.Stat(".")
	if err != nil {
		return err
	}
	if there, err := os.Stat(at.Name()); err != nil {
		return err
	} else if !os.SameFile(open, there) {
		return errInItsPlace
	}
	return os.Symlink(target, filepath.Join(at.Name(), name))
}

// setLinkTime sets the time of a link, not of what it leads to.
func setLinkTime(at *os.Root, name string, t time.Time) error {
	p, err := windows.UTF16PtrFromString(filepath.Join(at.Name(), name))
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.FILE_WRITE_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h) //nolint:errcheck // nothing is written to it
	ft := windows.NsecToFiletime(t.UnixNano())
	return windows.SetFileTime(h, nil, &ft, &ft)
}
