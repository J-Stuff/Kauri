// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

package api

import (
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"syscall"
	"testing"
)

// testGroup returns one of the current user's groups, other than the one that
// new files get, if there is one.
func testGroup(t *testing.T) int {
	t.Helper()
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range groups {
		if g != os.Getgid() {
			return g
		}
	}
	return os.Getgid()
}

func TestFindGroup(t *testing.T) {
	g, err := user.LookupGroupId("0")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := findGroup(g.Name); err != nil || got != 0 {
		t.Errorf("findGroup(%s) = %d, %v, want 0", g.Name, got, err)
	}
}

func checkShared(t *testing.T, path string, mode fs.FileMode, group int) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st := info.Sys().(*syscall.Stat_t); info.Mode() != mode || int(st.Uid) != os.Geteuid() || int(st.Gid) != group {
		t.Errorf("%s: mode %v, user %d, group %d; want %v and group %d", path, info.Mode(), st.Uid, st.Gid, mode, group)
	}
}

func TestMembersSocketIsForTheGroupOnly(t *testing.T) {
	address := testAddress(t)
	group := testGroup(t)
	for range 2 { // the second time, the folder is still there
		l, err := listenMembers(address, group)
		if err != nil {
			t.Fatal(err)
		}
		socket := membersAddress(address)
		if filepath.Dir(socket) == filepath.Dir(address) {
			t.Fatal("both sockets are in one folder")
		}
		checkShared(t, filepath.Dir(socket), fs.ModeDir|0o750, group)
		checkShared(t, socket, fs.ModeSocket|0o660, group)
		l.Close()
	}
}

func TestMembersSocketRefusesAnotherKindOfFolder(t *testing.T) {
	for name, prepare := range map[string]func(dir string) error{
		"open to all": func(dir string) error {
			if err := os.Mkdir(dir, 0o700); err != nil {
				return err
			}
			return os.Chmod(dir, 0o777)
		},
		"link": func(dir string) error { return os.Symlink(t.TempDir(), dir) },
		"file": func(dir string) error { return os.WriteFile(dir, nil, 0o600) },
	} {
		address := testAddress(t)
		if err := prepare(filepath.Dir(membersAddress(address))); err != nil {
			t.Fatal(err)
		}
		if l, err := listenMembers(address, testGroup(t)); err == nil {
			l.Close()
			t.Errorf("%s: it was used", name)
		}
	}
}
