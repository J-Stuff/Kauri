// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !linux && !windows

package volume

// Identify recognizes no disks on this system.
func Identify(string) (Place, error) { return Place{}, nil }

// Find returns the path that the place has now.
func (Place) Find() (string, error) { return "", ErrOffline }

// OnSystemVolume can't tell on this system.
func OnSystemVolume(string) bool { return false }
