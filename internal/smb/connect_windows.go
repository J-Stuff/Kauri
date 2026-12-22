// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

// Package smb logs in to Windows file shares.
package smb

// Connect logs in to a share such as \\nas\backup. The login lasts until the
// service or user session ends, and Windows allows only one for each server.
func Connect(share, user, password string) error {
	return nil // not written yet
}
