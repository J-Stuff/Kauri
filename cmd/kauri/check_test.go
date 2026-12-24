// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/repo"
)

func TestCheck(t *testing.T) {
	c := startService(t)
	c.repository("disk")
	if err := os.Mkdir(filepath.Join(c.dir, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(c.dir, "docs", "f.txt"), "version 1")
	c.must("", "job", "set", "docs", "--repo", "disk", "--source", "docs")
	c.must("", "backup", "docs")

	// Without the service, as on a new computer.
	kit := cli{t: t, bin: buildForAnyone(t), address: serviceAddress(t.TempDir()), dir: t.TempDir()}
	withKit := []string{"check", "--kit", filepath.Join(c.dir, "disk.txt")}

	for _, args := range [][]string{{"check", "disk"}, {"check", "--full", "disk"}} {
		if out := c.must("", args...); !strings.Contains(out, "Checked 1 backup") {
			t.Errorf("kauri %v printed:\n%s", args, out)
		}
	}
	kit.must("", withKit...)
	if out := c.must("", "status"); !strings.Contains(out, "ready, checked "+time.Now().Format("2006-01-02")) || strings.Contains(out, "WARNING") {
		t.Errorf("after a good check, status printed:\n%s", out)
	}

	packs, err := filepath.Glob(filepath.Join(c.dir, "disk", "p*"))
	if err != nil || len(packs) == 0 {
		t.Fatalf("no data in the repository: %v", err)
	}
	for _, p := range packs {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
	id := idPattern.FindString(c.must("", "backups", "disk"))
	for name, check := range map[string]func() (string, error){
		"service": func() (string, error) { return c.run("", "check", "disk") },
		"kit":     func() (string, error) { return kit.run("", append(withKit, "--full")...) },
	} {
		out, err := check()
		if err == nil {
			t.Errorf("%s: damage isn't a failure", name)
		}
		for _, want := range []string{id, "f.txt", "missing", "new repository"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: it doesn't say %q:\n%s", name, want, out)
			}
		}
	}
	if out := c.must("", "status"); !strings.Contains(out, "DAMAGED") || !strings.Contains(out, "WARNING") || !strings.Contains(out, "kauri check disk") {
		t.Errorf("status doesn't warn about the damage:\n%s", out)
	}

	for _, args := range [][]string{{}, {"disk", "other"}, {"disk", "--path", "x"}, append(withKit[1:], "disk")} {
		c.mustFail("usage", "", append([]string{"check"}, args...)...)
	}
}

func TestRepositoryState(t *testing.T) {
	day := time.Date(2026, 12, 24, 9, 30, 0, 0, time.Local)
	good, bad := &agent.Check{Start: day, Backups: 4}, &agent.Check{Start: day, Backups: 4, Damaged: make([]repo.DamagedBackup, 1)}
	for name, tc := range map[string]struct {
		r     agent.Repository
		state string
		warns []string // each has to be in the warnings
	}{
		"new":            {agent.Repository{Name: "d"}, "ready", nil},
		"not confirmed":  {agent.Repository{Name: "d", ConfirmGroup: 3}, "not usable yet: run kauri repo confirm d", nil},
		"good":           {agent.Repository{Name: "d", Checks: agent.Checks{Quick: good}}, "ready, checked 2026-12-24 09:30", nil},
		"damaged":        {agent.Repository{Name: "d", Checks: agent.Checks{Quick: bad}}, "DAMAGED", []string{"kauri check d\n"}},
		"damaged inside": {agent.Repository{Name: "d", Checks: agent.Checks{Full: bad, Quick: good}}, "DAMAGED", []string{"kauri check d --full\n"}},
		"failed": {
			agent.Repository{Name: "d", Checks: agent.Checks{Quick: good, Failed: &agent.FailedCheck{Start: day, Error: "no\x1banswer"}}},
			"the last check failed", []string{`no\x1banswer`, "2026-12-24 09:30", "kauri check d\n"},
		},
		"both": {
			agent.Repository{Name: "d", Checks: agent.Checks{Quick: bad, Failed: &agent.FailedCheck{Start: day, Error: "no answer"}}},
			"DAMAGED", []string{"no answer", "can't be restored completely"},
		},
	} {
		state, warnings := repositoryState(tc.r)
		if state != tc.state || (warnings == "") != (tc.warns == nil) {
			t.Errorf("%s: %q and %q, want %q", name, state, warnings, tc.state)
		}
		if i := slices.IndexFunc(tc.warns, func(w string) bool { return !strings.Contains(warnings, w) }); i >= 0 {
			t.Errorf("%s: the warning doesn't say %q: %q", name, tc.warns[i], warnings)
		}
	}
}
