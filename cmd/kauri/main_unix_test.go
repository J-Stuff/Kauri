// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/agent"
)

const shortTemp = "/tmp"

func serviceAddress(base string) string { return filepath.Join(base, "run", "s") }

func requireServiceRights(*testing.T) {}

// Closing the terminal must not stop a restore before it has cleaned up.
func TestClosingTheTerminalCancels(t *testing.T) {
	err := cancellable(func(ctx context.Context) error {
		if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Second):
			return errors.New("nothing happened")
		}
	})
	if err == nil || err.Error() != "cancelled" {
		t.Errorf("got %v", err)
	}
}

func TestCancelledButNotCleanedUp(t *testing.T) {
	err := cancellable(func(ctx context.Context) error {
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			return err
		}
		<-ctx.Done()
		return errors.Join(ctx.Err(), fmt.Errorf("%w: locked", agent.ErrLeftBehind))
	})
	if !errors.Is(err, agent.ErrLeftBehind) {
		t.Errorf("got %v", err)
	}
}

func TestBackupsShowsWhatWasLeftOut(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a file that the service can't read")
	}
	c := startService(t)
	c.repository("disk")
	docs := filepath.Join(c.dir, "docs")
	if err := os.Mkdir(docs, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(docs, "good"), "x")
	write(t, filepath.Join(docs, "secret"), "x")
	c.must("", "job", "set", "docs", "--repo", "disk", "--source", "docs")
	c.must("", "backup", "docs")
	if out := c.must("", "backups", "disk"); strings.Contains(out, "left out") {
		t.Errorf("a complete backup is listed as:\n%s", out)
	}
	if err := os.Chmod(filepath.Join(docs, "secret"), 0); err != nil {
		t.Fatal(err)
	}
	c.must("", "backup", "docs")
	if out := c.must("", "backups", "disk"); strings.Count(out, "1 left out") != 1 {
		t.Errorf("a backup without one file is listed as:\n%s", out)
	}
}
