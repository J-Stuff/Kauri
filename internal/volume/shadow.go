// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package volume

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// shadows makes shadow copies with Windows' Volume Shadow Copy Service.
type shadows struct {
	create func(folder string) (id string, err error)
	path   func(id, folder string) (string, error) // where the copy has the folder
	exists func(id string) (bool, error)
	remove func(id string) error
}

// errShadowBusy means that Windows is making another shadow copy.
var errShadowBusy = errors.New("another shadow copy is being made")

func (s *snapshots) takeShadow(ctx context.Context, folder string) (*Snapshot, error) {
	if onNetwork(folder) {
		return nil, fmt.Errorf("%w: %s is on the network", ErrNoSnapshots, folder)
	}
	r := record{id: s.id(), Kind: "vss"}
	for i := 0; ; i++ {
		var id string
		err := s.within(ctx, func(context.Context) error {
			made, err := s.shadows.create(folder)
			if err != nil {
				return err
			}
			// Windows chooses the ID, so the record can't be written earlier. It's
			// written here so that it's there even if nobody waits any longer.
			r := r
			r.Target = made
			if err := s.write(r); err != nil {
				return errors.Join(err, s.shadows.remove(made))
			}
			id = made
			return nil
		})
		if err == nil {
			r.Target = id
			break
		}
		if !errors.Is(err, errShadowBusy) || i == 29 || ctx.Err() != nil {
			return nil, err
		}
		s.pause()
	}
	snap := &Snapshot{
		Kind: r.Kind,
		// Another disk that is mounted in a folder shows as a link, which is
		// reported as a problem.
		Live:    func(string) string { return "" },
		Check:   func(ctx context.Context) error { return s.checkShadow(ctx, r) },
		Release: s.release(ctx, r),
	}
	err := s.within(ctx, func(context.Context) error {
		path, err := s.shadows.path(r.Target, folder)
		if err == nil {
			snap.Path = path
		}
		return err
	})
	if err != nil {
		return nil, errors.Join(err, snap.Release())
	}
	return snap, nil
}

func (s *snapshots) shadowExists(ctx context.Context, r record) (bool, error) {
	var found bool
	err := s.within(ctx, func(context.Context) (err error) {
		found, err = s.shadows.exists(r.Target)
		return err
	})
	return err == nil && found, err
}

func (s *snapshots) checkShadow(ctx context.Context, r record) error {
	found, err := s.shadowExists(ctx, r)
	if err == nil && !found {
		err = errors.New("Windows removed the shadow copy during the backup, probably because it ran out of space")
	}
	return err
}

func (s *snapshots) removeShadow(ctx context.Context, r record) error {
	if s.shadows == nil {
		return ErrNoSnapshots
	}
	found, err := s.shadowExists(ctx, r)
	if err != nil || !found {
		return err
	}
	return s.retry(ctx, func(context.Context) error { return s.shadows.remove(r.Target) })
}

// onNetwork reports whether a path names a Windows file share.
func onNetwork(path string) bool {
	if rest, ok := strings.CutPrefix(path, `\\?\`); ok {
		return strings.HasPrefix(strings.ToUpper(rest), `UNC\`)
	}
	return strings.HasPrefix(path, `\\`) && !strings.HasPrefix(path, `\\.\`)
}
