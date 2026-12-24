// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package api

import (
	"context"
	"errors"
	"io/fs"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func wellKnown(t *testing.T, kind windows.WELL_KNOWN_SID_TYPE) *windows.SID {
	t.Helper()
	sid, err := windows.CreateWellKnownSid(kind)
	if err != nil {
		t.Fatal(err)
	}
	return sid
}

// testGroup returns a group that administrators are in, elevated or not.
func testGroup(t *testing.T) *windows.SID { return wellKnown(t, windows.WinBuiltinUsersSid) }

// withoutGroups calls do as the current user, but with some groups only counting
// against them. That is what Windows does with Administrators until a program
// is elevated.
func withoutGroups(t *testing.T, do func(), groups ...*windows.SID) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var process, limited, thread windows.Token
	err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY, &process)
	if err != nil {
		t.Fatal(err)
	}
	defer process.Close()
	var off []windows.SIDAndAttributes
	for _, g := range groups {
		off = append(off, windows.SIDAndAttributes{Sid: g})
	}
	const disableMaxPrivilege = 1
	ok, _, err := windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken").Call(
		uintptr(process), disableMaxPrivilege, uintptr(len(off)), uintptr(unsafe.Pointer(&off[0])),
		0, 0, 0, 0, uintptr(unsafe.Pointer(&limited)))
	if ok == 0 {
		t.Fatal(err)
	}
	defer limited.Close()
	err = windows.DuplicateTokenEx(limited, windows.TOKEN_QUERY|windows.TOKEN_IMPERSONATE, nil,
		windows.SecurityImpersonation, windows.TokenImpersonation, &thread)
	if err != nil {
		t.Fatal(err)
	}
	defer thread.Close()
	if err := windows.SetThreadToken(nil, thread); err != nil {
		t.Fatal(err)
	}
	defer windows.RevertToSelf() //nolint:errcheck // the thread isn't used again if it fails
	do()
}

func TestMembersPipeIsForTheGroupOnly(t *testing.T) {
	ctx := context.Background()
	address := testAddress(t)
	serveMembers(t, address)
	admins, users := wellKnown(t, windows.WinBuiltinAdministratorsSid), testGroup(t)
	connect := func(address string) error {
		conn, err := dial(ctx, address)
		if err == nil {
			conn.Close()
		}
		return err
	}

	withoutGroups(t, func() {
		if err := connect(membersAddress(address)); err != nil {
			t.Errorf("a member can't connect: %v", err)
		}
		if err := connect(address); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("a member at the administrators' pipe: %v, want access denied", err)
		}
		// A second end of the same pipe would get some of the other members'
		// requests.
		name, err := windows.UTF16PtrFromString(membersAddress(address))
		if err != nil {
			t.Fatal(err)
		}
		h, err := windows.CreateNamedPipe(name, windows.PIPE_ACCESS_DUPLEX, windows.PIPE_TYPE_BYTE,
			windows.PIPE_UNLIMITED_INSTANCES, 4096, 4096, 0, nil)
		if err == nil {
			windows.CloseHandle(h) //nolint:errcheck // the test has failed already
		}
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Errorf("a member taking over the pipe: %v, want access denied", err)
		}
	}, admins)
	withoutGroups(t, func() {
		if err := connect(membersAddress(address)); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("someone outside the group: %v, want access denied", err)
		}
	}, admins, users)
}

func TestFindGroup(t *testing.T) {
	// A group of the whole network, or of Windows itself, isn't Kauri's.
	if sid, err := findGroup("Administrators"); !errors.Is(err, ErrNoGroup) {
		t.Errorf("findGroup(Administrators) = %v, %v, want ErrNoGroup", sid, err)
	}
	name, err := windows.ComputerName()
	if err != nil || strings.ContainsAny(name, `\/`) {
		t.Errorf("the computer's name is %q, %v", name, err)
	}
}
