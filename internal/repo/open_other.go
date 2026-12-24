//go:build unix && !linux

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import "os"

func openNoLinks(path string, flags int) (*os.File, error) { return os.OpenFile(path, flags, 0) }
