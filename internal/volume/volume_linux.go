// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package volume

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

const byUUID = "/dev/disk/by-uuid"

// Identify returns the place of a folder that exists.
func Identify(path string) (Place, error) {
	device, folder, err := locate(path)
	if err != nil {
		return Place{}, err
	}
	links, err := os.ReadDir(byUUID)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Place{}, err
	}
	for _, l := range links {
		if resolve(filepath.Join(byUUID, l.Name())) == device {
			return Place{Volume: l.Name(), Folder: folder}, nil
		}
	}
	return Place{}, nil
}

// Find returns the path that the place has now.
func (p Place) Find() (string, error) {
	device, err := filepath.EvalSymlinks(filepath.Join(byUUID, filepath.Base(p.Volume)))
	if err != nil {
		return "", ErrOffline
	}
	m, err := current()
	if err != nil {
		return "", err
	}
	if path := m.find(device, p.Folder); path != "" {
		return path, nil
	}
	return "", ErrOffline
}

// OnSystemVolume reports whether a folder is on the same file system as /.
func OnSystemVolume(path string) bool {
	device, _, err := locate(path)
	system, _, err2 := locate("/")
	return err == nil && err2 == nil && device == system
}

func locate(path string) (device, folder string, err error) {
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", "", err
	}
	m, err := current()
	if err != nil {
		return "", "", err
	}
	device, folder = m.locate(path)
	return device, folder, nil
}

func current() (mounts, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m, err := parseMounts(f)
	for i := range m {
		// The same disk can be /dev/mapper/backup here and /dev/dm-0 elsewhere.
		m[i].device = resolve(m[i].device)
	}
	return m, err
}

// resolve follows links to a device. Other names, such as //nas/backup, stay.
func resolve(device string) string {
	if !filepath.IsAbs(device) || filepath.Dir(device) == "/" {
		return device
	}
	if real, err := filepath.EvalSymlinks(device); err == nil {
		return real
	}
	return device
}
