// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

// Package smb logs in to Windows file shares.
package smb

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	mpr                       = windows.NewLazySystemDLL("mpr.dll")
	procWNetAddConnection2    = mpr.NewProc("WNetAddConnection2W")
	procWNetCancelConnection2 = mpr.NewProc("WNetCancelConnection2W")
)

const (
	resourceTypeDisk = 1
	connectTemporary = 4 // don't restore the connection at the next logon
)

// netResource is Windows's NETRESOURCEW.
type netResource struct {
	scope, kind, displayType, usage          uint32
	localName, remoteName, comment, provider *uint16
}

// Connect logs in to a share such as \\nas\backup. Call Disconnect when done:
// the login outlives this process, and other programs running as the same
// account may be able to use it. Windows allows one login for each server.
func Connect(share, user, password string) error {
	// Log out first, so that a login left by a crash can't stop Windows from
	// checking this password. This fails if there is none, or if it's in use.
	_ = Disconnect(share)

	var args [3]*uint16
	for i, s := range []string{share, user, password} {
		p, err := windows.UTF16PtrFromString(s)
		if err != nil {
			return fmt.Errorf("the share, user name or password has a null character")
		}
		args[i] = p
	}
	resource := netResource{kind: resourceTypeDisk, remoteName: args[0]}
	code, _, _ := procWNetAddConnection2.Call(uintptr(unsafe.Pointer(&resource)),
		uintptr(unsafe.Pointer(args[2])), uintptr(unsafe.Pointer(args[1])), connectTemporary)
	if code != 0 {
		return fmt.Errorf("logging in to %s: %w", share, windows.Errno(code))
	}
	return nil
}

// Disconnect logs out of a share. It fails if files on the share are open.
// Windows keeps the connection for a while after the last use, so this process
// can still read and write there for some seconds: don't rely on Disconnect to
// cut off access at once.
func Disconnect(share string) error {
	name, err := windows.UTF16PtrFromString(share)
	if err != nil {
		return fmt.Errorf("the share has a null character")
	}
	code, _, _ := procWNetCancelConnection2.Call(uintptr(unsafe.Pointer(name)), 0, 0)
	if code != 0 {
		return fmt.Errorf("logging out of %s: %w", share, windows.Errno(code))
	}
	return nil
}
