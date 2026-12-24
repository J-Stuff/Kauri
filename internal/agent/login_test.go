// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
)

// fileServer stands in for Windows and a file server. Its shares are the
// folders in dir, and only exist while someone is logged in.
type fileServer struct {
	t        *testing.T
	dir      string
	loggedIn bool
	logins   int
}

func newFileServer(t *testing.T, a *Agent) *fileServer {
	s := &fileServer{t: t, dir: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(s.dir, "hidden", "kauri"), 0o700); err != nil {
		t.Fatal(err)
	}
	a.logins.share = func(path string) string {
		if strings.HasPrefix(path, s.dir) {
			return filepath.Join(s.dir, "share")
		}
		return ""
	}
	a.logins.connect = func(share, user, password string) error {
		if s.loggedIn {
			t.Error("logged in twice")
		}
		if user != "backup" || password != "right" {
			return errors.New("wrong password")
		}
		s.loggedIn = true
		s.logins++
		return os.Rename(filepath.Join(s.dir, "hidden"), share)
	}
	a.logins.disconnect = func(share string) error {
		if !s.loggedIn {
			t.Error("logged out twice")
		}
		s.loggedIn = false
		return os.Rename(share, filepath.Join(s.dir, "hidden"))
	}
	return s
}

func (s *fileServer) target() Target { return Target{Path: filepath.Join(s.dir, "share", "kauri")} }

func (s *fileServer) wantLoggedOut(after string) {
	s.t.Helper()
	if s.loggedIn {
		s.t.Errorf("still logged in after %s", after)
	}
	if s.logins == 0 {
		s.t.Errorf("never logged in for %s", after)
	}
	s.logins = 0
}

var rightLogin = Credentials{SMBUser: "backup", SMBPassword: "right"}

