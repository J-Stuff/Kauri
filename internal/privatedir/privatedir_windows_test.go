// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package privatedir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// These need an administrator prompt, which CI has.
func requireAdmin(t *testing.T) {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("not running as an administrator")
	}
}

func permissionsOf(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	return sd.String()
}

func setOwner(t *testing.T, path string, owner *windows.SID) {
	t.Helper()
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func me(t *testing.T) *windows.SID {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return user.User.Sid
}

const wantPermissions = "O:BAD:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

func TestMake(t *testing.T) {
	requireAdmin(t)
	dir := filepath.Join(t.TempDir(), "a", "b")
	for range 2 { // the second time, it already exists
		if err := Make(dir); err != nil {
			t.Fatal(err)
		}
		// A new folder's list has no AI flag.
		if got := strings.Replace(permissionsOf(t, dir), "D:P(", "D:PAI(", 1); got != wantPermissions {
			t.Fatalf("permissions are %s, want %s", got, wantPermissions)
		}
	}
	file := filepath.Join(dir, "secret")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := permissionsOf(t, file); strings.Count(got, "(") != 2 || !strings.Contains(got, ";SY)") || !strings.Contains(got, ";BA)") {
		t.Errorf("a file in the folder has permissions %s", got)
	}
}

func TestMakeClosesAnOpenFolder(t *testing.T) {
	requireAdmin(t)
	dir := t.TempDir()
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	setOwner(t, dir, admins)
	if err := Make(dir); err != nil {
		t.Fatal(err)
	}
	if got := permissionsOf(t, dir); got != wantPermissions {
		t.Errorf("permissions are %s, want %s", got, wantPermissions)
	}
}

// Any user can create folders in C:\ProgramData, so one could be waiting there
// for the service, with its owner still able to change the permissions.
func TestMakeRefusesSomeoneElsesFolder(t *testing.T) {
	requireAdmin(t)
	dir := t.TempDir()
	setOwner(t, dir, me(t))
	before := permissionsOf(t, dir)
	if err := Make(dir); err == nil {
		t.Error("the folder was accepted")
	}
	if after := permissionsOf(t, dir); after != before {
		t.Errorf("the permissions changed from %s to %s", before, after)
	}
}

func TestMakeRefusesLinks(t *testing.T) {
	requireAdmin(t)
	target, link := t.TempDir(), filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	before := permissionsOf(t, target)
	if err := Make(link); err == nil {
		t.Error("the link was accepted")
	}
	if after := permissionsOf(t, target); after != before {
		t.Errorf("the permissions of the link's target changed from %s to %s", before, after)
	}
}

func checkPrivateFile(t *testing.T, path string) {
	t.Helper()
	got := permissionsOf(t, path)
	if !strings.Contains(got, "D:P") || strings.Count(got, "(") != 3 ||
		!strings.Contains(got, ";SY)") || !strings.Contains(got, ";BA)") {
		t.Errorf("permissions are %s, want only SYSTEM, Administrators and the current user", got)
	}
}
