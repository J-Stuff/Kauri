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

// serveMembers runs a real agent, with a job called docs, behind both channels.
func serveMembers(t *testing.T, address string) *agent.Agent {
	t.Helper()
	a, err := agent.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	kit, err := a.CreateRepository(ctx, "disk", agent.Target{Path: t.TempDir()}, agent.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	key := regexp.MustCompile(`([0-9A-Z]{4}-){7}[0-9A-Z]{4}`).FindString(kit.Text)
	if err := a.ConfirmRepository("disk", strings.Split(key, "-")[kit.ConfirmGroup-1]); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "f.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.SetJob(agent.Job{Name: "docs", Repository: "disk", Sources: []string{src}, NoSnapshot: true}); err != nil {
		t.Fatal(err)
	}
	all, err := Listen(address)
	if err != nil {
		t.Fatal(err)
	}
	members, err := listenMembers(address, testGroup(t))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 3)
	go func() { done <- Serve(ctx, all, a) }()
	go func() { done <- ServeMembers(ctx, members, a) }()
	go func() { a.Run(ctx); done <- nil }()
	t.Cleanup(func() {
		cancel()
		for range cap(done) {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	})
	return a
}

func TestMembersCanSeeAndRunJobs(t *testing.T) {
	ctx := context.Background()
	address := testAddress(t)
	serveMembers(t, address)
	c := NewMembersClient(address)
	got, err := GetOverview.Call(ctx, c, None{})
	if err != nil || len(got.Jobs) != 1 || got.Jobs[0].Name != "docs" {
		t.Fatalf("overview: %+v, %v", got, err)
	}
	if _, err := AskToRun.Call(ctx, c, Name{"docs"}); err != nil {
		t.Fatal(err)
	}
	// The answer came at once. The backup goes on without the client.
	for end := time.Now().Add(30 * time.Second); got.Jobs[0].LastSuccess.IsZero(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the job didn't run: %+v", got)
		}
		if got, err = GetOverview.Call(ctx, c, None{}); err != nil {
			t.Fatal(err)
		}
	}
}

// Everything else needs an administrator.
func TestMembersCanDoNothingElse(t *testing.T) {
	ctx := context.Background()
	address := testAddress(t)
	a := serveMembers(t, address)
	c := NewMembersClient(address)
	for name, call := range map[string]func() error{
		"status":  func() error { _, err := GetStatus.Call(ctx, c, None{}); return err },
		"create":  func() error { _, err := CreateRepository.Call(ctx, c, NewRepository{}); return err },
		"confirm": func() error { _, err := ConfirmRepository.Call(ctx, c, Confirmation{}); return err },
		"connect": func() error { _, err := ConnectRepository.Call(ctx, c, NewRepository{}); return err },
		"forget":  func() error { _, err := ForgetRepository.Call(ctx, c, Name{"disk"}); return err },
		"kit":     func() error { _, err := RecoveryKit.Call(ctx, c, Name{"disk"}); return err },
		"backups": func() error { _, err := ListBackups.Call(ctx, c, Name{"disk"}); return err },
		"restore": func() error { _, err := Restore.Call(ctx, c, RestoreRequest{Repository: "disk"}); return err },
		"check":   func() error { _, err := Check.Call(ctx, c, CheckRequest{Repository: "disk"}); return err },
		"set":     func() error { _, err := SetJob.Call(ctx, c, agent.Job{}); return err },
		"remove":  func() error { _, err := RemoveJob.Call(ctx, c, Name{"docs"}); return err },
		"run":     func() error { _, err := RunJob.Call(ctx, c, Name{"docs"}); return err },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "404") {
			t.Errorf("%s: %v, want 404", name, err)
		}
	}
	if s := a.Status(); len(s.Jobs) != 1 || len(s.Repositories) != 1 {
		t.Errorf("something changed: %+v", s)
	}
}

// Members can open as many connections as they like, and must not use up what
// the service needs for backups and for administrators.
func TestMembersCannotExhaustTheService(t *testing.T) {
	ctx := context.Background()
	address := testAddress(t)
	serveMembers(t, address)
	for range 2 * maxMembers {
		short, cancel := context.WithTimeout(ctx, time.Second)
		conn, err := dial(short, membersAddress(address))
		cancel()
		if err != nil {
			break // refusing it is fine too
		}
		defer conn.Close()
	}
	if _, err := GetStatus.Call(ctx, NewClient(address), None{}); err != nil {
		t.Errorf("an administrator can't get through: %v", err)
	}
	short, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := GetOverview.Call(short, NewMembersClient(address), None{}); err == nil {
		t.Error("there is no limit on connections")
	}
}

func TestNoMembersGroup(t *testing.T) {
	if _, err := findGroup("no such group of Kauri's"); !errors.Is(err, ErrNoGroup) {
		t.Errorf("got %v, want ErrNoGroup", err)
	}
}
