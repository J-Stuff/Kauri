// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

// Package privatedir makes folders and files that ordinary users can't look into, for
// keys and for the socket that controls the service.
package privatedir

import (
	"fmt"
	"os"
	"syscall"
)

// CreateFile creates a file that only the current user can open. It never
// replaces one that is already there.
func CreateFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

// Make creates a folder that only the current user can use. It accepts one that
// is already there if it is just as private, and refuses it otherwise.
func Make(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", path)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%s belongs to another user", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("other users can get into %s: its mode is %04o, but it must be 0700", path, info.Mode().Perm())
	}
	return nil
}
