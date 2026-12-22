// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package volume

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mxk/go-vss"
	"golang.org/x/sys/windows"
)

func newSnapshots(dir string) (*snapshots, error) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return nil, fmt.Errorf("%w: only an administrator can make them", ErrNoSnapshots)
	}
	return &snapshots{
		dir: dir, id: randomID, pause: pause, limit: commandLimit,
		shadows: &shadows{create: createShadow, path: shadowPath, exists: shadowExists, remove: vss.Remove},
	}, nil
}

func createShadow(folder string) (string, error) {
	disk, _, err := vss.SplitVolume(folder)
	if err != nil {
		return "", err
	}
	id, err := vss.Create(disk)
	var code vss.CreateError
	if errors.As(err, &code) {
		switch code {
		case 3, 4: // volume not found or not supported, such as FAT
			return "", fmt.Errorf("%w: %w", ErrNoSnapshots, err)
		case 9:
			return "", errShadowBusy
		}
	}
	return id, err
}

func shadowPath(id, folder string) (string, error) {
	_, rest, err := vss.SplitVolume(folder)
	if err != nil {
		return "", err
	}
	copied, err := vss.Get(id)
	if err != nil {
		return "", err
	}
	if copied.DeviceObject == "" {
		return "", fmt.Errorf("the shadow copy %s has no device", id)
	}
	return filepath.Join(copied.DeviceObject, rest), nil
}

func shadowExists(id string) (bool, error) {
	list, err := vss.List("")
	return slices.ContainsFunc(list, func(c *vss.ShadowCopy) bool { return strings.EqualFold(c.ID, id) }), err
}
