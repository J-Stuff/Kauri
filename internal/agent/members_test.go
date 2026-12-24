// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
)

// start runs the agent's own loop until the test ends.
func start(t *testing.T, a *Agent) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); a.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func waitUntil(t *testing.T, what string, is func() bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); !is(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("gave up waiting until %s", what)
		}
	}
}

func overviewOf(t *testing.T, a *Agent, job string) JobOverview {
	t.Helper()
	for _, j := range a.Overview().Jobs {
		if j.Name == job {
			return j
		}
	}
	t.Fatalf("%s isn't in the overview", job)
	return JobOverview{}
}

func TestAskedJobRunsOnce(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	src := folder(t)
	setJob(t, a, "j", repo.Retention{}, src)

	if err := a.AskToRun("other"); !errors.Is(err, ErrNotFound) {
		t.Errorf("asking for a job that isn't there: %v", err)
	}
	// Twice, as an impatient person would. It isn't an error, and it's one run.
	for range 2 {
		if err := a.AskToRun("j"); err != nil {
			t.Fatal(err)
		}
	}
	if j := overviewOf(t, a, "j"); !j.Waiting || !j.Running.IsZero() || !j.LastStart.IsZero() {
		t.Errorf("before it runs: %+v", j)
	}
	start(t, a)
	waitUntil(t, "the job has run", func() bool {
		j := overviewOf(t, a, "j")
		return !j.LastSuccess.IsZero() && !j.Waiting && j.Running.IsZero()
	})
	// The loop is waiting for its next minute now, and has to notice.
	if err := a.AskToRun("j"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "it has run again", func() bool { return backupsOf(t, a, src) == 2 && !overviewOf(t, a, "j").Waiting })
}

func TestAskingForARunningJobDoesNothing(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	setJob(t, a, "j", repo.Retention{}, folder(t))
	a.setRunning("j")
	if err := a.AskToRun("j"); err != nil {
		t.Fatal(err)
	}
	if overviewOf(t, a, "j").Waiting {
		t.Error("it would run a second time")
	}
}

func TestAskedJobThatIsRemoved(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	src := folder(t)
	setJob(t, a, "gone", repo.Retention{}, folder(t))
	setJob(t, a, "first", repo.Retention{}, folder(t))
	setJob(t, a, "j", repo.Retention{}, src)
	for _, name := range []string{"gone", "first", "j"} {
		if err := a.AskToRun(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.RemoveJob("gone"); err != nil {
		t.Fatal(err)
	}
	start(t, a)
	waitUntil(t, "the last of the other jobs has run", func() bool { return backupsOf(t, a, src) == 1 })
}

// Asking needs no administrator, so malware that has encrypted someone's files
// can do it too, as often as it likes. That must not push out the good backups.
func TestAskingCannotPushOutOldBackups(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	for i, test := range []struct {
		keep repo.Retention
		safe bool
	}{
		{repo.Retention{}, true}, // keeps everything
		{repo.Retention{Latest: 100}, false},
		{repo.Retention{Hourly: 100}, false},
		{repo.Retention{Latest: 100, Hourly: 100, Daily: 6}, false},
		{repo.Retention{Daily: 7}, true},
		{repo.Retention{Latest: 1, Daily: 7}, true},
		// The last day of a week and the first of the next are two weeks.
		{repo.Retention{Weekly: 2}, false},
		{repo.Retention{Weekly: 3}, true},
		{repo.Retention{Monthly: 2}, false},
		{repo.Retention{Monthly: 3}, true},
		{repo.Retention{Annual: 2}, false},
		{repo.Retention{Annual: 3}, true},
	} {
		name := fmt.Sprintf("j%d", i)
		setJob(t, a, name, test.keep, folder(t))
		if err := a.AskToRun(name); test.safe && err != nil || !test.safe && !errors.Is(err, ErrKeepsTooFew) {
			t.Errorf("%s: %v, want it allowed: %v", test.keep, err, test.safe)
		}
	}
}

func TestAskedJobWhoseRulesChange(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	src := folder(t)
	setJob(t, a, "j", repo.Retention{}, src)
	if err := a.AskToRun("j"); err != nil {
		t.Fatal(err)
	}
	setJob(t, a, "j", repo.Retention{Latest: 3}, src)
	a.runAsked(context.Background())
	if n := backupsOf(t, a, src); n != 0 || overviewOf(t, a, "j").Waiting {
		t.Errorf("%d backups, want the request to be dropped", n)
	}
}

// Someone who keeps asking for two jobs must not hold up everyone's schedule.
func TestAskingCannotHoldUpTheSchedule(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	for _, name := range []string{"a", "b"} {
		setJob(t, a, name, repo.Retention{}, folder(t))
	}
	src := folder(t)
	hourly, err := ParseSchedule("every 1h")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetJob(Job{Name: "due", Repository: "disk", Sources: []string{src}, Schedule: hourly}); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Hour)
	a.now = func() time.Time { return later }
	ask := func() {
		for _, name := range []string{"a", "b"} {
			if err := a.AskToRun(name); err != nil {
				t.Error(err)
			}
		}
	}
	ask()
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				ask()
			}
		}
	}()
	defer func() { close(stop); <-stopped }()
	start(t, a)
	waitUntil(t, "the job that is due has run", func() bool { return !overviewOf(t, a, "due").LastSuccess.IsZero() })
}

func TestOverviewLeavesOutWhatOthersShouldNotSee(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	setJob(t, a, "j", repo.Retention{}, folder(t))
	began, ended := time.Now().Round(0).Add(-time.Hour), time.Now().Round(0)
	target := a.Status().Repositories[0].Target.Path
	err := a.update(func(s *state) error {
		s.Jobs[0].LastSuccess = began
		s.Jobs[0].Last = &Run{Start: began, End: ended, Error: "backup target not found: " + target, Warning: "/home/a: careful", Results: []Result{
			{Source: "/home/a", ProblemCount: 2, Problems: []repo.Problem{{Path: "/home/a/love-letter.txt", Message: "locked"}}},
			{Source: "/home/b", ProblemCount: 3, Warning: "no room for a shadow"},
		}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	a.setRunning("j")
	got := a.Overview()
	if len(got.Jobs) != 1 {
		t.Fatalf("got %+v", got)
	}
	j := got.Jobs[0]
	if j.Name != "j" || j.Repository != "disk" || j.Running.IsZero() || !j.LastStart.Equal(began) ||
		!j.LastEnd.Equal(ended) || !j.LastSuccess.Equal(began) || j.Problems != 5 || !j.Failed || !j.Warned || !j.SnapshotWarned || j.FilesGone {
		t.Errorf("got %+v", j)
	}
	text, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	// Not the folder's own name: 002 can be part of a time.
	place := filepath.Base(filepath.Dir(target))
	for _, private := range []string{place, "love-letter", "/home/a", "careful", "shadow"} {
		if strings.Contains(string(text), private) {
			t.Errorf("the overview has %q: %s", private, text)
		}
	}
}
