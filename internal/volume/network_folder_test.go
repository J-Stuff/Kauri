// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package volume

import "testing"

func TestOnNetwork(t *testing.T) {
	for path, want := range map[string]bool{
		`\\nas\backup\docs`:       true,
		`\\?\UNC\nas\backup\docs`: true,
		`C:\Users\me`:             false,
		`\\?\C:\Users\me`:         false,
		`\\?\Volume{1b2c}\docs`:   false,
		`\\.\C:\docs`:             false,
		`/home/me`:                false,
	} {
		if got := onNetwork(path); got != want {
			t.Errorf("onNetwork(%s) = %v", path, got)
		}
	}
}
