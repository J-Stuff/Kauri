// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package volume

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Identify returns the place of a folder that exists.
func Identify(path string) (Place, error) {
	volume, point, err := volumeOf(path)
	if err != nil || volume == "" {
		return Place{}, err
	}
	folder, err := filepath.Rel(point, path)
	if err != nil {
		return Place{}, err
	}
	return Place{Volume: volume, Folder: folder}, nil
}

// Find returns the path that the place has now.
func (p Place) Find() (string, error) {
	name, err := windows.UTF16PtrFromString(p.Volume)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, 1024)
	for {
		var n uint32
		err := windows.GetVolumePathNamesForVolumeName(name, &buf[0], uint32(len(buf)), &n)
		if errors.Is(err, windows.ERROR_MORE_DATA) && int(n) > len(buf) {
			buf = make([]uint16, n)
			continue
		}
		if err != nil {
			return "", ErrOffline // Windows doesn't know this disk right now
		}
		// The first of a list. It's empty for a disk without a letter or folder.
		if point := windows.UTF16ToString(buf); point != "" {
			return filepath.Join(point, p.Folder), nil
		}
		return "", ErrOffline
	}
}

// OnSystemVolume reports whether a folder is on the disk that Windows is on.
func OnSystemVolume(path string) bool {
	volume, _, err := volumeOf(path)
	system, _, err2 := volumeOf(os.Getenv("SystemRoot"))
	return err == nil && err2 == nil && volume != "" && strings.EqualFold(volume, system)
}

// volumeOf returns the name of the volume a path is on, such as
// \\?\Volume{GUID}\, and where that is mounted. The name is empty for a network
// folder.
func volumeOf(path string) (volume, point string, err error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", "", err
	}
	buf := make([]uint16, max(len(path)+2, windows.MAX_PATH+1))
	if err := windows.GetVolumePathName(name, &buf[0], uint32(len(buf))); err != nil {
		return "", "", &os.PathError{Op: "GetVolumePathName", Path: path, Err: err}
	}
	point = windows.UTF16ToString(buf)
	guid := make([]uint16, 64) // it's 49 characters long
	if err := windows.GetVolumeNameForVolumeMountPoint(&buf[0], &guid[0], uint32(len(guid))); err != nil {
		return "", point, nil
	}
	return windows.UTF16ToString(guid), point, nil
}
