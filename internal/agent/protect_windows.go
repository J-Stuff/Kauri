// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

// protect encrypts data so that only this computer can read it. A copy of the
// file, or of the disk without its Windows registry, is then no use. Any program
// on this computer could decrypt it, so the folder's permissions still matter.
func protect(data []byte) ([]byte, error) {
	return dpapi(data, func(in, out *windows.DataBlob) error {
		return windows.CryptProtectData(in, nil, nil, 0, nil, windows.CRYPTPROTECT_LOCAL_MACHINE|windows.CRYPTPROTECT_UI_FORBIDDEN, out)
	})
}

func unprotect(data []byte) ([]byte, error) {
	return dpapi(data, func(in, out *windows.DataBlob) error {
		return windows.CryptUnprotectData(in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, out)
	})
}

func dpapi(data []byte, call func(in, out *windows.DataBlob) error) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("no data")
	}
	var out windows.DataBlob
	if err := call(&windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data))) //nolint:errcheck // nothing to do about it
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}
