// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/elevate"
)

// asWindow runs a command the way Kauri's window does, except that nobody has to
// approve it.
func (c cli) asWindow(ctx context.Context, hooks elevate.Hooks, args ...string) (elevate.Result, error) {
	if c.address != "" {
		args = append(args, "--address="+c.address)
	}
	return elevate.Runner{Program: c.bin, Plain: true}.Run(ctx, hooks, args...)
}

func (c cli) mustAsWindow(hooks elevate.Hooks, args ...string) elevate.Result {
	c.t.Helper()
	r, err := c.asWindow(c.t.Context(), hooks, args...)
	if err != nil {
		c.t.Fatalf("kauri %v: %v\n%s", args, err, r.Text)
	}
	return r
}

// realPath is a folder's path without links, which restores from the window need.
func realPath(t *testing.T, folder string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func TestWindow(t *testing.T) {
	c := startService(t)
	docs, disk := filepath.Join(c.dir, "docs"), filepath.Join(c.dir, "disk")
	for _, folder := range []string{docs, disk} {
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(docs, "f.txt"), "version 1")

	// The kit goes to the window, and the first answer is wrong.
	var kit string
	var problems []string
	c.mustAsWindow(elevate.Hooks{
		Kit: func(k agent.Kit) error { kit = k.Text; return nil },
		Answer: func(_ context.Context, q elevate.Asked) (string, error) {
			if q.Question != elevate.KitGroup || kit == "" {
				t.Errorf("asked %+v with kit %q", q, kit)
			}
			if problems = append(problems, q.Problem); len(problems) == 1 {
				return "0000", nil
			}
			return strings.Split(keyPattern.FindString(kit), "-")[q.Group-1], nil
		},
	}, "repo", "create", "--path="+disk, "disk")
	if len(problems) != 2 || problems[0] != "" || problems[1] == "" {
		t.Errorf("the questions came with the problems %q", problems)
	}

	setJob := []string{"job", "set", "--new", "--repo=disk", "--source=" + docs, "docs"}
	c.mustAsWindow(elevate.Hooks{}, setJob...)
	if _, err := c.asWindow(t.Context(), elevate.Hooks{}, setJob...); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("replacing a job with --new: %v", err)
	}
	if r := c.mustAsWindow(elevate.Hooks{}, "backup", "docs"); !strings.Contains(r.Text, "1 files") {
		t.Errorf("a backup printed %q", r.Text)
	}
	if s := c.mustAsWindow(elevate.Hooks{}, "status").Status; s == nil || len(s.Jobs) != 1 || s.Jobs[0].Last == nil {
		t.Errorf("got status %+v", s)
	}
	list := c.mustAsWindow(elevate.Hooks{}, "backups", "disk").Backups
	if len(list) != 1 || list[0].Source != docs {
		t.Fatalf("got backups %+v", list)
	}
	restored := filepath.Join(realPath(t, c.dir), "restored")
	c.mustAsWindow(elevate.Hooks{}, "restore", "disk", list[0].ID, restored)
	if got, err := os.ReadFile(filepath.Join(restored, "f.txt")); err != nil || string(got) != "version 1" {
		t.Errorf("restored %q, %v", got, err)
	}
	if _, err := c.asWindow(t.Context(), elevate.Hooks{}, "restore", "disk", list[0].ID, restored); err == nil || !strings.Contains(err.Error(), "already has files") {
		t.Errorf("restoring over files: %v", err)
	}

	// With only the kit, and the disk somewhere else.
	kitFile, moved := filepath.Join(c.dir, "kit.txt"), filepath.Join(c.dir, "moved")
	write(t, kitFile, kit)
	if err := os.Rename(disk, moved); err != nil {
		t.Fatal(err)
	}
	fresh := cli{t: t, bin: buildForAnyone(t)}
	_, err := fresh.asWindow(t.Context(), elevate.Hooks{}, "restore", "--kit="+kitFile)
	if err == nil || strings.Contains(err.Error(), "--") {
		t.Errorf("a window can't show advice about flags: %v", err)
	}
	if list := fresh.mustAsWindow(elevate.Hooks{}, "restore", "--kit="+kitFile, "--path="+moved).Backups; len(list) != 1 {
		t.Errorf("the kit gave backups %+v", list)
	}
	again := filepath.Join(realPath(t, c.dir), "again")
	fresh.mustAsWindow(elevate.Hooks{}, "restore", "--kit="+kitFile, "--path="+moved, list[0].ID, again)
	if got, err := os.ReadFile(filepath.Join(again, "f.txt")); err != nil || string(got) != "version 1" {
		t.Errorf("restored %q, %v", got, err)
	}
}

