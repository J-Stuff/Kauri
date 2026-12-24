// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/volume"
)

const (
	// checkEvery is how often a repository gets a quick check by itself. A week
	// is soon enough to still have older copies of what is lost, and to get new
	// ones while the files are still there. The check reads no file data, so it
	// costs little on storage that charges for each request.
	checkEvery = 7 * 24 * time.Hour

	// checkPatience is how long such a check waits for a moment without a backup.
	checkPatience = 24 * time.Hour
)

// Checks says what is known about whether a repository's backups can still be
// restored.
type Checks struct {
	// The last checks that worked. A full check replaces any quick one before it.
	Quick *Check `json:"quick,omitempty"`
	Full  *Check `json:"full,omitempty"`

	// Failed is the last check, if it didn't work.
	Failed *FailedCheck `json:"failed,omitempty"`
}

// Check is a check that worked, whether or not it found damage.
type Check struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Backups int       `json:"backups"` // how many there were

	// Damaged lists the backups that can't be restored completely, couldn't be
	// read or are missing, without the names of the files.
	Damaged []repo.DamagedBackup `json:"damaged,omitempty"`
}

// FailedCheck is a check that couldn't be finished.
type FailedCheck struct {
	Start time.Time `json:"start"`
	Error string    `json:"error"`
}

// Damaged lists the backups that are known to be damaged. A quick check can't
// see everything, so what a full one found before it still counts.
func (c Checks) Damaged() (list []repo.DamagedBackup) {
	for _, check := range []*Check{c.Full, c.Quick} {
		if check == nil {
			continue
		}
		for _, d := range check.Damaged {
			if !slices.ContainsFunc(list, func(o repo.DamagedBackup) bool { return o.ID == d.ID }) {
				list = append(list, d)
			}
		}
	}
	return list
}

// Check finds out whether the backups in a repository can still be restored, and
// remembers the result. See repo.Repo.Check.
func (a *Agent) Check(ctx context.Context, repository string, full bool) (repo.CheckResult, error) {
	// Its own turn, because it can take hours and restores must not wait for it.
	if err := a.checking.take(ctx); err != nil {
		return repo.CheckResult{}, err
	}
	defer a.checking.release()

	a.mu.Lock()
	before := a.state // update never changes what is in it, only replaces it
	a.mu.Unlock()
	start := a.now()
	var res repo.CheckResult
	err := a.read(ctx, repository, "check", func(r *repo.Repo) (err error) {
		res, err = r.Check(ctx, full)
		return err
	})
	if ctx.Err() != nil {
		return repo.CheckResult{}, ctx.Err()
	}
	r := before.repository(repository)
	if r == nil || errors.Is(err, volume.ErrOffline) {
		return repo.CheckResult{}, err // this says nothing about the backups
	}
	if err == nil {
		res.Damaged = append(res.Damaged, before.missing(*r, res.Backups)...)
	}
	saveErr := a.update(func(s *state) error {
		// It may have been removed meanwhile, and another one given its name.
		if now := s.repository(repository); now != nil && now.ID == r.ID {
			res.Damaged = slices.DeleteFunc(res.Damaged, func(d repo.DamagedBackup) bool { return s.gone[d.ID] })
			if _, ok := s.Made[r.ID]; !ok && err == nil {
				s.adopt(*r, res.Backups)
			}
			now.Checks = now.Checks.after(start, a.now(), full, res, err)
		}
		return nil
	})
	return res, errors.Join(err, saveErr)
}

// after returns c with the outcome of another check.
func (c Checks) after(start, end time.Time, full bool, res repo.CheckResult, err error) Checks {
	if err != nil {
		c.Failed = &FailedCheck{Start: start, Error: err.Error()}
		return c
	}
	check := &Check{Start: start, End: end, Backups: len(res.Backups), Damaged: slices.Clone(res.Damaged)}
	for i := range check.Damaged {
		check.Damaged[i].Problems = nil // too much to save with every change of the state
	}
	if full {
		return Checks{Full: check}
	}
	c.Quick, c.Failed = check, nil
	// Any check sees what is missing, so this one knows better. But damage stays,
	// also if the backup is no longer there: that is no better.
	c.Full = c.Full.without(func(d repo.DamagedBackup) bool { return d.Missing })
	return c
}

// without returns c without some of the damaged backups. c itself is part of a
// state that others may be reading.
func (c *Check) without(which func(repo.DamagedBackup) bool) *Check {
	if c == nil {
		return nil
	}
	left := *c
	left.Damaged = slices.DeleteFunc(slices.Clone(c.Damaged), which)
	return &left
}

// checkByItself does a quick check of each repository when it's due, until ctx
// is done. It runs next to the loop for jobs, so that it can't delay a backup.
func (a *Agent) checkByItself(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for ctx.Err() == nil {
		a.checkDue(ctx)
		select {
		case <-tick.C:
		case <-ctx.Done():
		}
	}
}

func (a *Agent) checkDue(ctx context.Context) {
	for _, r := range a.Status().Repositories {
		s := a.Status()
		used := slices.ContainsFunc(s.Jobs, func(j Job) bool { return j.Repository == r.Name && j.Last != nil })
		now := a.now()
		late := now.Sub(r.nextCheck(now))
		if !used || late < 0 || s.Running != "" && late < checkPatience {
			continue
		}
		// The state doesn't say so if it couldn't be saved.
		if since := now.Sub(a.tried[r.ID]); since >= 0 && since < retryAfter {
			continue
		}
		res, err := a.Check(ctx, r.Name, false)
		if !errors.Is(err, volume.ErrOffline) {
			a.tried[r.ID] = a.now()
		}
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, volume.ErrOffline): // the job says so already
		case err != nil:
			slog.Error("the check of a repository failed", "repository", r.Name, "error", err)
		case len(res.Damaged) > 0:
			slog.Error("some backups are damaged or missing", "repository", r.Name, "bad", len(res.Damaged), "listed", len(res.Backups))
		default:
			slog.Info("a repository was checked", "repository", r.Name, "backups", len(res.Backups))
		}
	}
}

// nextCheck says when a repository is due for a quick check.
func (r Repository) nextCheck(now time.Time) time.Time {
	last, wait := r.Created, checkEvery
	switch c := r.Checks; {
	case c.Failed != nil:
		last, wait = c.Failed.Start, retryAfter
	case c.Quick != nil:
		last = c.Quick.Start
	case c.Full != nil:
		last = c.Full.Start
	}
	if last.After(now) {
		return now // the clock was set back, so last says nothing useful
	}
	return last.Add(wait)
}
