// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"
	"golang.org/x/sys/windows/svc/mgr"
)

func defaultStateDir() (string, error) {
	// Not the ProgramData variable, which whoever starts the program can change.
	base, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	return filepath.Join(base, "Kauri"), err
}

func isAdmin() bool { return windows.GetCurrentProcessToken().IsElevated() }

// runService runs until Windows, or Ctrl+C in a prompt, asks it to stop. As a
// Windows service it logs to the Application event log.
func runService(serve func(ctx context.Context, ready func()) error) error {
	isService, err := svc.IsWindowsService()
	if err != nil {
		return err
	}
	if !isService {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return serve(ctx, func() {})
	}
	const name = "Kauri"
	// Fails if it is already registered, which is fine.
	_ = eventlog.InstallAsEventCreate(name, eventlog.Error|eventlog.Warning|eventlog.Info)
	log, err := eventlog.Open(name)
	if err != nil {
		return err
	}
	defer log.Close()
	slog.SetDefault(slog.New(slog.NewTextHandler(eventWriter{log}, nil)))
	return svc.Run(name, handler(serve))
}

// handler answers the Windows service manager.
type handler func(ctx context.Context, ready func()) error

func (serve handler) Execute(args []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	status <- svc.Status{State: svc.StartPending, WaitHint: 60_000}
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- serve(ctx, func() { close(ready) }) }()
	stopping := false
	for {
		select {
		case <-ready:
			ready = nil
			status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
			if err := restartOnFailure(args[0]); err != nil {
				slog.Warn("Windows won't restart the service if it fails", "error", err)
			}
		case err := <-done:
			if err != nil && stopping {
				// Reporting a failure would make Windows start it again.
				slog.Error("the service had trouble stopping", "error", err)
				return false, 0
			}
			if err != nil {
				slog.Error("the service failed", "error", err)
				return true, 1
			}
			return false, 0
		case r := <-requests:
			switch r.Cmd {
			case svc.Interrogate:
				status <- r.CurrentStatus
			case svc.Stop, svc.Shutdown:
				stopping = true
				status <- svc.Status{State: svc.StopPending, WaitHint: 45_000}
				cancel()
			}
		}
	}
}

// restartOnFailure tells Windows to start the service again a minute after it
// fails. It leaves the setting alone if someone has already chosen one.
func restartOnFailure(name string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect() //nolint:errcheck // only read from by now
	s, err := m.OpenService(name)
	if err != nil {
		return err
	}
	defer s.Close()
	if actions, err := s.RecoveryActions(); err != nil || len(actions) > 0 {
		return err
	}
	const day = 24 * 60 * 60
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: time.Minute}}, day); err != nil {
		return err
	}
	// Otherwise Windows only does it after a crash.
	return s.SetRecoveryActionsOnNonCrashFailures(true)
}

// eventWriter sends each line of the log to the Windows event log.
type eventWriter struct{ log *eventlog.Log }

func (w eventWriter) Write(line []byte) (int, error) {
	const eventID = 1
	send := w.log.Info
	switch s := string(line); {
	case strings.Contains(s, " level=ERROR "):
		send = w.log.Error
	case strings.Contains(s, " level=WARN "):
		send = w.log.Warning
	}
	return len(line), send(eventID, string(line))
}
