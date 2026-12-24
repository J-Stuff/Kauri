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

// An empty list of backups is what is left when the list itself is lost.
func TestCheckWithoutBackups(t *testing.T) {
	c := startService(t)
	c.repository("disk")
	kit := cli{t: t, bin: buildForAnyone(t), address: serviceAddress(t.TempDir()), dir: t.TempDir()}
	withKit := []string{"check", "--kit", filepath.Join(c.dir, "disk.txt")}
	c.mustFail("holds no backups", "", "check", "disk")
	kit.mustFail("holds no backups", "", withKit...)

	if err := os.Mkdir(filepath.Join(c.dir, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(c.dir, "docs", "f.txt"), "version 1")
	c.must("", "job", "set", "docs", "--repo", "disk", "--source", "docs")
	before, err := filepath.Glob(filepath.Join(c.dir, "disk", "x*"))
	if err != nil {
		t.Fatal(err)
	}
	c.must("", "backup", "docs")
	id := idPattern.FindString(c.must("", "backups", "disk"))
	if out := kit.must("", withKit...); !strings.Contains(out, time.Now().Format("2006-01-02")) || !strings.Contains(out, filepath.Join(c.dir, "docs")) {
		t.Errorf("it doesn't say how old the newest backup is:\n%s", out)
	}

	after, err := filepath.Glob(filepath.Join(c.dir, "disk", "x*"))
	if err != nil {
		t.Fatal(err)
	}
	lost := 0
	for _, p := range after {
		if !slices.Contains(before, p) {
			lost++
			if err := os.RemoveAll(p); err != nil {
				t.Fatal(err)
			}
		}
	}
	if lost == 0 {
		t.Fatalf("the backup added nothing to the index: %v", after)
	}
	kit.mustFail("holds no backups", "", withKit...)

	// The service knows that there was one.
	out, err := c.run("", "check", "disk")
	if err == nil {
		t.Error("a missing backup isn't a failure")
	}
	for _, want := range []string{id, "on purpose", "kauri check disk --accept-missing", "new repository"} {
		if !strings.Contains(out, want) {
			t.Errorf("it doesn't say %q:\n%s", want, out)
		}
	}
	if out := c.must("", "status"); !strings.Contains(out, "1 backup is missing from disk") {
		t.Errorf("status doesn't warn about the missing backup:\n%s", out)
	}
	c.mustFail("holds no backups", "", "check", "disk", "--accept-missing")
	if out := c.must("", "status"); strings.Contains(out, "WARNING") || !strings.Contains(out, "held no backups") {
		t.Errorf("after accepting that it's missing, status printed:\n%s", out)
	}
	kit.mustFail("usage", "", append(withKit, "--accept-missing")...)
}

func TestCheckReport(t *testing.T) {
	day := func(n int) time.Time { return time.Date(2026, 12, n, 9, 30, 0, 0, time.Local) }
	list := []repo.Backup{
		{ID: "1", Host: "me", Source: "/b", Start: day(1)},
		{ID: "2", Host: "me", Source: "/a", Start: day(2)},
		{ID: "3", Host: "me", Source: "/b", Start: day(3)},
	}
	both := append(slices.Clone(list), repo.Backup{ID: "4", Host: "you", Source: "/a", Start: day(4)})
	problems := []repo.Problem{{Path: "f", Message: "input/output error"}}
	damaged := repo.DamagedBackup{ID: "1", Source: "/b", ProblemCount: 2, UnreadCount: 1, Problems: problems}
	unread := repo.DamagedBackup{ID: "2", Source: "/a", ProblemCount: 1, UnreadCount: 1, Problems: problems}
	missing := repo.DamagedBackup{ID: "0", Source: "/a", ProblemCount: 1, Missing: true, Problems: problems}
	for name, tc := range map[string]struct {
		res       repo.CheckResult
		err       string
		says, not []string
	}{
		"good": {
			repo.CheckResult{Backups: list}, "",
			[]string{"  2026-12-02 09:30  /a\n  2026-12-03 09:30  /b\n", "Checked 3 backups: nothing is missing"}, []string{"2026-12-01", "me"},
		},
		"two computers": {
			repo.CheckResult{Backups: both}, "",
			[]string{"  2026-12-02 09:30  /a  on me\n  2026-12-04 09:30  /a  on you\n  2026-12-03 09:30  /b  on me\n"}, nil,
		},
		"none": {repo.CheckResult{}, "holds no backups", nil, []string{"nothing is missing", "Newest"}},
		"damaged": {
			repo.CheckResult{Backups: list, Damaged: []repo.DamagedBackup{damaged}}, "damaged",
			[]string{"1 can't be restored completely", "and 1 more", "new repository"}, []string{"accept-missing"},
		},
		"unreadable": {
			repo.CheckResult{Backups: list, Damaged: []repo.DamagedBackup{unread}}, "couldn't be read",
			[]string{"1 couldn't be read", "input/output error", "check again"}, []string{"new repository", "accept-missing", "can't be restored"},
		},
		"missing": {
			repo.CheckResult{Backups: list, Damaged: []repo.DamagedBackup{missing}}, "missing",
			[]string{"1 is missing", "kauri check disk --accept-missing", "new repository"}, []string{"completely", "check again"},
		},
	} {
		var b strings.Builder
		err := showCheck(&b, "disk", tc.res, false)
		if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: %v, want an error with %q", name, err, tc.err)
		}
		for _, s := range tc.says {
			if !strings.Contains(b.String(), s) {
				t.Errorf("%s: it doesn't say %q:\n%s", name, s, b.String())
			}
		}
		for _, s := range tc.not {
			if strings.Contains(b.String(), s) {
				t.Errorf("%s: it says %q:\n%s", name, s, b.String())
			}
		}
	}
}

func TestRepositoryState(t *testing.T) {
	day := time.Date(2026, 12, 24, 9, 30, 0, 0, time.Local)
	good, bad := &agent.Check{Start: day, Backups: 4}, &agent.Check{Start: day, Backups: 4, Damaged: make([]repo.DamagedBackup, 1)}
	with := func(d repo.DamagedBackup) *agent.Check {
		return &agent.Check{Start: day, Backups: 4, Damaged: []repo.DamagedBackup{d}}
	}
	missing, unread := with(repo.DamagedBackup{Missing: true, ProblemCount: 1}), with(repo.DamagedBackup{ProblemCount: 2, UnreadCount: 2})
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
		"empty":          {agent.Repository{Name: "d", Checks: agent.Checks{Quick: &agent.Check{Start: day}}}, "held no backups when checked 2026-12-24 09:30", nil},
		"missing":        {agent.Repository{Name: "d", Checks: agent.Checks{Full: missing}}, "DAMAGED", []string{"1 backup is missing from d", "kauri check d\n"}},
		"unreadable":     {agent.Repository{Name: "d", Checks: agent.Checks{Full: unread}}, "can't be read", []string{"1 backup in d couldn't be read", "kauri check d --full\n"}},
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
