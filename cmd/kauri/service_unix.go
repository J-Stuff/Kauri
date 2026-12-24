// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

func defaultStateDir() (string, error) { return "/var/lib/kauri", nil }

func isAdmin() bool { return os.Geteuid() == 0 }

// runService runs until systemd, or Ctrl+C, asks it to stop. The log goes to
// standard error, where systemd picks it up.
func runService(serve func(ctx context.Context, ready func()) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serve(ctx, func() {})
}
