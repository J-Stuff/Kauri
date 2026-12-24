// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/agent"
)

// serve runs a real agent behind a real listener. The returned function stops
// it and waits.
func serve(t *testing.T, address string) (stop func()) {
	t.Helper()
	a, err := agent.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l, err := Listen(address)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, l, a) }()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(30 * time.Second):
			t.Error("Serve didn't stop")
		}
	}
	t.Cleanup(stop)
	return stop
}

func TestBackUpAndRestoreThroughTheAPI(t *testing.T) {
	ctx := context.Background()
	address := testAddress(t)
	serve(t, address)
	c := NewClient(address)

	created, err := CreateRepository.Call(ctx, c, NewRepository{Name: "disk", Target: agent.Target{Path: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	key := regexp.MustCompile(`([0-9A-Z]{4}-){7}[0-9A-Z]{4}`).FindString(created.Text)
	groups := strings.Split(key, "-")
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "f.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	job := agent.Job{Name: "docs", Repository: "disk", Sources: []string{src}}

	// What went wrong has to reach the person at the other end.
	if _, err := SetJob.Call(ctx, c, job); err == nil || !strings.Contains(err.Error(), agent.ErrNotConfirmed.Error()) {
		t.Fatalf("SetJob before confirming the key: %v", err)
	}
	if _, err := ConfirmRepository.Call(ctx, c, Confirmation{Name: "disk", Typed: groups[created.ConfirmGroup-1]}); err != nil {
		t.Fatal(err)
	}
	if _, err := SetJob.Call(ctx, c, job); err != nil {
		t.Fatal(err)
	}
	run, err := RunJob.Call(ctx, c, Name{"docs"})
	if err != nil || run.Error != "" {
		t.Fatalf("RunJob: %+v, %v", run, err)
	}
	backups, err := ListBackups.Call(ctx, c, Name{"disk"})
	if err != nil || len(backups) != 1 || backups[0].ID != run.Results[0].BackupID {
		t.Fatalf("got backups %+v, %v, want the one from %+v", backups, err, run)
	}
	for _, full := range []bool{false, true} {
		res, err := Check.Call(ctx, c, CheckRequest{Repository: "disk", Full: full})
		if err != nil || len(res.Backups) != 1 || len(res.Damaged) != 0 {
			t.Errorf("Check, full %v: %+v, %v", full, res, err)
		}
	}
	if _, err := Check.Call(ctx, c, CheckRequest{Repository: "disk", AcceptMissing: true}); err != nil {
		t.Errorf("Check, with nothing missing to accept: %v", err)
	}
	dest := filepath.Join(t.TempDir(), "restored")
	if _, err := Restore.Call(ctx, c, RestoreRequest{Repository: "disk", BackupID: backups[0].ID, Folder: dest}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "f.txt")); err != nil || string(got) != "hello" {
		t.Errorf("restored %q, %v", got, err)
	}
	status, err := GetStatus.Call(ctx, c, None{})
	if err != nil || len(status.Jobs) != 1 || status.Jobs[0].Last == nil {
		t.Errorf("status: %+v, %v", status, err)
	}

	// A failed run has details worth showing, so it is a result, not an error.
	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	run, err = RunJob.Call(ctx, c, Name{"docs"})
	if err != nil || run.Error == "" || len(run.Results) != 1 || run.Results[0].Error == "" {
		t.Errorf("a run without its folder: %+v, %v", run, err)
	}
}

// slowService has one request that only ends when it is cancelled.
func slowService(t *testing.T) (call func(context.Context) error, entered, ended chan struct{}, stop func() error) {
	t.Helper()
	address := testAddress(t)
	l, err := Listen(address)
	if err != nil {
		t.Fatal(err)
	}
	entered, ended = make(chan struct{}), make(chan struct{})
	slow := endpoint[None, None]{"slow"}
	mux := newMux(nil)
	handle(mux, slow, func(ctx context.Context, _ None) (None, error) {
		close(entered)
		<-ctx.Done()
		close(ended)
		return None{}, ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serveMux(ctx, l, mux) }()
	call = func(ctx context.Context) error {
		_, err := slow.Call(ctx, NewClient(address), None{})
		return err
	}
	stop = func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			return errors.New("the service didn't stop")
		}
	}
	return call, entered, ended, stop
}

// An older service must not quietly drop a setting it doesn't know, such as one
// that says which backups to keep.
func TestUnknownSettingsAreRefused(t *testing.T) {
	address := testAddress(t)
	serve(t, address)
	newer := endpoint[map[string]string, struct{}]{SetJob.path}
	_, err := newer.Call(context.Background(), NewClient(address), map[string]string{"newSetting": "x"})
	if err == nil || !strings.Contains(err.Error(), "newSetting") {
		t.Errorf("err = %v, want one that names newSetting", err)
	}
}

func TestStoppingTheServiceEndsRequests(t *testing.T) {
	call, entered, _, stop := slowService(t)
	result := make(chan error, 1)
	go func() { result <- call(context.Background()) }()
	<-entered
	if err := stop(); err != nil {
		t.Error(err)
	}
	if err := <-result; err == nil {
		t.Error("the client was told that a cancelled request worked")
	}
}

func TestCancellingACallEndsTheWork(t *testing.T) {
	call, entered, ended, stop := slowService(t)
	ctx, cancel := context.WithCancel(context.Background())
	go call(ctx) //nolint:errcheck // only its effect on the service matters
	<-entered
	cancel()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Error("the service kept working for a client that had gone")
	}
	if err := stop(); err != nil {
		t.Error(err)
	}
}

func TestOnlyOneServicePerAddress(t *testing.T) {
	address := testAddress(t)
	stop := serve(t, address)
	if l, err := Listen(address); err == nil {
		l.Close()
		t.Fatal("a second service took over the address")
	}
	// The first one must still answer.
	if _, err := GetStatus.Call(context.Background(), NewClient(address), None{}); err != nil {
		t.Fatal(err)
	}
	stop()
	serve(t, address)
}

func TestNoService(t *testing.T) {
	_, err := GetStatus.Call(context.Background(), NewClient(testAddress(t)), None{})
	if !errors.Is(err, ErrNoService) {
		t.Errorf("got %v, want ErrNoService", err)
	}
}
