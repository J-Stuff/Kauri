// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !linux && !windows

package volume

func newSnapshots(string) (*snapshots, error) { return nil, ErrNoSnapshots }
