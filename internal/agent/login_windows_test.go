// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/j-stuff/kauri/internal/smb"
	"golang.org/x/sys/windows"
)

// The same share as in the internal/smb tests, through the agent.
func TestWindowsFileShare(t *testing.T) {
	share := os.Getenv("KAURI_TEST_SMB_SHARE")
	if share == "" {
		t.Skip("KAURI_TEST_SMB_SHARE is not set")
	}
	cred := Credentials{SMBUser: os.Getenv("KAURI_TEST_SMB_USER"), SMBPassword: os.Getenv("KAURI_TEST_SMB_PASSWORD")}
	ctx := context.Background()
	a := newAgent(t, t.TempDir())

	logout, err := a.logins.login(Target{Path: share + `\x`}, cred)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(share, "agent-")
	logout()
	if err != nil {
		t.Fatal(err)
	}
	target := Target{Path: dir}

	wrong := cred
	wrong.SMBPassword += "x"
	_, err = a.CreateRepository(ctx, "nas", target, wrong)
	if !errors.Is(err, windows.ERROR_LOGON_FAILURE) && !errors.Is(err, windows.ERROR_INVALID_PASSWORD) {
		t.Fatalf("a wrong password: %v", err)
	}
	roundTrip(t, a, target, cred)
	if err := smb.Disconnect(share); !errors.Is(err, windows.ERROR_NOT_CONNECTED) {
		t.Errorf("logging out again after the restore: %v, want an error that nobody is logged in", err)
	}
}
