// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"encoding/json"
	"errors"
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
	setJob(t, a, "j", repo.Retention{}, src)
	for _, name := range []string{"gone", "j"} {
		if err := a.AskToRun(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.RemoveJob("gone"); err != nil {
		t.Fatal(err)
	}
	start(t, a)
	waitUntil(t, "the other job has run", func() bool { return backupsOf(t, a, src) == 1 })
}

// Asking needs no administrator, so malware that has encrypted someone's files
// can do it too. If a job keeps a number of backups, asking that many times
// would push out all the good ones.
func TestAskingCannotPushOutOldBackups(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	bad := filepath.Join(t.TempDir(), "missing")
	latest, daily, fails := folder(t), folder(t), folder(t)
	setJob(t, a, "latest", repo.Retention{Latest: 3, Daily: 7}, latest)
	setJob(t, a, "daily", repo.Retention{Daily: 7}, daily)
	setJob(t, a, "fails", repo.Retention{Latest: 3}, fails, bad)
	setJob(t, a, "nothing", repo.Retention{Latest: 3}, filepath.Join(bad, "too"))
	for _, name := range []string{"latest", "daily"} {
		runJob(t, a, name)
	}
	for _, name := range []string{"fails", "nothing"} {
		if _, err := a.RunJob(context.Background(), name); err == nil {
			t.Fatalf("%s: a job with a missing folder worked", name)
		}
	}

	// A failed job can still have made a backup of one of its folders.
	for _, name := range []string{"latest", "fails"} {
		if err := a.AskToRun(name); !errors.Is(err, ErrTooSoon) {
			t.Errorf("%s: %v, want ErrTooSoon", name, err)
		}
	}
	for _, name := range []string{"daily", "nothing"} {
		if err := a.AskToRun(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	now := time.Now().Add(time.Hour)
	a.now = func() time.Time { return now }
	if err := a.AskToRun("latest"); err != nil {
		t.Errorf("an hour later: %v", err)
	}

	// The schedule or an administrator may be first.
	runJob(t, a, "latest")
	a.runAsked(context.Background())
	if n := backupsOf(t, a, latest); n != 2 {
		t.Errorf("%d backups, want 2: the request should have been dropped", n)
	}
	if overviewOf(t, a, "latest").Waiting {
		t.Error("the dropped request is still waiting")
	}
}

func TestOverviewLeavesOutWhatOthersShouldNotSee(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	setJob(t, a, "j", repo.Retention{}, folder(t))
	began, ended := time.Now().Round(0).Add(-time.Hour), time.Now().Round(0)
	target := a.Status().Repositories[0].Target.Path
	err := a.update(func(s *state) error {
		s.Jobs[0].LastSuccess = began
		s.Jobs[0].Last = &Run{Start: began, End: ended, Warning: "careful", Results: []Result{
			{Source: "/home/a", ProblemCount: 2, Problems: []repo.Problem{{Path: "/home/a/love-letter.txt", Message: "locked"}}},
			{Source: "/home/b", ProblemCount: 3},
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
		!j.LastEnd.Equal(ended) || !j.LastSuccess.Equal(began) || j.Problems != 5 || j.Warning != "careful" {
		t.Errorf("got %+v", j)
	}
	text, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{filepath.Base(target), "love-letter", "/home/a"} {
		if strings.Contains(string(text), private) {
			t.Errorf("the overview has %q: %s", private, text)
		}
	}
}
