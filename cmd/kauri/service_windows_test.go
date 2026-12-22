// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// TestInstalledWindowsService runs Kauri the way an installer will: as a real
// service, under LocalSystem. It backs up a file that another program has
// locked, which needs a volume snapshot. It needs administrator rights. Set
// KAURI_TEST_VSS=1 to run it.
func TestInstalledWindowsService(t *testing.T) {
	if os.Getenv("KAURI_TEST_VSS") == "" {
		t.Skip("KAURI_TEST_VSS is not set")
	}
	requireServiceRights(t)
	base, err := os.MkdirTemp("", "kauri")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	c := cli{t: t, bin: build(t), address: serviceAddress(base), dir: t.TempDir()}

	m, err := mgr.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect()
	// With no account named, Windows uses LocalSystem.
	s, err := m.CreateService("kauri-service-test", c.bin, mgr.Config{StartType: mgr.StartManual},
		"service", "run", "--state", filepath.Join(base, "state"), "--address", c.address)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defer s.Delete()
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer stopService(t, s)
	c.waitUntilReady()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		actions, err := s.RecoveryActions()
		always, alwaysErr := s.RecoveryActionsOnNonCrashFailures()
		if err == nil && alwaysErr == nil && always && len(actions) == 1 && actions[0].Type == mgr.ServiceRestart {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after a failure Windows would do %+v, always: %v; %v, %v", actions, always, err, alwaysErr)
		}
	}

	const content = "open in another program"
	docs := filepath.Join(c.dir, "docs")
	if err := os.Mkdir(docs, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(docs, "mail.pst"), content)
	f, err := os.Open(filepath.Join(docs, "mail.pst"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	err = windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, math.MaxUint32, math.MaxUint32, &windows.Overlapped{})
	if err != nil {
		t.Fatal(err)
	}

	c.repository("disk")
	c.must("", "job", "set", "docs", "--repo", "disk", "--source", "docs", "--require-snapshot")
	t.Logf("%s", c.must("", "backup", "docs"))
	id := idPattern.FindString(c.must("", "backups", "disk"))
	c.must("", "restore", "disk", id, "restored")
	if got, err := os.ReadFile(filepath.Join(c.dir, "restored", "mail.pst")); err != nil || string(got) != content {
		t.Errorf("restored %q, %v", got, err)
	}
}

// Windows must not say that the service runs before it does, and must not start
// it again after someone stopped it.
func TestWindowsServiceStates(t *testing.T) {
	broken := errors.New("broken")
	run := func(serve handler) (chan svc.ChangeRequest, chan svc.Status, chan uint32) {
		requests, status, code := make(chan svc.ChangeRequest), make(chan svc.Status, 10), make(chan uint32, 1)
		go func() {
			_, c := serve.Execute([]string{"kauri-no-such-service"}, requests, status)
			code <- c
		}()
		if s := <-status; s.State != svc.StartPending {
			t.Errorf("the first state is %+v", s)
		}
		return requests, status, code
	}

	_, status, code := run(func(context.Context, func()) error { return broken })
	if c := <-code; c == 0 || len(status) != 0 {
		t.Errorf("a service that can't start ended with code %d and %d more states", c, len(status))
	}

	requests, status, code := run(func(ctx context.Context, ready func()) error {
		ready()
		<-ctx.Done()
		return broken
	})
	if s := <-status; s.State != svc.Running || s.Accepts&svc.AcceptStop == 0 {
		t.Errorf("once ready, the state is %+v", s)
	}
	requests <- svc.ChangeRequest{Cmd: svc.Stop}
	if s := <-status; s.State != svc.StopPending {
		t.Errorf("after a request to stop, the state is %+v", s)
	}
	if c := <-code; c != 0 {
		t.Errorf("trouble while stopping gave code %d, which makes Windows start it again", c)
	}
}

func stopService(t *testing.T, s *mgr.Service) {
	status, err := s.Control(svc.Stop)
	for deadline := time.Now().Add(time.Minute); err == nil && status.State != svc.Stopped; status, err = s.Query() {
		if time.Now().After(deadline) {
			t.Error("the service didn't stop")
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Errorf("stopping the service: %v", err)
	} else if status.Win32ExitCode != 0 || status.ServiceSpecificExitCode != 0 {
		t.Errorf("the service ended with an error: %+v", status)
	}
}
