// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"unsafe"

	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/volume"
	"golang.org/x/sys/windows"
)

// These tests have Windows make the same kind of files as OneDrive does, with the
// Cloud Files API. No program answers for the folder, so Windows can't download
// anything: reading an online-only file fails, with another error than Kauri's.
// https://learn.microsoft.com/windows/win32/api/cfapi/

var cldapi = windows.NewLazySystemDLL("cldapi.dll")

// Flags of CfConvertToPlaceholder.
const (
	markInSync   = 1
	dehydrate    = 2 // files: delete the contents from this computer
	listOnDemand = 4 // folders: ask the cloud program what's in it
)

// The layouts of CF_SYNC_REGISTRATION and CF_SYNC_POLICIES.
type syncRegistration struct {
	size               uint32
	name, version      *uint16
	rootIdentity       *byte
	rootIdentityLength uint32
	fileIdentity       *byte
	fileIdentityLength uint32
	provider           windows.GUID
}

type syncPolicies struct {
	size                            uint32
	hydration, hydrationModifier    uint16
	population, populationModifier  uint16
	inSync, hardLink, whoMayConvert uint32
}

func cloudCall(t *testing.T, name string, args ...uintptr) {
	t.Helper()
	if r, _, _ := cldapi.NewProc(name).Call(args...); int32(r) < 0 {
		t.Fatalf("%s: %#x, %v", name, uint32(r), syscall.Errno(r&0xffff))
	}
}

func utf16(t *testing.T, s string) *uint16 {
	t.Helper()
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// cloudFolder returns a new folder that belongs to a cloud program, like OneDrive's.
func cloudFolder(t *testing.T) string {
	t.Helper()
	if err := cldapi.Load(); err != nil {
		t.Skipf("this Windows doesn't have the Cloud Files API: %v", err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, "OneDrive")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	reg := syncRegistration{name: utf16(t, "Kauri test"), version: utf16(t, "1")}
	reg.size = uint32(unsafe.Sizeof(reg))
	pol := syncPolicies{hydration: 2, population: 2} // full, full
	pol.size = uint32(unsafe.Sizeof(pol))
	path := utf16(t, dir)
	const listedAndInSync = 2 | 4
	cloudCall(t, "CfRegisterSyncRoot", uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&reg)),
		uintptr(unsafe.Pointer(&pol)), listedAndInSync)
	t.Cleanup(func() { cloudCall(t, "CfUnregisterSyncRoot", uintptr(unsafe.Pointer(path))) })
	return dir
}

// toCloud makes a file or folder one of the cloud program's.
func toCloud(t *testing.T, path string, flags uintptr) {
	t.Helper()
	h, err := windows.CreateFile(utf16(t, path), windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	id := []byte("id")
	cloudCall(t, "CfConvertToPlaceholder", uintptr(h), uintptr(unsafe.Pointer(&id[0])), uintptr(len(id)), markInSync|flags, 0, 0)
}

// mustBeOnlineOnly checks that a file has no contents on this computer.
func mustBeOnlineOnly(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	bits := fi.Sys().(*syscall.Win32FileAttributeData).FileAttributes
	t.Logf("%s: attributes %#x, mode %v, size %d", filepath.Base(path), bits, fi.Mode(), fi.Size())
	if bits&windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS == 0 {
		t.Fatalf("%s isn't online-only", path)
	}
}

// checkCloudBackups backs up a cloud program's folder before and after files in it
// were removed from this computer.
func checkCloudBackups(t *testing.T, back func(r *repo.Repo, src string) repo.Backup) {
	src := cloudFolder(t)
	// Of these, only the first isn't the cloud program's (yet).
	files := map[string]string{"new.txt": "new", "here.txt": "here", "docs/here.txt": "here too", "docs/freed.txt": "freed"}
	for name, data := range files {
		write(t, filepath.Join(src, name), []byte(data))
	}
	for _, name := range []string{"docs", "here.txt", "docs/here.txt"} {
		toCloud(t, filepath.Join(src, name), 0)
	}
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	if b := back(r, src); b.ProblemCount != 0 || b.Files != len(files) {
		t.Fatalf("backup = %+v, want %d files and no problems", b, len(files))
	}

	freed, away := filepath.Join(src, "docs", "freed.txt"), filepath.Join(src, "docs", "away.txt")
	write(t, away, []byte("away"))
	for _, path := range []string{freed, away} {
		toCloud(t, path, dehydrate)
		mustBeOnlineOnly(t, path)
	}
	b := back(r, src)
	if b.ProblemCount != 1 || !slices.Equal(b.OnlineOnly.First, []string{"docs/away.txt"}) || b.Files != len(files) {
		t.Errorf("backup = %+v, want only docs/away.txt left out", b)
	}
	mustBeOnlineOnly(t, freed)
	mustBeOnlineOnly(t, away)

	dest := filepath.Join(t.TempDir(), "d")
	if err := r.Restore(context.Background(), b.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	for name, want := range files {
		if got, err := os.ReadFile(filepath.Join(dest, name)); err != nil || string(got) != want {
			t.Errorf("%s holds %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dest, "docs", "away.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the backup has docs/away.txt: %v", err)
	}
}

func TestCloudFiles(t *testing.T) {
	checkCloudBackups(t, func(r *repo.Repo, src string) repo.Backup { return backup(t, r, src) })
}

// TestVSSCloudFiles needs administrator rights. Set KAURI_TEST_VSS=1 to run it.
func TestVSSCloudFiles(t *testing.T) {
	if os.Getenv("KAURI_TEST_VSS") == "" {
		t.Skip("KAURI_TEST_VSS is not set")
	}
	checkCloudBackups(t, func(r *repo.Repo, src string) repo.Backup {
		snap, err := volume.TakeSnapshot(context.Background(), t.TempDir(), src)
		if err != nil {
			t.Fatal(err)
		}
		b, err := r.Backup(context.Background(), src, repo.BackupOptions{Snapshot: snap, RequireSnapshot: true})
		if err := errors.Join(err, snap.Release()); err != nil {
			t.Fatal(err)
		}
		return b
	})
}

func TestCloudFolderWhoseListIsOnlyOnline(t *testing.T) {
	src := cloudFolder(t)
	write(t, filepath.Join(src, "a.txt"), []byte("a"))
	away := filepath.Join(src, "away")
	if err := os.Mkdir(away, 0o700); err != nil {
		t.Fatal(err)
	}
	toCloud(t, away, listOnDemand)
	cfg, id := createRepo(t)
	b := backup(t, openRepo(t, cfg, id), src)
	if b.Files != 1 || b.ProblemCount != 1 || !slices.Equal(b.OnlineOnly.First, []string{"away"}) {
		t.Errorf("backup = %+v, want a.txt, and the folder named", b)
	}
}
