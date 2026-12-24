// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

package elevate

import (
	"errors"
	"os"
	"testing"
)

// TestPkexec runs the installed kauri command through the real polkit.
func TestPkexec(t *testing.T) {
	approved := os.Getenv("KAURI_TEST_PKEXEC")
	if approved == "" {
		t.Skip("set KAURI_TEST_PKEXEC to yes or no, for what polkit will say, with kauri and kauri-gui installed and the service running")
	}
	r, err := Runner{Program: "/usr/bin/kauri"}.Run(t.Context(), Hooks{}, "status")
	if approved == "no" {
		if !errors.Is(err, ErrDeclined) {
			t.Errorf("got %+v, %v; want ErrDeclined", r, err)
		}
		return
	}
	if err != nil || r.Status == nil {
		t.Errorf("got %+v, %v", r, err)
	}
}
