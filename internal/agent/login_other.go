// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

package agent

func newLogins() logins { return logins{share: func(string) string { return "" }} }
