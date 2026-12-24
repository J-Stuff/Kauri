// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/volume"
)

func newAgent(t *testing.T, dir string) *Agent {
	t.Helper()
	a, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Real ones are slow, and only possible on some computers.
	a.takeSnapshot = func(context.Context, string) (*volume.Snapshot, error) { return nil, volume.ErrNoSnapshots }
	return a
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func keyIn(t *testing.T, kit string) string {
	t.Helper()
	key := regexp.MustCompile(`\b([0-9A-HJKMNP-TV-Z]{4}-){7}[0-9A-HJKMNP-TV-Z]{4}\b`).FindString(kit)
	if key == "" {
		t.Fatalf("no recovery key in the kit:\n%s", kit)
	}
	return key
}

func group(key string, i int) string { return strings.Split(key, "-")[i-1] }

// addRepository creates and confirms a repository, and returns its key.
func addRepository(t *testing.T, a *Agent, name string) string {
	t.Helper()
	kit, err := a.CreateRepository(context.Background(), name, Target{Path: t.TempDir()}, Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	key := keyIn(t, kit.Text)
	if err := a.ConfirmRepository(name, group(key, kit.ConfirmGroup)); err != nil {
		t.Fatal(err)
	}
	return key
}

func TestBackUpAndRestore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	a := newAgent(t, dir)
	addRepository(t, a, "disk")
	one, two := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(one, "a.txt"), "first")
	writeFile(t, filepath.Join(two, "sub", "b.txt"), "second")
	job := Job{Name: "docs", Repository: "disk", Sources: []string{one, two}}
	if err := a.SetJob(job); err != nil {
		t.Fatal(err)
	}

	run, err := a.RunJob(ctx, "docs")
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Results) != 2 || run.Error != "" {
		t.Fatalf("run = %+v", run)
	}

	// Everything must still be there after the service restarts.
	a = newAgent(t, dir)
	if got := a.Status().Jobs; len(got) != 1 || got[0].Last == nil || got[0].LastSuccess.IsZero() {
		t.Fatalf("jobs after a restart = %+v", got)
	}
	list, err := a.Backups(ctx, "disk")
	if err != nil || len(list) != 2 {
		t.Fatalf("Backups = %+v, %v", list, err)
	}
	dest := filepath.Join(t.TempDir(), "out")
	if err := a.Restore(ctx, "disk", run.Results[1].BackupID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "sub", "b.txt")); err != nil || string(got) != "second" {
		t.Errorf("restored %q, %v", got, err)
	}
	if err := a.Restore(ctx, "disk", run.Results[1].BackupID, dest, repo.RestoreOptions{}); !errors.Is(err, repo.ErrDestinationNotEmpty) {
		t.Errorf("second restore: %v, want ErrDestinationNotEmpty", err)
	}
	if err := a.Restore(ctx, "disk", run.Results[1].BackupID, "relative", repo.RestoreOptions{}); err == nil {
		t.Error("a relative destination was accepted; it would depend on the service's own folder")
	}
}

// Nobody may rely on backups before proving they have saved the recovery key.
func TestRepositoryIsUnusableUntilKeyIsConfirmed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	a := newAgent(t, dir)
	kit, err := a.CreateRepository(ctx, "disk", Target{Path: t.TempDir()}, Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	job := Job{Name: "docs", Repository: "disk", Sources: []string{t.TempDir()}}
	if err := a.SetJob(job); !errors.Is(err, ErrNotConfirmed) {
		t.Errorf("SetJob = %v, want ErrNotConfirmed", err)
	}
	key := keyIn(t, kit.Text)
	wrong := kit.ConfirmGroup%8 + 1
	if err := a.ConfirmRepository("disk", group(key, wrong)); err == nil {
		t.Error("the wrong group was accepted")
	}
	if err := a.ConfirmRepository("disk", ""); err == nil {
		t.Error("an empty group was accepted")
	}

	// A restart in the middle must not skip the step, or lose the key.
	a = newAgent(t, dir)
	again, err := a.RecoveryKit("disk")
	if err != nil || again.Text != kit.Text || again.ConfirmGroup != kit.ConfirmGroup {
		t.Fatalf("kit after a restart = %+v, %v", again, err)
	}
	if err := a.SetJob(job); !errors.Is(err, ErrNotConfirmed) {
		t.Errorf("SetJob after a restart = %v, want ErrNotConfirmed", err)
	}
	if err := a.ConfirmRepository("disk", strings.ToLower(group(key, kit.ConfirmGroup))); err != nil {
		t.Fatal(err)
	}
	if err := a.SetJob(job); err != nil {
		t.Errorf("SetJob after confirming: %v", err)
	}
}

func TestConnectRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	target := Target{Path: t.TempDir()}
	old := newAgent(t, t.TempDir())
	kit, err := old.CreateRepository(ctx, "disk", target, Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	key := keyIn(t, kit.Text)

	a := newAgent(t, t.TempDir())
	if err := a.ConnectRepository(ctx, "again", target, Credentials{}, "H7KM-2QXV-9RTW-ZP4N-S8JY-G3VK-M6WT-JJTJ"); !errors.Is(err, repo.ErrWrongKey) {
		t.Errorf("wrong key: %v, want ErrWrongKey", err)
	}
	if n := len(a.Status().Repositories); n != 0 {
		t.Errorf("%d repositories after a failed connect", n)
	}
	if err := a.ConnectRepository(ctx, "again", target, Credentials{}, strings.ToLower(key)); err != nil {
		t.Fatal(err)
	}
	// Typing the whole key proves they have it.
	if err := a.SetJob(Job{Name: "j", Repository: "again", Sources: []string{t.TempDir()}}); err != nil {
		t.Error(err)
	}
	if err := a.ConnectRepository(ctx, "twice", target, Credentials{}, key); err == nil {
		t.Error("the same repository was added twice")
	}
	if err := a.ConnectRepository(ctx, "empty", Target{Path: t.TempDir()}, Credentials{}, key); !errors.Is(err, repo.ErrNotARepository) {
		t.Errorf("empty folder: %v, want ErrNotARepository", err)
	}
}

func TestCreateRepositoryFailureLeavesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	a := newAgent(t, dir)
	full := t.TempDir()
	writeFile(t, filepath.Join(full, "x"), "x")
	if _, err := a.CreateRepository(ctx, "disk", Target{Path: full}, Credentials{}); !errors.Is(err, repo.ErrTargetNotEmpty) {
		t.Errorf("full folder: %v, want ErrTargetNotEmpty", err)
	}
	if n := len(a.Status().Repositories); n != 0 {
		t.Errorf("%d repositories after a failure", n)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.secret")); len(left) != 0 {
		t.Errorf("secrets left behind: %v", left)
	}
	addRepository(t, a, "disk")
	secret, err := os.ReadFile(filepath.Join(dir, "disk.secret"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateRepository(ctx, "disk", Target{Path: t.TempDir()}, Credentials{}); err == nil {
		t.Error("a second repository took the same name")
	}
	if now, _ := os.ReadFile(filepath.Join(dir, "disk.secret")); string(now) != string(secret) {
		t.Error("the refused repository changed the first one's key")
	}
}

func TestSetJobRefuses(t *testing.T) {
	t.Parallel()
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	target := a.Status().Repositories[0].Target.Path
	inside := filepath.Join(target, "p") // any folder inside the repository
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Dir(target), link); err != nil && runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	ok := t.TempDir()
	for name, job := range map[string]Job{
		"no name":               {Repository: "disk", Sources: []string{ok}},
		"path as name":          {Name: "../x", Repository: "disk", Sources: []string{ok}},
		"unknown repository":    {Name: "j", Repository: "nope", Sources: []string{ok}},
		"no sources":            {Name: "j", Repository: "disk"},
		"relative source":       {Name: "j", Repository: "disk", Sources: []string{"docs"}},
		"the repository itself": {Name: "j", Repository: "disk", Sources: []string{target}},
		"around the repository": {Name: "j", Repository: "disk", Sources: []string{filepath.Dir(target)}},
		"around, by a link":     {Name: "j", Repository: "disk", Sources: []string{link}},
		"inside the repository": {Name: "j", Repository: "disk", Sources: []string{inside}},
		"same source twice":     {Name: "j", Repository: "disk", Sources: []string{ok, ok + string(filepath.Separator)}},
		"unreadable exclude":    {Name: "j", Repository: "disk", Sources: []string{ok}, Exclude: []string{"*.tmp", "[ab"}},
		"exclude by full path":  {Name: "j", Repository: "disk", Sources: []string{ok}, Exclude: []string{filepath.ToSlash(ok) + "/cache"}},
		"exclude the source":    {Name: "j", Repository: "disk", Sources: []string{ok}, Exclude: []string{filepath.ToSlash(ok)}},
	} {
		if name == "around, by a link" {
			if _, err := os.Lstat(link); err != nil {
				continue // Windows may not allow making links
			}
		}
		if err := a.SetJob(job); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if n := len(a.Status().Jobs); n != 0 {
		t.Errorf("%d jobs were saved", n)
	}
}

func TestOneBadSourceDoesNotStopTheOthers(t *testing.T) {
	t.Parallel()
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	gone, good := filepath.Join(t.TempDir(), "gone"), t.TempDir()
	writeFile(t, filepath.Join(good, "f"), "x")
	if err := a.SetJob(Job{Name: "j", Repository: "disk", Sources: []string{gone, good}}); err != nil {
		t.Fatal(err)
	}
	run, err := a.RunJob(context.Background(), "j")
	if err == nil || run.Error == "" {
		t.Fatalf("a missing source was not reported: %+v, %v", run, err)
	}
	if len(run.Results) != 2 || run.Results[0].Error == "" || run.Results[1].BackupID == "" {
		t.Errorf("results = %+v", run.Results)
	}
	if j := a.Status().Jobs[0]; !j.LastSuccess.IsZero() || j.Last == nil || j.Last.Error == "" {
		t.Errorf("job after a failure = %+v", j)
	}
}

func TestRemove(t *testing.T) {
	t.Parallel()
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	target := a.Status().Repositories[0].Target.Path
	if err := a.SetJob(Job{Name: "j", Repository: "disk", Sources: []string{t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	if err := a.ForgetRepository(context.Background(), "disk"); err == nil {
		t.Error("forgot a repository that a job uses")
	}
	if err := a.RemoveJob("j"); err != nil {
		t.Fatal(err)
	}
	if err := a.RemoveJob("j"); !errors.Is(err, ErrNotFound) {
		t.Errorf("RemoveJob again = %v, want ErrNotFound", err)
	}
	if err := a.ForgetRepository(context.Background(), "disk"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(a.dir, "disk.secret")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the key is still on disk: %v", err)
	}
	if left, _ := os.ReadDir(target); len(left) == 0 {
		t.Error("forgetting a repository deleted the backups")
	}
}

// v0.1.0-beta.1 kept the credentials next to the cache.
func TestForgettingARepositoryDeletesItsCache(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "gone")
	addRepository(t, a, "kept")
	src := folder(t)
	for _, name := range []string{"gone", "kept"} {
		if err := a.SetJob(Job{Name: name, Repository: name, Sources: []string{src}}); err != nil {
			t.Fatal(err)
		}
		runJob(t, a, name)
	}
	ids := map[string]string{}
	for _, r := range a.Status().Repositories {
		ids[r.Name] = r.ID
	}
	for _, use := range []string{"backup", "restore", "check"} {
		writeFile(t, filepath.Join(a.dir, "cache", use, ids["gone"]+".config"), "secret")
	}
	if err := a.RemoveJob("gone"); err != nil {
		t.Fatal(err)
	}
	if err := a.ForgetRepository(context.Background(), "gone"); err != nil {
		t.Fatal(err)
	}
	left := map[string]bool{}
	err := filepath.WalkDir(a.dir, func(p string, _ fs.DirEntry, err error) error {
		for name, id := range ids {
			left[name] = left[name] || strings.Contains(p, id)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if left["gone"] || !left["kept"] {
		t.Errorf("files with the ID of each repository: %v", left)
	}
}

// Without its settings, the service knows none of its repositories. Their keys
// may be the only copies.
func TestNewRepositoryDoesNotReplaceAKeyThatIsThere(t *testing.T) {
	dir := t.TempDir()
	addRepository(t, newAgent(t, dir), "disk")
	if err := os.Remove(filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "disk.secret")
	before, err := os.ReadFile(secret)
	if err != nil {
		t.Fatal(err)
	}
	_, err = newAgent(t, dir).CreateRepository(context.Background(), "disk", Target{Path: t.TempDir()}, Credentials{})
	if err == nil || !strings.Contains(err.Error(), secret) {
		t.Errorf("CreateRepository = %v, want an error that names the file", err)
	}
	if after, err := os.ReadFile(secret); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the old key is gone: %v", err)
	}
}

// Looking at a folder on a server that doesn't answer can take for ever.
func TestSavingAJobHoldsNobodyUp(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	asked, answer := make(chan struct{}), make(chan struct{})
	a.checkOverlap = func([]string, Target) error {
		close(asked)
		<-answer
		return errors.New("inside each other")
	}
	saved, status := make(chan error, 1), make(chan struct{})
	go func() {
		saved <- a.SetJob(Job{Name: "j", Repository: "disk", Sources: []string{t.TempDir()}})
	}()
	<-asked
	go func() {
		a.Status()
		close(status)
	}()
	select {
	case <-status:
	case <-time.After(10 * time.Second):
		t.Error("nobody can see the status meanwhile")
	}
	close(answer)
	if err := <-saved; err == nil {
		t.Error("the answer was ignored")
	}
}

func TestSecretsStayOutOfStateAndStatus(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a := newAgent(t, dir)
	key := addRepository(t, a, "disk")
	state, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range strings.Split(key, "-") {
		if strings.Contains(string(state), `"`+g) || strings.Contains(string(state), key) {
			t.Error("state.json has the recovery key in it")
		}
	}
	if runtime.GOOS != "windows" {
		for _, f := range []string{"state.json", "disk.secret"} {
			info, err := os.Stat(filepath.Join(dir, f))
			if err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("%s: mode %v, %v, want 0600", f, info.Mode(), err)
			}
		}
	}
}

// Backups are filed under the computer's name. If that changed with the
// computer's, the job's rules would no longer reach the older ones.
func TestComputerKeepsItsFirstName(t *testing.T) {
	t.Parallel()
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	a := newAgent(t, dir)
	if a.state.Computer != "" {
		t.Error("the name was fixed before there was a repository, so copies of this computer would share it")
	}
	addRepository(t, a, "disk")
	r := *a.Status().repository("disk")
	if got := newAgent(t, dir).config(r, secrets{}, "backup").Computer; got != host {
		t.Errorf("after a restart, Computer = %q, want %q", got, host)
	}

	for name, tc := range map[string]struct{ saved, want string }{
		"renamed since":          {"name-from-before", "name-from-before"},
		"saved by v0.1.0-beta.1": {"", host},
	} {
		if err := a.update(func(s *state) error { s.Computer = "placeholder"; return nil }); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "state.json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, strings.Replace(string(data), "placeholder", tc.saved, 1))
		b := newAgent(t, dir)
		if got := b.config(r, secrets{}, "backup").Computer; got != tc.want {
			t.Errorf("%s: Computer = %q, want %q", name, got, tc.want)
		}
		if saved, err := loadState(dir); err != nil || saved.Computer != tc.want {
			t.Errorf("%s: state.json has %q, %v, want %q", name, saved.Computer, err, tc.want)
		}
	}
}

// Starting with an empty state would silently stop every backup.
func TestDamagedStateIsAnError(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "state.json"), `{"jobs": [`)
	if _, err := New(dir); err == nil {
		t.Error("New accepted a damaged state file")
	}
	writeFile(t, filepath.Join(dir, "state.json"), `{"version": 99}`)
	if _, err := New(dir); err == nil {
		t.Error("New accepted a state file from a newer version")
	}
}

func TestSchedulerRunsDueJobs(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	every, err := ParseSchedule("every 6h")
	if err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	for _, j := range []Job{
		{Name: "often", Repository: "disk", Sources: []string{src}, Schedule: every},
		{Name: "manual", Repository: "disk", Sources: []string{src}},
	} {
		if err := a.SetJob(j); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	runs := func() (n int) {
		list, err := a.Backups(ctx, "disk")
		if err != nil {
			t.Fatal(err)
		}
		return len(list)
	}
	a.runDue(ctx)
	if n := runs(); n != 1 {
		t.Fatalf("%d backups after the first pass, want 1", n)
	}
	a.runDue(ctx)
	if n := runs(); n != 1 {
		t.Errorf("%d backups after a second pass, want still 1", n)
	}
	a.now = func() time.Time { return time.Now().Add(6 * time.Hour) }
	a.runDue(ctx)
	if n := runs(); n != 2 {
		t.Errorf("%d backups six hours later, want 2", n)
	}
	// Changing a job must not make it forget when it last ran.
	if err := a.SetJob(Job{Name: "often", Repository: "disk", Sources: []string{src}, Schedule: every}); err != nil {
		t.Fatal(err)
	}
	a.runDue(ctx)
	if n := runs(); n != 2 {
		t.Errorf("%d backups after saving the job again, want 2", n)
	}
}

// A backup cut short by a shutdown should run again at the next start, not wait
// for its next turn.
func TestCanceledRunIsNotRecorded(t *testing.T) {
	t.Parallel()
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	if err := a.SetJob(Job{Name: "j", Repository: "disk", Sources: []string{t.TempDir()}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	asked := 0
	a.now = func() time.Time { // RunJob first asks for the time once the job has its turn
		asked++
		cancel()
		return time.Now()
	}
	if _, err := a.RunJob(ctx, "j"); !errors.Is(err, context.Canceled) {
		t.Errorf("RunJob = %v, want context.Canceled", err)
	}
	if asked == 0 {
		t.Error("the job never started, so this proves nothing")
	}
	if last := a.Status().Jobs[0].Last; last != nil {
		t.Errorf("recorded %+v", last)
	}
}

// What was checked when a job was saved may no longer be true when it runs.
func TestRunJobChecksAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	source := filepath.Join(t.TempDir(), "docs")
	if err := a.SetJob(Job{Name: "j", Repository: "disk", Sources: []string{source}}); err != nil {
		t.Fatal(err)
	}
	none := func(why string) {
		t.Helper()
		if _, err := a.RunJob(ctx, "j"); err == nil {
			t.Errorf("%s: the job ran", why)
		}
		if list, err := a.Backups(ctx, "disk"); err != nil || len(list) != 0 {
			t.Errorf("%s: backups = %+v, %v, want none", why, list, err)
		}
	}
	target := a.Status().Repositories[0].Target.Path
	if err := os.Symlink(filepath.Dir(target), source); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		t.Log("Windows doesn't allow making links here, so overlap isn't tested")
	} else {
		none("the source now leads to the repository")
		if err := os.Remove(source); err != nil {
			t.Fatal(err)
		}
	}

	writeFile(t, filepath.Join(source, "f"), "x")
	err := a.update(func(s *state) error { s.Repositories[0].ConfirmGroup = 1; return nil })
	if err != nil {
		t.Fatal(err)
	}
	none("the recovery key isn't confirmed")
}

// Nobody should wait for a long backup to finish to get a file back.
func TestRestoreDuringBackup(t *testing.T) {
	ctx := context.Background()
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	source := t.TempDir()
	writeFile(t, filepath.Join(source, "f"), "x")
	if err := a.SetJob(Job{Name: "j", Repository: "disk", Sources: []string{source}}); err != nil {
		t.Fatal(err)
	}
	run, err := a.RunJob(ctx, "j")
	if err != nil {
		t.Fatal(err)
	}
	r, sec, err := a.repository("disk")
	if err != nil {
		t.Fatal(err)
	}
	// This is what a running backup holds.
	if err := a.backing.take(ctx); err != nil {
		t.Fatal(err)
	}
	defer a.backing.release()
	backup, err := a.open(ctx, r, sec, "backup")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := a.Restore(ctx, "disk", run.Results[0].BackupID, t.TempDir(), repo.RestoreOptions{}); err != nil {
		t.Errorf("restore during a backup: %v", err)
	}
	if _, err := backup.Backup(ctx, source, repo.BackupOptions{}); err != nil {
		t.Errorf("the backup, after a restore: %v", err)
	}
	if err := backup.Close(ctx); err != nil {
		t.Error(err)
	}
	if a.config(r, sec, "backup").StateDir == a.config(r, sec, "restore").StateDir {
		t.Error("backups and restores share a folder")
	}
	if a.config(r, sec, "backup").ReadOnly || !a.config(r, sec, "restore").ReadOnly {
		t.Error("only a restore opens the repository read-only")
	}
}

// A folder that keeps failing makes its job run every hour. The other folders
// must not get a backup each time, which would push out their older ones.
func TestRetryOnlyBacksUpWhatFailed(t *testing.T) {
	t.Parallel()
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	every, err := ParseSchedule("every 3h")
	if err != nil {
		t.Fatal(err)
	}
	good, unplugged := folder(t), filepath.Join(t.TempDir(), "usb")
	job := Job{Name: "j", Repository: "disk", Sources: []string{good, unplugged}, Schedule: every}
	if err := a.SetJob(job); err != nil {
		t.Fatal(err)
	}
	start := time.Now().Round(0)
	at := func(hours int) {
		a.now = func() time.Time { return start.Add(time.Duration(hours) * time.Hour) }
		a.runDue(context.Background())
	}
	want := func(when string, goodBackups, unpluggedBackups int) {
		t.Helper()
		if n := backupsOf(t, a, good); n != goodBackups {
			t.Errorf("%s: %d backups of the good folder, want %d", when, n, goodBackups)
		}
		if n := backupsOf(t, a, unplugged); n != unpluggedBackups {
			t.Errorf("%s: %d backups of the other folder, want %d", when, n, unpluggedBackups)
		}
	}
	at(0)
	at(1)
	want("after a retry", 1, 0)

	// A retry that can't even reach the repository mustn't forget it either.
	target := a.Status().Repositories[0].Target.Path
	if err := os.Rename(target, target+"-away"); err != nil {
		t.Fatal(err)
	}
	at(2)
	if err := os.Rename(target+"-away", target); err != nil {
		t.Fatal(err)
	}
	if j := a.Status().Jobs[0]; j.Last.Error == "" || !j.Last.Start.Equal(start.Add(2*time.Hour)) {
		t.Fatalf("the retry without a target: %+v", j.Last)
	}

	at(3)
	want("when it is due again", 2, 0)
	if err := os.Mkdir(unplugged, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(unplugged, "f"), "x")
	at(4)
	want("once the disk is back", 2, 1)
	j := a.Status().Jobs[0]
	if j.Last.Error != "" || len(j.Last.Results) != 2 {
		t.Errorf("the last run = %+v", j.Last)
	}
	if want := start.Add(3 * time.Hour); !j.LastSuccess.Equal(want) {
		t.Errorf("the last good backup is said to be from %v, but one folder's is from %v", j.LastSuccess, want)
	}
	at(6)
	want("when only the good folder is due", 3, 1)
	runJob(t, a, "j") // someone who asks for a backup gets all of it
	want("after running it by hand", 4, 2)

	// What another repository has says nothing about this one.
	if err := os.Rename(unplugged, unplugged+"-away"); err != nil {
		t.Fatal(err)
	}
	at(9)
	want("unplugged again", 5, 2)
	addRepository(t, a, "other")
	job.Repository = "other"
	if err := a.SetJob(job); err != nil {
		t.Fatal(err)
	}
	at(10)
	if list, err := a.Backups(context.Background(), "other"); err != nil || len(list) != 1 {
		t.Errorf("the new repository has %d backups, %v, want 1", len(list), err)
	}
}

func TestStatusSaysSinceWhenAJobRuns(t *testing.T) {
	a := newAgent(t, t.TempDir())
	start := time.Now().Round(0)
	a.now = func() time.Time { return start }
	a.setRunning("j")
	if s := a.Status(); s.Running != "j" || !s.RunningSince.Equal(start) {
		t.Errorf("while a job runs: %q since %v", s.Running, s.RunningSince)
	}
	a.setRunning("")
	if s := a.Status(); s.Running != "" || !s.RunningSince.IsZero() {
		t.Errorf("after it: %q since %v", s.Running, s.RunningSince)
	}
}
