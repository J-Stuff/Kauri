// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
)

// ErrKeepsTooFew means that only an administrator can ask for a job.
var ErrKeepsTooFew = errors.New("only an administrator can run this job by hand, because it keeps few backups " +
	"and running it often could push out the good ones; that's different with a rule that keeps at least " +
	"7 daily backups, or 3 weekly, monthly or annual ones")

// Overview is what people who aren't administrators may know about the jobs. It
// leaves out errors and warnings, because they can name folders and say where
// the backups are, and those can be someone else's.
type Overview struct {
	Jobs []JobOverview `json:"jobs"`
}

// JobOverview is one job in an Overview.
type JobOverview struct {
	Name       string    `json:"name"`
	Repository string    `json:"repository"`
	Schedule   Schedule  `json:"schedule"`
	Running    time.Time `json:"running,omitzero"`  // since when it has been running, if it is
	Waiting    bool      `json:"waiting,omitempty"` // someone asked for it, and it hasn't finished

	// The last run.
	LastStart time.Time `json:"lastStart,omitzero"`
	LastEnd   time.Time `json:"lastEnd,omitzero"`
	Failed    bool      `json:"failed,omitempty"`
	Warned    bool      `json:"warned,omitempty"`   // the upkeep after it failed
	Offline   bool      `json:"offline,omitempty"`  // see Run
	Problems  int       `json:"problems,omitempty"` // files that couldn't be backed up

	SnapshotWarned bool `json:"snapshotWarned,omitempty"`
	FilesGone      bool `json:"filesGone,omitempty"` // most files, since an earlier backup

	// Its repository.
	Damaged     bool `json:"damaged,omitempty"`     // some backups can't be restored completely
	CheckFailed bool `json:"checkFailed,omitempty"` // nobody knows whether they can

	LastSuccess time.Time `json:"lastSuccess,omitzero"`
}

// Overview says how the jobs are doing.
func (a *Agent) Overview() Overview {
	o := a.Status().Overview()
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range o.Jobs {
		o.Jobs[i].Waiting = slices.Contains(a.asked, o.Jobs[i].Name)
	}
	return o
}

// Overview is the part of the status that isn't only for administrators. It
// doesn't know which jobs are waiting.
func (s Status) Overview() Overview {
	o := Overview{Jobs: []JobOverview{}}
	for _, j := range s.Jobs {
		v := JobOverview{Name: j.Name, Repository: j.Repository, Schedule: j.Schedule, LastSuccess: j.LastSuccess}
		if j.Name == s.Running {
			v.Running = s.RunningSince
		}
		if l := j.Last; l != nil {
			v.LastStart, v.LastEnd = l.Start, l.End
			v.Failed, v.Warned, v.Offline = l.Error != "", l.Warning != "", l.Offline
			for _, r := range l.Results {
				v.Problems += r.ProblemCount
				v.SnapshotWarned = v.SnapshotWarned || r.Warning != ""
				v.FilesGone = v.FilesGone || r.FilesBefore > 0
			}
		}
		if r := s.repository(j.Repository); r != nil {
			v.Damaged, v.CheckFailed = len(r.Checks.Damaged()) > 0, r.Checks.Failed != nil
		}
		o.Jobs = append(o.Jobs, v)
	}
	return o
}

// AskToRun has Run do a job as soon as it can, and doesn't wait for it. It does
// nothing if the job is already running or waiting. It's safe to offer to people
// who aren't administrators: see outlastsRequests.
func (a *Agent) AskToRun(name string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	j := a.state.job(name)
	if j == nil {
		return fmt.Errorf("job %q: %w", name, ErrNotFound)
	}
	if a.running == name || slices.Contains(a.asked, name) {
		return nil
	}
	if !outlastsRequests(j.Keep) {
		return fmt.Errorf("job %q: %w", name, ErrKeepsTooFew)
	}
	a.asked = append(a.asked, name)
	select {
	case a.wake <- struct{}{}:
	default: // it has been told already
	}
	return nil
}

// outlastsRequests reports whether a rule still keeps the good backups for
// about a week, however often someone asks for more. Malware could encrypt the
// files first and then ask. With a rule for the latest 7 or for 7 hours, the good
// backups would soon be gone. A rule for 7 days keeps only the newest of each
// day, so it takes 7 days. For weeks and longer it takes one more, because the
// change from one to the next can come right after the first bad backup.
func outlastsRequests(keep repo.Retention) bool {
	return keep == (repo.Retention{}) || keep.Daily >= 7 || max(keep.Weekly, keep.Monthly, keep.Annual) >= 3
}

// runAsked runs the first of the jobs from AskToRun, and reports whether there
// are more.
func (a *Agent) runAsked(ctx context.Context) (more bool) {
	a.mu.Lock()
	if len(a.asked) == 0 {
		a.mu.Unlock()
		return false
	}
	name := a.asked[0]
	j := a.state.job(name)
	// Things may have changed while it waited.
	skip := j == nil || !outlastsRequests(j.Keep)
	a.mu.Unlock()

	if skip {
		slog.Info("a requested job can't run any more", "job", name)
	} else {
		a.runAndLog(ctx, name, false)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = slices.DeleteFunc(a.asked, func(s string) bool { return s == name })
	return len(a.asked) > 0
}

// runAndLog runs a job that nobody is waiting for. See runJob.
func (a *Agent) runAndLog(ctx context.Context, name string, onlyDue bool) {
	if run, err := a.runJob(ctx, name, onlyDue); run.Offline {
		slog.Warn("job skipped", "job", name, "reason", err)
	} else if err != nil {
		slog.Error("job failed", "job", name, "error", err)
	} else {
		slog.Info("job finished", "job", name, "took", run.End.Sub(run.Start), "warning", run.Warning)
	}
}
