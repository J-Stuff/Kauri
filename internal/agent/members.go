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
)

// ErrTooSoon means that a job can't run again yet without an administrator.
var ErrTooSoon = errors.New("it made a backup less than an hour ago, and it keeps a fixed number of them; " +
	"only an administrator can run it again this soon")

// Overview is what people who aren't administrators may know about the jobs. It
// leaves out where backups are stored and which files had problems, because
// those can be someone else's. An error can still name a folder.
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
	Error     string    `json:"error,omitempty"`
	Warning   string    `json:"warning,omitempty"`
	Offline   bool      `json:"offline,omitempty"`  // see Run
	Problems  int       `json:"problems,omitempty"` // files that couldn't be backed up

	LastSuccess time.Time `json:"lastSuccess,omitzero"`
}

// Overview says how the jobs are doing.
func (a *Agent) Overview() Overview {
	a.mu.Lock()
	defer a.mu.Unlock()
	o := Overview{Jobs: []JobOverview{}}
	for _, j := range a.state.Jobs {
		v := JobOverview{
			Name: j.Name, Repository: j.Repository, Schedule: j.Schedule,
			Waiting: slices.Contains(a.asked, j.Name), LastSuccess: j.LastSuccess,
		}
		if j.Name == a.running {
			v.Running = a.since
		}
		if l := j.Last; l != nil {
			v.LastStart, v.LastEnd = l.Start, l.End
			v.Error, v.Warning, v.Offline = l.Error, l.Warning, l.Offline
			for _, r := range l.Results {
				v.Problems += r.ProblemCount
			}
		}
		o.Jobs = append(o.Jobs, v)
	}
	return o
}

// AskToRun has Run do a job as soon as it can, and doesn't wait for it. It does
// nothing if the job is already running or waiting. It's safe to offer to people
// who aren't administrators: see tooSoon.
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
	if a.tooSoon(j) {
		return fmt.Errorf("job %q: %w", name, ErrTooSoon)
	}
	a.asked = append(a.asked, name)
	select {
	case a.wake <- struct{}{}:
	default: // it has been told already
	}
	return nil
}

// tooSoon reports whether running a job again could push good backups out too
// quickly. A job that keeps its latest 7 backups would lose all of them if
// malware first encrypted the files and then asked for 7 more. The other rules
// keep one backup for each hour, day or longer, so more of them don't matter.
func (a *Agent) tooSoon(j *Job) bool {
	return j.Keep.Latest > 0 && j.Last != nil && slices.ContainsFunc(j.Last.Results, func(r Result) bool {
		return r.BackupID != "" && a.now().Sub(r.Start) < time.Hour
	})
}

// runAsked runs the jobs from AskToRun, one after another.
func (a *Agent) runAsked(ctx context.Context) {
	for ctx.Err() == nil {
		a.mu.Lock()
		if len(a.asked) == 0 {
			a.mu.Unlock()
			return
		}
		name := a.asked[0]
		j := a.state.job(name)
		// Things may have changed while it waited.
		skip := j == nil || a.tooSoon(j)
		a.mu.Unlock()

		if skip {
			slog.Info("a requested job isn't needed any more", "job", name)
		} else {
			a.runAndLog(ctx, name, false)
		}
		a.mu.Lock()
		a.asked = slices.DeleteFunc(a.asked, func(s string) bool { return s == name })
		a.mu.Unlock()
	}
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
