// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

package repo

func readAttributes(string) (attributes, error) { return attributes{}, nil }
