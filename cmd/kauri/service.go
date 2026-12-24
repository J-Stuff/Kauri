// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/api"
	"github.com/j-stuff/kauri/internal/privatedir"
)

func serviceRun(args []string) error {
	o := newOptions()
	dir := o.String("state", "", "")
	if _, err := o.parse(args, 0); err != nil {
		return err
	}
	if *dir == "" {
		var err error
		if *dir, err = defaultStateDir(); err != nil {
			return err
		}
	}
	return runService(func(ctx context.Context, ready func()) error { return serve(ctx, *dir, o.address, ready) })
}

// lockState keeps a second service, at another address, out of the state folder.
// The system drops the lock when the program ends, however that happens.
func lockState(dir string) (unlock func(), err error) {
	l := flock.New(filepath.Join(dir, "lock"), flock.SetPermissions(0o600))
	locked, err := l.TryLock()
	if err != nil {
		return nil, fmt.Errorf("locking the state folder: %w", err)
	}
	if !locked {
		return nil, fmt.Errorf("another service is already using %s", dir)
	}
	return func() { l.Close() }, nil //nolint:errcheck // the program is about to end
}

// serve runs jobs and answers the command line until ctx is done. It calls ready
// once nothing is left that could stop it from starting.
func serve(ctx context.Context, dir, address string, ready func()) error {
	l, err := api.Listen(address)
	if err != nil {
		return err
	}
	defer l.Close()
	if err := privatedir.Make(dir); err != nil {
		return err
	}
	unlock, err := lockState(dir)
	if err != nil {
		return err
	}
	defer unlock()
	a, err := agent.New(dir)
	if err != nil {
		return err
	}
	ready()
	slog.Info("the service has started", "version", version(), "state", dir)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Backups matter more than this, so the service runs without it if need be.
	members, err := api.ListenMembers(address)
	switch {
	case err == nil:
		go func() {
			if err := api.ServeMembers(ctx, members, a); err != nil {
				slog.Warn("people who aren't administrators can't reach the service", "error", err)
			}
		}()
	case errors.Is(err, api.ErrNoGroup):
		slog.Info("only administrators can reach the service", "reason", err)
	default:
		slog.Warn("people who aren't administrators can't reach the service", "error", err)
	}
	jobs := make(chan struct{})
	go func() {
		defer close(jobs)
		a.Run(ctx)
	}()
	err = api.Serve(ctx, l, a)
	cancel()
	select {
	case <-jobs:
	case <-time.After(20 * time.Second):
		err = errors.Join(err, errors.New("a backup didn't stop in time; its next run starts over"))
	}
	slog.Info("the service has stopped")
	return err
}