// The step can wait, but not be skipped.
func TestWindowConfirmsLater(t *testing.T) {
	c := startService(t)
	docs, disk := t.TempDir(), t.TempDir()
	var kit string
	later := func(context.Context, elevate.Asked) (string, error) { return "", elevate.ErrStopped }
	save := func(k agent.Kit) error { kit = k.Text; return nil }
	_, err := c.asWindow(t.Context(), elevate.Hooks{Kit: save, Answer: later}, "repo", "create", "--path="+disk, "disk")
	if !errors.Is(err, elevate.ErrStopped) || kit == "" {
		t.Fatalf("got %v and kit %q", err, kit)
	}
	setJob := []string{"job", "set", "--repo=disk", "--source=" + docs, "docs"}
	if _, err := c.asWindow(t.Context(), elevate.Hooks{}, setJob...); err == nil || !strings.Contains(err.Error(), "confirmed") {
		t.Errorf("a job for a repository without a saved kit: %v", err)
	}
	first := kit
	c.mustAsWindow(elevate.Hooks{Kit: save}, "repo", "kit", "disk")
	if keyPattern.FindString(kit) != keyPattern.FindString(first) {
		t.Error("the second kit has another key")
	}
	r := c.mustAsWindow(elevate.Hooks{Answer: func(_ context.Context, q elevate.Asked) (string, error) {
		return strings.Split(keyPattern.FindString(kit), "-")[q.Group-1], nil
	}}, "repo", "confirm", "disk")
	if key := keyPattern.FindString(kit); key == "" || strings.Contains(r.Text, key) {
		t.Errorf("the key %q is in what was printed", key)
	}
	c.mustAsWindow(elevate.Hooks{}, setJob...)
}

// Passwords can't be arguments, because everyone can see those.
func TestWindowAsksForSecrets(t *testing.T) {
	c := cli{t: t, bin: build(t), address: serviceAddress(t.TempDir())}
	var asked []elevate.Question
	_, err := c.asWindow(t.Context(), elevate.Hooks{Answer: func(_ context.Context, q elevate.Asked) (string, error) {
		asked = append(asked, q.Question)
		return "secret", nil
	}}, "repo", "create", "--s3-endpoint=localhost:1", "--s3-bucket=b", "disk")
	if len(asked) != 2 || asked[0] != elevate.S3AccessKey || asked[1] != elevate.S3SecretKey {
		t.Errorf("asked for %q", asked)
	}
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("without a service: %v", err)
	}
	if _, err := c.asWindow(t.Context(), elevate.Hooks{}, "repo", "create", "--path=x", "--kit=kit.txt", "disk"); err == nil {
		t.Error("an elevated command would write a file for the window")
	}
}

// Its channel isn't a terminal, where someone could answer.
func TestWindowCannotRunWhatAsksInATerminal(t *testing.T) {
	c := cli{t: t, bin: buildForAnyone(t), address: serviceAddress(t.TempDir())}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, err := c.asWindow(ctx, elevate.Hooks{}, "repo", "forget", "disk"); err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Errorf("got %v", err)
	}
}

