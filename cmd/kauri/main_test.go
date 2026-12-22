// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func build(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "kauri.exe")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

func TestCommandLine(t *testing.T) {
	bin := build(t)

	out, err := exec.Command(bin, "version").Output()
	if err != nil {
		t.Fatalf("kauri version: %v", err)
	}
	if s := string(out); !strings.HasPrefix(s, "kauri ") || !strings.Contains(s, "kopia v0.23.1") {
		t.Errorf("kauri version printed %q", s)
	}

	for _, args := range [][]string{nil, {"nonsense"}} {
		if err := exec.Command(bin, args...).Run(); err == nil {
			t.Errorf("kauri %v succeeded, want a usage error", args)
		}
	}
}
