// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build linux || windows

package volume

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestIdentifyAndFind(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a folder")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	place, err := Identify(dir)
	if err != nil {
		t.Fatal(err)
	}
	if place == (Place{}) {
		t.Skip("this disk has no lasting identity, as in a container")
	}
	found, err := place.Find()
	if err != nil {
		t.Fatal(err)
	}
	want, _ := os.Stat(dir)
	if got, err := os.Stat(found); err != nil || !os.SameFile(want, got) {
		t.Errorf("Identify(%q) = %+v, found at %q (%v)", dir, place, found, err)
	}

	place.Volume = "00000000-0000-0000-0000-000000000000"
	if filepath.Separator == '\\' {
		place.Volume = `\\?\Volume{00000000-0000-0000-0000-000000000000}\`
	}
	if found, err := place.Find(); !errors.Is(err, ErrOffline) {
		t.Errorf("a disk that isn't there was found at %q (%v)", found, err)
	}
}

func TestOnSystemVolume(t *testing.T) {
	system := "/etc"
	if dir := os.Getenv("SystemRoot"); dir != "" {
		system = dir
	}
	if !OnSystemVolume(system) {
		t.Errorf("%s is not on the system's volume", system)
	}
	if small := os.Getenv("KAURI_TEST_SMALL_DISK"); small != "" && OnSystemVolume(small) {
		t.Errorf("%s, another disk, is on the system's volume", small)
	}
}
