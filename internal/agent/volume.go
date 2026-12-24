// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/volume"
)

// volumes finds disks. Tests replace it.
type volumes struct {
	identify func(path string) (volume.Place, error)
	find     func(volume.Place) (string, error)
	onSystem func(path string) bool
}

// locate finds where a repository's disk is now. Log in first.
func (a *Agent) locate(ctx context.Context, r Repository) (Repository, error) {
	if r.Place == (volume.Place{}) {
		return r, nil
	}
	path, err := a.volumes.find(r.Place)
	if err == nil {
		r.Target.Path = path
		return r, nil
	}
	// The disk may have got a new name, or only be mounted when it's used.
	if id, wrong := repo.Identify(ctx, repo.Config{Path: r.Target.Path}); wrong == nil && id == r.ID {
		return r, nil
	}
	return r, fmt.Errorf("%w: repository %q was at %s", err, r.Name, r.Target.Path)
}

// online reports whether it's worth trying to use a repository.
func (a *Agent) online(ctx context.Context, name string) bool {
	r := a.Status().repository(name)
	if r == nil {
		return true
	}
	_, err := a.locate(ctx, *r)
	return err == nil
}

// remember saves where a repository was just found.
func (a *Agent) remember(r Repository) {
	r.Place = a.identify(r)
	if old := a.Status().repository(r.Name); old == nil || old.Place == r.Place && old.Target.Path == r.Target.Path {
		return
	}
	err := a.update(func(s *state) error {
		if now := s.repository(r.Name); now != nil && now.ID == r.ID {
			now.Place, now.Target.Path = r.Place, r.Target.Path
		}
		return nil
	})
	if err != nil {
		slog.Warn("can't save where a repository is", "repository", r.Name, "error", err)
	}
}

func (a *Agent) identify(r Repository) volume.Place {
	if r.Target.Path == "" {
		return volume.Place{}
	}
	p, err := a.volumes.identify(r.Target.Path)
	if err != nil {
		slog.Warn("can't tell which disk a repository is on", "repository", r.Name, "error", err)
		return r.Place // what was known is better than nothing
	}
	return p
}
