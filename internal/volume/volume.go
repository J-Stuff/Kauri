// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

// Package volume recognizes a disk that comes back under another drive letter or
// mount point.
package volume

import "errors"

// ErrOffline means that a disk isn't connected, or isn't mounted.
var ErrOffline = errors.New("the disk isn't connected")

// Place is a folder on a disk, wherever that disk is mounted. The zero Place
// means that the disk can't be recognized: a network folder, for example.
type Place struct {
	Volume string `json:"volume"` // the system's lasting name for the disk
	Folder string `json:"folder"` // from the top of the disk
}
