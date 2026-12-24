// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
)

// madeBackup is a backup that this computer has made.
type madeBackup struct {
	ID     string    `json:"id"`
	Source string    `json:"source"`
	Start  time.Time `json:"start"`
}

func madeBackups(list []repo.Backup) (made []madeBackup) {
	for _, b := range list {
		made = append(made, madeBackup{b.ID, b.Source, b.Start})
	}
	return made
}

// finder returns a function that says whether a backup is in list. Pinning one
// with the kopia tool gives it another ID, but not another folder or start.
func finder(list []madeBackup) func(madeBackup) bool {
	type run struct {
		source string
		start  int64
	}
	ids, runs := map[string]bool{}, map[run]bool{}
	for _, b := range list {
		ids[b.ID], runs[run{b.Source, b.Start.UnixNano()}] = true, true
	}
	return func(b madeBackup) bool { return ids[b.ID] || runs[run{b.Source, b.Start.UnixNano()}] }
}

// own returns the backups in list that this computer made.
func (s *state) own(list []repo.Backup) []madeBackup {
	return madeBackups(slices.DeleteFunc(slices.Clone(list), func(b repo.Backup) bool { return b.Host != s.Computer }))
}

// expected returns the backups that should be in a repository, which lists list.
func (s *state) expected(r Repository, list []repo.Backup) []madeBackup {
	if made, ok := s.Made[r.ID]; ok {
		return made
	}
	// An earlier version only saved the last backup of each folder, and didn't
	// say what it deleted. It never deleted one without a newer one.
	var last []madeBackup
	own := s.own(list)
	for _, j := range s.Jobs {
		if j.Repository != r.Name || j.Last == nil {
			continue
		}
		for _, res := range j.Last.Results {
			if res.BackupID != "" && !slices.ContainsFunc(own, func(b madeBackup) bool {
				return b.Source == res.Source && b.ID != res.BackupID && b.Start.After(res.Start)
			}) {
				last = append(last, madeBackup{res.BackupID, res.Source, res.Start})
			}
		}
	}
	return last
}

// missing returns the backups that should be in a repository but aren't in list.
// If part of its index is lost, a repository doesn't know that there were more.
func (s *state) missing(r Repository, list []repo.Backup) (missing []repo.DamagedBackup) {
	listed := finder(s.own(list))
	for _, b := range s.expected(r, list) {
		// The name of the computer may have changed under the first beta.
		if listed(b) || slices.ContainsFunc(list, func(l repo.Backup) bool { return l.ID == b.ID }) {
			continue
		}
		missing = append(missing, repo.DamagedBackup{
			ID: b.ID, Source: b.Source, Start: b.Start, ProblemCount: 1, Missing: true,
			Problems: []repo.Problem{{Path: ".", Message: "the repository no longer lists this backup, and Kauri didn't delete it. " +
				"That is only fine if someone deleted it on purpose"}},
		})
	}
	slices.SortStableFunc(missing, func(a, b repo.DamagedBackup) int { return a.Start.Compare(b.Start) })
	return missing
}

// adopt makes this computer's backups in list expected from now on, next to
// those that already were. One that is missing stays expected.
func (s *state) adopt(r Repository, list []repo.Backup) {
	own := slices.DeleteFunc(s.own(list), func(b madeBackup) bool { return s.gone[b.ID] })
	listed := finder(own)
	lost := slices.DeleteFunc(slices.Clone(s.expected(r, list)), func(b madeBackup) bool { return listed(b) || s.gone[b.ID] })
	s.Made[r.ID] = append(lost, own...)
}

// rememberBackups saves which backups a repository has after a job.
func (a *Agent) rememberBackups(ctx context.Context, opened *repo.Repo, r Repository) error {
	list, err := opened.Backups(ctx)
	if err == nil {
		err = a.update(func(s *state) error {
			for _, b := range list {
				delete(s.gone, b.ID) // it was to be deleted, but that failed
			}
			s.adopt(r, list)
			return nil
		})
	}
	if err != nil {
		return fmt.Errorf("remembering which backups there are: %w", err)
	}
	return nil
}

// forget makes backups that are deleted on purpose no longer expected, and
// drops what checks said about them.
func (a *Agent) forget(repositoryID string, old []madeBackup) error {
	return a.update(func(s *state) error {
		is := finder(old)
		for _, b := range old {
			s.gone[b.ID] = true
		}
		if made, ok := s.Made[repositoryID]; ok {
			s.Made[repositoryID] = slices.DeleteFunc(slices.Clone(made), is)
		}
		for i := range s.Repositories {
			if r := &s.Repositories[i]; r.ID == repositoryID {
				bad := func(d repo.DamagedBackup) bool { return s.gone[d.ID] }
				r.Checks.Quick, r.Checks.Full = r.Checks.Quick.without(bad), r.Checks.Full.without(bad)
			}
		}
		return nil
	})
}

// AcceptMissing takes note that the backups that the last checks missed were
// deleted on purpose. Later checks don't report them again.
func (a *Agent) AcceptMissing(repository string) error {
	r := a.Status().repository(repository)
	if r == nil {
		return fmt.Errorf("repository %q: %w", repository, ErrNotFound)
	}
	var missing []madeBackup
	for _, check := range []*Check{r.Checks.Full, r.Checks.Quick} {
		if check == nil {
			continue
		}
		for _, d := range check.Damaged {
			if d.Missing {
				missing = append(missing, madeBackup{d.ID, d.Source, d.Start})
			}
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return a.forget(r.ID, missing)
}