// Someone may have made the backup, and may own the folder. So whoever approves
// a restore for them must not leave a program there that runs as root.
func TestRestoreForSomeoneElse(t *testing.T) {
	c := startService(t)
	docs := filepath.Join(c.dir, "docs")
	if err := os.Mkdir(docs, 0o700); err != nil {
		t.Fatal(err)
	}
	tool, rights := filepath.Join(docs, "tool"), os.ModeSetuid
	write(t, tool, "#!")
	if err := os.Chmod(tool, 0o755|rights); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		rights = 0
	}
	c.repository("disk")
	c.must("", "job", "set", "docs", "--repo", "disk", "--source", "docs")
	c.must("", "backup", "docs")
	id := idPattern.FindString(c.must("", "backups", "disk"))

	alone := cli{t: t, bin: buildForAnyone(t), dir: c.dir}
	folder := realPath(t, t.TempDir())
	link := filepath.Join(folder, "link")
	if err := os.Symlink(folder, link); err != nil {
		t.Fatal(err)
	}
	for name, how := range map[string]struct {
		cli  cli
		from []string
	}{
		"service": {c, []string{"restore", "disk"}},
		"kit":     {alone, []string{"restore", "--kit=" + filepath.Join(c.dir, "disk.txt")}},
	} {
		pkexec := how.cli
		pkexec.env = []string{"PKEXEC_UID=1000"}
		for who, test := range map[string]struct {
			restore func(args ...string) (string, error)
			forUser bool
		}{
			"administrator": {func(args ...string) (string, error) { return how.cli.run("", args...) }, false},
			"pkexec":        {func(args ...string) (string, error) { return pkexec.run("", args...) }, true},
			"window": {func(args ...string) (string, error) {
				_, err := how.cli.asWindow(t.Context(), elevate.Hooks{}, args...)
				return fmt.Sprint(err), err
			}, true},
		} {
			restored := name + " " + who
			out, err := test.restore(append(how.from, id, filepath.Join(folder, restored))...)
			want := 0o755 | rights
			if test.forUser {
				want = 0o755
			}
			if (err != nil) != (rights != 0 && test.forUser) || err != nil && !strings.Contains(out, "setuid") {
				t.Errorf("%s: %v\n%s", restored, err, out)
			}
			if st, err := os.Stat(filepath.Join(folder, restored, "tool")); err != nil || runtime.GOOS != "windows" && st.Mode() != want {
				t.Errorf("%s: %v, %v; want %v", restored, st, err, want)
			}
			out, err = test.restore(append(how.from, id, filepath.Join(link, restored+" by a link"))...)
			if test.forUser != (err != nil && strings.Contains(out, "is a link")) {
				t.Errorf("%s through a link: %v\n%s", restored, err, out)
			}
		}
	}
}

// Whoever approves a command only sees its text. What Kauri would ignore could
// make that long enough to hide the rest, or look like something else.
func TestRefusesOptionsThatDoNothing(t *testing.T) {
	bin := buildForAnyone(t)
	kit := filepath.Join(t.TempDir(), "missing.txt")
	for _, test := range []struct {
		want string
		env  []string
		args []string
	}{
		{"--address", nil, []string{"restore", "--address=x", "--kit=" + kit}},
		{"--address", nil, []string{"check", "--kit=" + kit, "--address=x"}},
		{"given twice", nil, []string{"restore", "--kit=x", "--kit=" + kit}},
		{"given twice", nil, []string{"restore", "--path=x", "--kit=" + kit, "--path=y"}},
		{"given twice", nil, []string{"backups", "disk", "--address=x", "--address=y"}},
		{"line break", []string{"PKEXEC_UID=1000"}, []string{"restore", "--kit=" + kit, "--path=x\n\ny"}},
		{"line break", []string{"PKEXEC_UID=1000"}, []string{"restore", "disk", "id", "/home/me\n/../../etc"}},
		// These are fine.
		{"missing.txt", nil, []string{"restore", "--kit=" + kit, "--path=x\ny"}},
		{"missing.txt", []string{"PKEXEC_UID=1000"}, []string{"restore", "--kit=" + kit, "--path=x"}},
		{"--repo and --source", nil, []string{"job", "set", "docs", "--exclude=a", "--exclude=b", "--source=a", "--source=b"}},
	} {
		c := cli{t: t, bin: bin, env: test.env}
		c.mustFail(test.want, "", test.args...)
	}
}
