// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Windows can hide from a program that a cloud service has a file, and then the
// file looks ordinary until reading it starts a download. This turns that off for
// Kauri. Windows versions without the function don't hide it.
func init() {
	const exposePlaceholders = 2
	f := windows.NewLazySystemDLL("ntdll.dll").NewProc("RtlSetProcessPlaceholderCompatibilityMode")
	if f.Find() == nil {
		_, _, _ = f.Call(exposePlaceholders)
	}
}

func readAttributes(path string) (attributes, error) {
	// Without the prefix, older versions of Windows refuse long paths. With it,
	// Windows refuses the D:\\file that Kopia makes for a file in a disk's top folder.
	full := filepath.Clean(path)
	if !strings.HasPrefix(full, `\\`) {
		full = `\\?\` + full
	} else if !strings.HasPrefix(full, `\\?\`) {
		full = `\\?\UNC\` + full[2:]
	}
	name, err := windows.UTF16PtrFromString(full)
	if err != nil {
		return attributes{}, err
	}
	// This reads the list of the folder that the file is in. Only that list has
	// the tag and FILE_ATTRIBUTE_RECALL_ON_OPEN.
	var found windows.Win32finddata
	h, err := windows.FindFirstFile(name, &found)
	if err != nil {
		return attributes{}, &os.PathError{Op: "looking up", Path: path, Err: err}
	}
	_ = windows.FindClose(h)
	a := attributes{bits: found.FileAttributes}
	if a.bits&reparsePoint != 0 {
		a.tag = found.Reserved0
	}
	return a, nil
}