func TestFileShare(t *testing.T) {
	ctx := context.Background()
	a := newAgent(t, t.TempDir())
	s := newFileServer(t, a)

	wrong := Credentials{SMBUser: "backup", SMBPassword: "wrong"}
	if _, err := a.CreateRepository(ctx, "nas", s.target(), wrong); err == nil || !strings.Contains(err.Error(), "wrong password") {
		t.Fatalf("CreateRepository with a wrong password: %v", err)
	}
	kit, err := a.CreateRepository(ctx, "nas", s.target(), rightLogin)
	if err != nil {
		t.Fatal(err)
	}
	s.wantLoggedOut("CreateRepository")
	if !strings.Contains(kit.Text, "backup") || strings.Contains(kit.Text, "right\n") || strings.Contains(kit.Text, `"right"`) {
		t.Errorf("the kit should name the user but not the password:\n%s", kit.Text)
	}
	key := keyIn(t, kit.Text)
	if err := a.ConfirmRepository("nas", group(key, kit.ConfirmGroup)); err != nil {
		t.Fatal(err)
	}

	source := folder(t)
	if err := a.SetJob(Job{Name: "docs", Repository: "nas", Sources: []string{source}}); err != nil {
		t.Fatal(err)
	}
	run, err := a.RunJob(ctx, "docs")
	if err != nil {
		t.Fatal(err)
	}
	s.wantLoggedOut("RunJob")
	if _, err := a.Backups(ctx, "nas"); err != nil {
		t.Fatal(err)
	}
	s.wantLoggedOut("Backups")
	if err := a.Restore(ctx, "nas", run.Results[0].BackupID, filepath.Join(t.TempDir(), "out"), repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	s.wantLoggedOut("Restore")

	if err := a.RemoveJob("docs"); err != nil {
		t.Fatal(err)
	}
	if err := a.ForgetRepository(context.Background(), "nas"); err != nil {
		t.Fatal(err)
	}
	if err := a.ConnectRepository(ctx, "nas", s.target(), rightLogin, key); err != nil {
		t.Fatal(err)
	}
	s.wantLoggedOut("ConnectRepository")
}

func TestFileShareLoggedOutAfterFailure(t *testing.T) {
	ctx := context.Background()
	a := newAgent(t, t.TempDir())
	s := newFileServer(t, a)
	writeFile(t, filepath.Join(s.dir, "hidden", "kauri", "somebody-elses.txt"), "x")
	if _, err := a.CreateRepository(ctx, "nas", s.target(), rightLogin); err == nil {
		t.Fatal("made a repository in a folder that isn't empty")
	}
	s.wantLoggedOut("a failed CreateRepository")
}

func TestLoginNeedsAFileShare(t *testing.T) {
	ctx := context.Background()
	a := newAgent(t, t.TempDir())
	s := newFileServer(t, a)
	for name, target := range map[string]Target{
		"local folder": {Path: t.TempDir()},
		"S3":           {S3: &S3Target{Endpoint: "example.com", Bucket: "b"}},
	} {
		if _, err := a.CreateRepository(ctx, "x", target, rightLogin); !errors.Is(err, errNotAShare) {
			t.Errorf("%s: got %v, want errNotAShare", name, err)
		}
	}
	control := Credentials{SMBUser: "a\nb", SMBPassword: "p"}
	if _, err := a.CreateRepository(ctx, "x", s.target(), control); err == nil || !strings.Contains(err.Error(), "control character") {
		t.Errorf("a line break in the user name: %v", err)
	}
}

// A backup and a restore can use a share at the same time. The first to finish
// must not log the other out.
func TestLoginIsShared(t *testing.T) {
	var calls []string
	l := logins{
		share:      func(path string) string { return filepath.Dir(path) },
		connect:    func(share, user, password string) error { calls = append(calls, "in"); return nil },
		disconnect: func(share string) error { calls = append(calls, "out"); return nil },
	}
	want := func(want string) {
		t.Helper()
		if got := fmt.Sprint(calls); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	at := func(share string) Target { return Target{Path: filepath.Join(share, "kauri")} }
	first, err := l.login(at("nas"), rightLogin)
	if err != nil {
		t.Fatal(err)
	}
	second, err := l.login(at("NAS"), rightLogin) // Windows ignores case here
	if err != nil {
		t.Fatal(err)
	}
	want("[in]")
	// Going ahead would use the first login and hide that this one is wrong.
	if _, err := l.login(at("nas"), Credentials{SMBUser: "backup", SMBPassword: "wrong"}); err == nil {
		t.Error("a different password was accepted while the share was in use")
	}
	first()
	want("[in]")
	second()
	want("[in out]")
	third, err := l.login(at("nas"), rightLogin)
	if err != nil {
		t.Fatal(err)
	}
	third()
	want("[in out in out]")

	none, err := l.login(at("nas"), Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	none()
	want("[in out in out]")
}

// roundTrip makes a repository, backs up to it and restores.
func roundTrip(t *testing.T, a *Agent, target Target, cred Credentials) {
	t.Helper()
	ctx := context.Background()
	kit, err := a.CreateRepository(ctx, "nas", target, cred)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ConfirmRepository("nas", group(keyIn(t, kit.Text), kit.ConfirmGroup)); err != nil {
		t.Fatal(err)
	}
	source := t.TempDir()
	file := filepath.Join(source, "f.txt")
	writeFile(t, file, "over the network")
	if err := errors.Join(os.Chmod(file, 0o440), os.Chtimes(file, time.Time{}, time.Date(2020, 2, 29, 12, 34, 56, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetJob(Job{Name: "docs", Repository: "nas", Sources: []string{source}}); err != nil {
		t.Fatal(err)
	}
	run, err := a.RunJob(ctx, "docs")
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	if err := a.Restore(ctx, "nas", run.Results[0].BackupID, out, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(out, "f.txt")
	if got, err := os.ReadFile(restored); err != nil || string(got) != "over the network" {
		t.Errorf("restored %q, %v", got, err)
	}
	if got, err := os.Stat(restored); err != nil {
		t.Error(err)
	} else if got.Mode() != want.Mode() || !got.ModTime().Equal(want.ModTime()) {
		t.Errorf("restored with %v, %v, want %v, %v", got.Mode(), got.ModTime(), want.Mode(), want.ModTime())
	}
}

// Outside Windows, a file share is used through a folder it's mounted on.
func TestMountedFileShare(t *testing.T) {
	mount := os.Getenv("KAURI_TEST_MOUNTED_SHARE")
	if mount == "" {
		t.Skip("KAURI_TEST_MOUNTED_SHARE is not set")
	}
	dir, err := os.MkdirTemp(mount, "agent-")
	if err != nil {
		t.Fatal(err)
	}
	roundTrip(t, newAgent(t, t.TempDir()), Target{Path: dir}, Credentials{})
}
