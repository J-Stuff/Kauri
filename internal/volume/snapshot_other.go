// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !linux

package volume

// On Windows, the repository layer uses the Volume Shadow Copy Service.
func newSnapshots(string) (*snapshots, error) { return nil, ErrNoSnapshots }
