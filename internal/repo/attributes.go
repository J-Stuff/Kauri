// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

// attributes are those of a file or folder on Windows. Elsewhere they are zero.
type attributes struct {
	bits uint32
	tag  uint32 // says which program made it, if it's a reparse point
}

const (
	reparsePoint       = 0x400
	offline            = 0x1000
	recallOnOpen       = 0x40000
	recallOnDataAccess = 0x400000

	// nameSurrogate is set in the tag of a link to something else.
	nameSurrogate = 0x20000000
)

// attributesOf doesn't open the file, which could download it. Tests replace it.
var attributesOf = readAttributes

// onlineOnly says that a file's contents, or the list of what is in a folder,
// aren't all on this computer.
func (a attributes) onlineOnly(folder bool) bool {
	if a.bits&(recallOnOpen|recallOnDataAccess) != 0 {
		return true
	}
	// Some programs, such as Dropbox, only set these. Neither says enough alone:
	// any program can mark a file as offline, and files that a cloud program
	// downloaded are still reparse points.
	const both = offline | reparsePoint
	return !folder && a.bits&both == both
}
