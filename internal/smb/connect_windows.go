// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

// Package smb logs in to Windows file shares.
package smb

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procWNetAddConnection2 = windows.NewLazySystemDLL("mpr.dll").NewProc("WNetAddConnection2W")

const (
	resourceTypeDisk = 1
	connectTemporary = 4 // don't restore the connection at the next logon
)

// netResource is Windows's NETRESOURCEW.
type netResource struct {
	scope, kind, displayType, usage          uint32
	localName, remoteName, comment, provider *uint16
}

// Connect logs in to a share such as \\nas\backup. The login lasts until the
// service or user session ends, and Windows allows only one for each server.
func Connect(share, user, password string) error {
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
