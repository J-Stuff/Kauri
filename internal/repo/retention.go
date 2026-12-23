// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/kopia/kopia/fs"
	kopia "github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/repo/maintenance"
	"github.com/kopia/kopia/repo/manifest"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/policy"
	"github.com/kopia/kopia/snapshot/snapshotmaintenance"
	"github.com/kopia/kopia/snapshot/upload"
)

// checkpointInterval is how often a long backup saves its progress.
var checkpointInterval = upload.DefaultCheckpointInterval

// Retention says how many backups of a folder to keep. Zero means none for that rule.
//
// A backup is kept if any rule covers it. Latest counts backups. The others
// keep the last backup of each hour, day, week, month or year, going back that
// many from the newest backup. A period without backups still counts: Daily: 7
// reaches back a week, however few backups that week has. Hours, days, months
// and years are in UTC; weeks start on Monday, local time.
type Retention struct {
	Latest  int `json:"latest,omitempty"`
	Hourly  int `json:"hourly,omitempty"`
	Daily   int `json:"daily,omitempty"`
	Weekly  int `json:"weekly,omitempty"`
	Monthly int `json:"monthly,omitempty"`
	Annual  int `json:"annual,omitempty"`
}

// Prune deletes the backups of source that keep doesn't cover, and returns how
// many it deleted. It only considers backups made by this machine. Call
// Maintain to free their space.
//
// The newest completed backup is always kept. So is the newest of those with the
// fewest problems, because a failing disk can leave most files out of every
// backup since. Backups pinned with the kopia tool or dated in the future are
// also kept. A Retention that is all zero or has a
// negative number is an error. Prune also removes the checkpoints an
// interrupted backup leaves, except recent ones that the next backup can
// resume from. They aren't included in the result.
func (r *Repo) Prune(ctx context.Context, source string, keep Retention) (int, error) {
	if keep == (Retention{}) {
		return 0, errors.New("pruning needs a rule for what to keep")
	}
	if err := keep.Check(); err != nil {
		return 0, err
	}
	source, err := filepath.Abs(source)
	if err != nil {
		return 0, err
	}
	si := snapshot.SourceInfo{Host: r.host, UserName: userName, Path: source}
	rules := keep.policy()

	deleted := 0
	prune := func(ctx context.Context, w kopia.RepositoryWriter) error {
		all, err := snapshot.ListSnapshots(ctx, w, si)
		if err != nil {
			return err
		}
		// The rules count back from the newest backup. One made while the
		// clock was ahead would make every backup since look old.
		now := fs.UTCTimestampFromTime(w.Time())
		var mans []*snapshot.Manifest
		for _, m := range all {
			if !m.StartTime.After(now) {
				mans = append(mans, m)
			}
		}
		rules.ComputeRetentionReasons(mans)
		mans = snapshot.SortByTime(mans, true)
		newest, best := alwaysKeep(mans)
		for _, m := range mans {
			completed := m.IncompleteReason == ""
			if m == newest || m == best { // whatever the rules say
				continue
			}
			// Kopia's rules keep recent checkpoints, also one that was still
			// being saved when its backup finished. That one starts with it.
			leftover := !completed && newest != nil && !m.StartTime.After(newest.StartTime)
			if len(m.RetentionReasons) > 0 && !leftover || len(m.Pins) > 0 {
				continue
			}
			if err := w.DeleteManifest(ctx, m.ID); err != nil {
				return err
			}
			if completed {
				deleted++
			}
		}
		return nil
	}
	err = r.watch.run(ctx, func(ctx context.Context) error {
		return kopia.WriteSession(ctx, r.rep, kopia.WriteSessionOptions{Purpose: "prune"}, prune)
	})
	if err != nil {
		return 0, fmt.Errorf("pruning backups of %s: %w", source, err)
	}
	return deleted, nil
}

// alwaysKeep returns the newest completed backup, and the newest of those with
// the fewest problems. A backup without files says nothing about problems.
func alwaysKeep(newestFirst []*snapshot.Manifest) (newest, best *snapshot.Manifest) {
	fewest := 0
	for _, m := range newestFirst {
		if m.IncompleteReason != "" {
			continue
		}
		if newest == nil {
			newest = m
		}
		if b := toBackup(m); b.Files > 0 && (best == nil || b.ProblemCount < fewest) {
			best, fewest = m, b.ProblemCount
		}
	}
	return newest, best
}

