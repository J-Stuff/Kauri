// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

package api

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

// MembersGroup is the name of the group.
const MembersGroup = "kauri"

// findGroup returns the ID of a group.
func findGroup(name string) (int, error) {
	g, err := user.LookupGroup(name)
	if err != nil {
		if errors.As(err, new(user.UnknownGroupError)) {
			return 0, ErrNoGroup
		}
		return 0, err
	}
	return strconv.Atoi(g.Gid)
}

// membersAddress is in a folder of its own, because the folder is what keeps
// others out: /run/kauri-members/kauri.sock.
func membersAddress(address string) string {
	return filepath.Join(filepath.Dir(address)+"-members", filepath.Base(address))
}

func listenMembers(address string, group int) (net.Listener, error) {
	address = membersAddress(address)
	dir := filepath.Dir(address)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || int(st.Uid) != os.Geteuid() || info.Mode().Perm()&0o027 != 0 {
		return nil, fmt.Errorf("%s isn't a folder that only Kauri can change", dir)
	}
	l, err := listenSocket(address)
	if err != nil {
		return nil, err
	}
	// The folder comes last, so that nobody gets in before the socket is ready.
	for _, err := range []error{
		os.Chown(address, -1, group), os.Chmod(address, 0o660),
		os.Chown(dir, -1, group), os.Chmod(dir, 0o750),
	} {
		if err != nil {
			l.Close()
			return nil, err
		}
	}
	return l, nil
}
