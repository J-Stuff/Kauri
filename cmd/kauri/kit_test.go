// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/repo"
)

// TestRestoreOnANewComputer has only the disk and the recovery kit: no service,
// and no settings.
func TestRestoreOnANewComputer(t *testing.T) {
	c := startService(t)
	c.repository("disk")
	if err := os.Mkdir(filepath.Join(c.dir, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(c.dir, "docs", "f.txt"), "version 1")
	c.must("", "job", "set", "docs", "--repo", "disk", "--source", "docs")
	c.must("", "backup", "docs")
	c.repository("other")

	fresh := cli{t: t, bin: buildForAnyone(t), address: serviceAddress(t.TempDir()), dir: t.TempDir()}
	kit := filepath.Join(c.dir, "disk.txt")
	// What the kit says to type.
	text, err := os.ReadFile(kit)
	if err != nil {
		t.Fatal(err)
	}
	var commands [][]string
	for line := range strings.Lines(string(text)) {
		if words := strings.Fields(line); len(words) > 1 && words[0] == "kauri" {
			commands = append(commands, words[1:])
		}
	}
	if len(commands) != 2 {
		t.Fatalf("the kit has %d commands for Kauri, want list and restore:\n%s", len(commands), text)
	}
	typeIn := func(command []string, with ...string) string {
		t.Helper()
		words := strings.NewReplacer(append(with, "KIT-FILE", kit)...)
		var args []string
		for _, word := range command {
			args = append(args, words.Replace(word))
		}
		return fresh.must("", args...)
	}
	id := idPattern.FindString(typeIn(commands[0]))
	if id == "" {
		t.Fatal("no backup in the list")
	}
	restored := func(folder string) {
		t.Helper()
		if got, err := os.ReadFile(filepath.Join(fresh.dir, folder, "f.txt")); err != nil || string(got) != "version 1" {
			t.Errorf("restored %q, %v", got, err)
		}
	}
	typeIn(commands[1], "BACKUP-ID", id, "FOLDER", "one")
	restored("one")
	fresh.mustFail("already has files", "", "restore", "--kit", kit, id, "one")
	fresh.must("", "restore", "--kit", kit, id, "one", "--overwrite")

	// The disk has another drive letter or mount point here.
	moved := filepath.Join(c.dir, "moved")
	if err := os.Rename(filepath.Join(c.dir, "disk"), moved); err != nil {
		t.Fatal(err)
	}
	fresh.mustFail("--path", "", "restore", "--kit", kit)
	fresh.must("", "restore", "--kit", kit, "--path", moved, id, "two")
	restored("two")
	fresh.mustFail("a different backup repository", "", "restore", "--kit", kit, "--path", filepath.Join(c.dir, "other"))

	fresh.mustFail("recovery kit", "", "restore", "--kit", filepath.Join(fresh.dir, "one", "f.txt"))
	for _, args := range [][]string{
		{"--kit", kit, id},
		{"--kit", kit, "disk", id, "three"},
		{"--kit", kit, "--overwrite"},
		{"--path", moved, id, "three"},
		{"--path", moved, "disk", id, "three"},
		{id, "three"},
		{},
	} {
		fresh.mustFail("usage", "", append([]string{"restore"}, args...)...)
	}
}

// buildForAnyone leaves out the check for administrator rights, which the tests
// don't have everywhere.
func buildForAnyone(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "kauri.exe")
	if out, err := exec.Command("go", "build", "-ldflags=-X main.kitNeedsAdmin=no", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

// Everything that reads backups needs these rights, with or without the service.
func TestRestoreWithAKitNeedsAdministratorRights(t *testing.T) {
	out, err := exec.Command(build(t), "restore", "--kit", "missing.txt").CombinedOutput()
	refused := err != nil && strings.Contains(string(out), "needs administrator rights")
	if admin := isAdmin(); refused == admin {
		t.Errorf("administrator: %v, but kauri printed %q, %v", admin, out, err)
	}
}

// These are the needs that a kit of the first beta doesn't mention.
func TestAdviceForAKit(t *testing.T) {
	share := agent.Target{Path: `\\nas\backup`}
	for name, test := range map[string]struct {
		err    error
		target agent.Target
		user   string
		want   string // "" for no advice
	}{
		"moved":             {repo.ErrTargetMissing, agent.Target{Path: "/mnt"}, "", "--path"},
		"no login":          {fs.ErrPermission, share, "", "--smb-user"},
		"share not found":   {repo.ErrTargetMissing, share, "", "--smb-user"},
		"a login":           {fs.ErrPermission, share, "me", ""},
		"unknown authority": {fmt.Errorf("x: %w", x509.UnknownAuthorityError{}), agent.Target{S3: &agent.S3Target{}}, "", "--s3-ca"},
		"something else":    {errors.New("x"), agent.Target{Path: "/mnt"}, "", ""},
	} {
		got := kitAdvice(test.err, test.target, test.user)
		if !errors.Is(got, test.err) {
			t.Errorf("%s: %v lost the error", name, got)
		}
		if test.want == "" && got.Error() != test.err.Error() || !strings.Contains(got.Error(), test.want) {
			t.Errorf("%s: %q, want advice about %q", name, got, test.want)
		}
	}
	if err := kitAdvice(nil, share, ""); err != nil {
		t.Error(err)
	}
}

func TestTargetFromAKit(t *testing.T) {
	here := t.TempDir()
	s3 := agent.S3Target{Endpoint: "old.example.com", Bucket: "b", Prefix: "p", Region: "r"}
	for name, test := range map[string]struct {
		flags targetFlags
		kit   agent.Target
		want  targetFlags
	}{
		"a folder":            {targetFlags{}, agent.Target{Path: here}, targetFlags{path: here}},
		"a share":             {targetFlags{smbUser: "me"}, agent.Target{Path: here}, targetFlags{path: here, smbUser: "me"}},
		"a moved folder":      {targetFlags{path: "new"}, agent.Target{Path: here}, targetFlags{path: "new"}},
		"S3":                  {targetFlags{caFile: "ca.pem"}, agent.Target{S3: &s3}, targetFlags{s3: s3, caFile: "ca.pem"}},
		"S3 copied to a disk": {targetFlags{path: "new"}, agent.Target{S3: &s3}, targetFlags{path: "new"}},
		// The old folder and region would be wrong there.
		"moved S3": {
			targetFlags{s3: agent.S3Target{Endpoint: "new.example.com", Bucket: "c"}}, agent.Target{S3: &s3},
			targetFlags{s3: agent.S3Target{Endpoint: "new.example.com", Bucket: "c"}},
		},
		"half a target": {
			targetFlags{s3: agent.S3Target{Bucket: "c"}}, agent.Target{S3: &s3},
			targetFlags{s3: agent.S3Target{Bucket: "c"}},
		},
		"another region": {
			targetFlags{s3: agent.S3Target{Region: "r2"}}, agent.Target{S3: &s3},
			targetFlags{s3: agent.S3Target{Endpoint: "old.example.com", Bucket: "b", Prefix: "p", Region: "r2"}},
		},
	} {
		got := test.flags
		if err := got.fillIn(test.kit); err != nil || got != test.want {
			t.Errorf("%s: got %+v, %v, want %+v", name, got, err, test.want)
		}
	}

	elsewhere := `E:\kauri`
	if runtime.GOOS == "windows" {
		elsewhere = "/mnt/disk"
	}
	if err := new(targetFlags).fillIn(agent.Target{Path: elsewhere}); err == nil || !strings.Contains(err.Error(), "--path") {
		t.Errorf("a path of another system gave %v, want advice to use --path", err)
	}
}