// Check returns an error if a rule has a negative number.
func (k Retention) Check() error {
	if min(k.Latest, k.Hourly, k.Daily, k.Weekly, k.Monthly, k.Annual) < 0 {
		return fmt.Errorf("can't keep a negative number of backups: %s", k)
	}
	return nil
}

// String returns the rules in words, such as "7 daily, 4 weekly".
func (k Retention) String() string {
	var rules []string
	for _, r := range []struct {
		n    int
		name string
	}{
		{k.Latest, "latest"}, {k.Hourly, "hourly"}, {k.Daily, "daily"},
		{k.Weekly, "weekly"}, {k.Monthly, "monthly"}, {k.Annual, "annual"},
	} {
		if r.n != 0 {
			rules = append(rules, fmt.Sprintf("%d %s", r.n, r.name))
		}
	}
	if rules == nil {
		return "all"
	}
	return strings.Join(rules, ", ")
}

func (k Retention) policy() *policy.RetentionPolicy {
	limit := func(n int) *policy.OptionalInt {
		// Kopia overflows on huge numbers and then keeps nothing. A million
		// hours is over a century.
		o := policy.OptionalInt(min(n, 1_000_000))
		return &o
	}
	return &policy.RetentionPolicy{
		KeepLatest:  limit(k.Latest),
		KeepHourly:  limit(k.Hourly),
		KeepDaily:   limit(k.Daily),
		KeepWeekly:  limit(k.Weekly),
		KeepMonthly: limit(k.Monthly),
		KeepAnnual:  limit(k.Annual),
	}
}

// Maintain does whatever repository upkeep is due, which is what frees the
// space of deleted backups. Call it regularly: Kopia waits a day or more
// between the steps, so that it can't delete data another machine is using,
// and space is only freed after a few days.
//
// One machine maintains a repository: the first to call Maintain, or the one
// set with the kopia tool. On any other machine Maintain does nothing and
// returns nil. If the owner is gone for good, or its Config.Computer changed,
// nothing is freed until "kopia maintenance set --owner" names a new one.
func (r *Repo) Maintain(ctx context.Context) error { return r.watch.run(ctx, r.maintain) }

func (r *Repo) maintain(ctx context.Context) error {
	rep, ok := r.rep.(kopia.DirectRepository)
	if !ok {
		return errors.New("maintenance needs direct access to the repository")
	}
	// Another machine may have become the owner since the repository was opened.
	if err := rep.Refresh(ctx); err != nil {
		return err
	}
	params, err := maintenance.GetParams(ctx, rep)
	if err != nil {
		return err
	}
	if params.Owner == "" {
		// Only the kopia tool sets an owner by itself. Without one,
		// maintenance never runs.
		params.Owner = rep.ClientOptions().UsernameAtHost()
		err := kopia.WriteSession(ctx, rep, kopia.WriteSessionOptions{Purpose: "set maintenance owner"},
			func(ctx context.Context, w kopia.RepositoryWriter) error {
				return maintenance.SetParams(ctx, w, params)
			})
		if err != nil {
			return fmt.Errorf("becoming the maintenance owner: %w", err)
		}
	}
	err = kopia.DirectWriteSession(ctx, rep, kopia.WriteSessionOptions{Purpose: "maintenance"},
		func(ctx context.Context, w kopia.DirectRepositoryWriter) error {
			return snapshotmaintenance.Run(ctx, w, maintenance.ModeAuto, false, maintenance.SafetyFull)
		})
	if notOwned := (maintenance.NotOwnedError{}); errors.As(err, &notOwned) {
		slog.Info("another machine maintains this repository", "owner", notOwned.Owner)
		return nil
	}
	if err != nil {
		return fmt.Errorf("maintaining repository: %w", err)
	}
	return nil
}

// keepBackups stops Kopia's uploader from deleting old backups. Each time it
// saves a checkpoint it applies the retention policy stored in the repository.
// Kauri stores none, so that would be Kopia's default. Only Prune may delete.
type keepBackups struct{ kopia.RepositoryWriter }

var _ kopia.RemoteRetentionPolicy = keepBackups{}

// ApplyRetentionPolicy replaces Kopia's own. It deletes nothing.
func (keepBackups) ApplyRetentionPolicy(context.Context, string, bool) ([]manifest.ID, error) {
	return nil, nil
}
