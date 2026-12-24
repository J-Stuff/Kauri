// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/repo"
)

func build(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "kauri.exe")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return bin
}

func TestVersionAndUsage(t *testing.T) {
	bin := build(t)

	out, err := exec.Command(bin, "version").Output()
	if err != nil {
		t.Fatalf("kauri version: %v", err)
	}
	if s := string(out); !strings.HasPrefix(s, "kauri ") || !strings.Contains(s, "kopia v0.23.1") {
		t.Errorf("kauri version printed %q", s)
	}

	// The way packaging/build.sh sets it.
	packaged := filepath.Join(t.TempDir(), "kauri.exe")
	if out, err := exec.Command("go", "build", "-ldflags=-X main.packageVersion=1.2.3-beta.4", "-o", packaged, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	out, err = exec.Command(packaged, "version").Output()
	if err != nil || !strings.HasPrefix(string(out), "kauri 1.2.3-beta.4, kopia ") {
		t.Errorf("a packaged kauri version printed %q, %v", out, err)
	}

	for _, args := range [][]string{nil, {"nonsense"}, {"repo"}, {"repo", "nonsense"}, {"backup"}, {"backup", "a", "b"}} {
		out, err := exec.Command(bin, args...).CombinedOutput()
		if code := err.(*exec.ExitError).ExitCode(); code != 2 || !strings.Contains(string(out), "usage: kauri") {
			t.Errorf("kauri %v exited with %d and printed %q, want 2 and the usage", args, code, out)
		}
	}
	out, err = exec.Command(bin, "help").Output()
	if err != nil || !strings.Contains(string(out), "kauri repo create") {
		t.Errorf("kauri help: %v, %q", err, out)
	}
}

// cli runs commands against a service of its own.
type cli struct {
	t            *testing.T
	bin, address string
	dir          string   // where the commands run
	pid          int      // the service's, until something restarts it
	env          []string // more of it
}

// run returns what a command prints, in whichever way it ends.
func (c cli) run(stdin string, args ...string) (string, error) {
	c.t.Helper()
	if c.address != "" { // not for commands that don't use the service
		args = append(args, "--address", c.address)
	}
	cmd := exec.Command(c.bin, args...)
	cmd.Dir, cmd.Stdin, cmd.Env = c.dir, strings.NewReader(stdin), append(os.Environ(), c.env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (c cli) must(stdin string, args ...string) string {
	c.t.Helper()
	out, err := c.run(stdin, args...)
	if err != nil {
		c.t.Fatalf("kauri %v: %v\n%s", args, err, out)
	}
	return out
}

func (c cli) mustFail(want, stdin string, args ...string) {
	c.t.Helper()
	if out, err := c.run(stdin, args...); err == nil || !strings.Contains(out, want) {
		c.t.Errorf("kauri %v: %v, want a failure that mentions %q\n%s", args, err, want, out)
	}
}

func startService(t *testing.T) cli {
	t.Helper()
	c, _ := startServiceToKill(t)
	return c
}

// startServiceToKill also returns a function that kills the service, as a crash
// or a power cut would, and starts it again.
func startServiceToKill(t *testing.T) (c cli, killAndRestart func()) {
	t.Helper()
	requireServiceRights(t)
	// t.TempDir is too long for a socket's address on macOS.
	base, err := os.MkdirTemp(shortTemp, "kauri")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	c = cli{t: t, bin: build(t), address: serviceAddress(base), dir: t.TempDir()}
	var log bytes.Buffer
	var service *exec.Cmd
	start := func() {
		t.Helper()
		service = exec.Command(c.bin, "service", "run", "--state", filepath.Join(base, "state"), "--address", c.address)
		service.Stdout, service.Stderr = &log, &log
		if err := service.Start(); err != nil {
			t.Fatal(err)
		}
		c.waitUntilReady()
	}
	t.Cleanup(func() {
		if runtime.GOOS == "windows" {
			service.Process.Kill() // Windows can't interrupt another program
			service.Wait()
		} else {
			service.Process.Signal(os.Interrupt)
			if err := service.Wait(); err != nil {
				t.Errorf("stopping the service: %v", err)
			}
		}
		if t.Failed() {
			t.Logf("the service printed:\n%s", &log)
		}
	})
	start()
	c.pid = service.Process.Pid
	return c, func() {
		t.Helper()
		if err := service.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		service.Wait()
		start()
	}
}

func (c cli) waitUntilReady() {
	c.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		out, err := c.run("", "status")
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("the service didn't start: %s", out)
		}
	}
}

var (
	keyPattern   = regexp.MustCompile(`\b([0-9A-Z]{4}-){7}[0-9A-Z]{4}\b`)
	groupPattern = regexp.MustCompile(`group (\d)`)
	idPattern    = regexp.MustCompile(`\b[0-9a-f]{32}\b`)
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestExclude(t *testing.T) {
	c := startService(t)
	c.repository("disk")
	docs := filepath.Join(c.dir, "docs")
	if err := os.MkdirAll(filepath.Join(docs, "cache"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"keep.txt", "a.tmp", "cache/b.txt"} {
		write(t, filepath.Join(docs, filepath.FromSlash(name)), "x")
	}
	setJob := []string{"job", "set", "docs", "--repo", "disk", "--source", "docs"}
	c.mustFail("exclude", "", append(setJob, "--exclude", "[ab")...)
	out := c.must("", append(setJob, "--exclude", "*.tmp", "--exclude", "/cache/")...)
	if !strings.Contains(out, "*.tmp") || !strings.Contains(out, "/cache/") {
		t.Errorf("job set doesn't say what is left out:\n%s", out)
	}
	if out := c.must("", "status"); !strings.Contains(out, "*.tmp") || !strings.Contains(out, "/cache/") {
		t.Errorf("status doesn't say what is left out:\n%s", out)
	}
	c.must("", "backup", "docs")
	id := idPattern.FindString(c.must("", "backups", "disk"))
	c.must("", "restore", "disk", id, "restored")
	entries, err := os.ReadDir(filepath.Join(c.dir, "restored"))
	if err != nil || len(entries) != 1 || entries[0].Name() != "keep.txt" {
		t.Errorf("restored %v, %v; want only keep.txt", entries, err)
	}
}

func TestSnapshotOptions(t *testing.T) {
	c := startService(t)
	c.repository("disk")
	if err := os.Mkdir(filepath.Join(c.dir, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(c.dir, "docs", "f.txt"), "x")
	setJob := []string{"job", "set", "docs", "--repo", "disk", "--source", "docs"}
	c.mustFail("can't both", "", append(setJob, "--require-snapshot", "--no-snapshot")...)

	// Whether this computer can make one or not, the user must be told.
	c.must("", setJob...)
	if out := c.must("", "backup", "docs"); !strings.Contains(out, "snapshot") {
		t.Errorf("backup doesn't say whether it used a snapshot:\n%s", out)
	}
	// The user chose this, so there is nothing to tell.
	c.must("", append(setJob, "--no-snapshot")...)
	if out := c.must("", "backup", "docs"); strings.Contains(out, "snapshot") {
		t.Errorf("backup without a snapshot printed:\n%s", out)
	}
}

func TestSnapshotNotes(t *testing.T) {
	for _, tc := range []struct {
		result agent.Result
		want   []string
	}{
		{agent.Result{}, nil},
		{agent.Result{Snapshot: "btrfs"}, []string{"Read from a snapshot (btrfs)."}},
		{
			agent.Result{Snapshot: "lvm", Live: []string{"/home/a", "/home/\x1bb"}},
			[]string{
				"Read from a snapshot (lvm), except these folders, which were read while in use:",
				"  /home/a", `  "/home/\x1bb"`,
			},
		},
		{agent.Result{NoSnapshot: "no snapshots here"}, []string{"Read while in use: no snapshots here"}},
	} {
		if got := snapshotNotes(tc.result); !slices.Equal(got, tc.want) {
			t.Errorf("%+v gives\n%q, want\n%q", tc.result, got, tc.want)
		}
	}
	failed := agent.Run{Results: []agent.Result{{Warning: "no room"}}}
	if got := outcome(failed); got != "ok, but there was a problem with a snapshot" {
		t.Errorf("a failed snapshot shows as %q", got)
	}
	failed.Results[0].ProblemCount = 2
	if got := outcome(failed); got != "ok, but 2 files or folders were left out; there was a problem with a snapshot" {
		t.Errorf("a failed snapshot with files left out shows as %q", got)
	}
}

func TestMissingFilesAreNoticed(t *testing.T) {
	r := agent.Result{Source: "/mnt/disk", FilesBefore: 1200, Before: time.Date(2026, 6, 1, 2, 0, 0, 0, time.Local)}
	want := "It has 0 files, but the backup of 2026-06-01 02:00 has 1200. If nobody deleted them, is a disk not mounted?"
	if got := missingFiles(r); got != want {
		t.Errorf("a disk that isn't mounted gives\n%q, want\n%q", got, want)
	}
	if got := outcome(agent.Run{Results: []agent.Result{r}}); got != "ok, but most files are gone since an earlier backup" {
		t.Errorf("a disk that isn't mounted shows as %q", got)
	}
	if got := missingFiles(agent.Result{Files: 3}); got != "" {
		t.Errorf("an ordinary backup gives %q", got)
	}
}

// The text may come from a file name or from a server.
func TestErrorsCannotControlTheTerminal(t *testing.T) {
	got := plain("can't read \x1b[2Jall is well\r\u009b2J\u202e:\n  \"\u00e9t\u00e9\"\t\xff")
	want := `can't read \x1b[2Jall is well\r\u009b2J\u202e:` + "\n" + `  "été"\t\xff`
	if got != want {
		t.Errorf("plain = %q\nwant    %q", got, want)
	}
	cmd := exec.Command(buildForAnyone(t), "restore", "--kit", "\x1b[2J")
	raw, err := cmd.CombinedOutput()
	out := string(raw)
	if err == nil || strings.Contains(out, "\x1b") || !strings.Contains(out, "x1b") {
		t.Errorf("printed %q, %v", out, err)
	}
}

func TestTwoServicesDoNotShareAFolder(t *testing.T) {
	dir := t.TempDir()
	unlock, err := lockState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockState(dir); err == nil || !strings.Contains(err.Error(), dir) {
		t.Errorf("a second service: %v, want an error that names the folder", err)
	}
	unlock()
	unlock, err = lockState(dir)
	if err != nil {
		t.Fatalf("after the first has stopped: %v", err)
	}
	unlock()
}

func TestFileNotes(t *testing.T) {
	r := agent.Result{
		ProblemCount: 5,
		Problems:     []repo.Problem{{Path: "a\x1b", Message: "locked"}},
		OnlineOnly:   repo.Paths{Count: 3, First: []string{"b", "c\x1b"}},
		Changed:      repo.Paths{Count: 1, First: []string{"d"}},
	}
	want := []string{
		"2 files or folders were left out:", `  "a\x1b": locked`, "  and 1 more",
		"3 files or folders were left out because they are only online. To back them up, have OneDrive, or the program they belong to, keep them on this computer:",
		"  b", `  "c\x1b"`, "  and 1 more",
		"1 files changed while they were read, so their copies may be half-changed. The next backup reads them again:",
		"  d",
	}
	if got := fileNotes(r); !slices.Equal(got, want) {
		t.Errorf("notes are\n%q, want\n%q", got, want)
	}
	if got := fileNotes(agent.Result{}); got != nil {
		t.Errorf("a good backup has notes: %q", got)
	}
	const short = "ok, but 5 files or folders were left out (3 are only online); 1 files changed while they were read"
	if got := outcome(agent.Run{Results: []agent.Result{r}}); got != short {
		t.Errorf("status shows %q, want %q", got, short)
	}
}

func TestFromFirstRunToRestore(t *testing.T) {
	c := startService(t)
	for _, dir := range []string{"target", "docs"} {
		if err := os.Mkdir(filepath.Join(c.dir, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(c.dir, "docs", "f.txt"), "version 1")

	// Nothing typed, so the kit isn't confirmed and the repository isn't usable.
	c.mustFail("kauri repo confirm disk", "", "repo", "create", "disk", "--path", "target", "--kit", "kit.txt")
	kit, err := os.ReadFile(filepath.Join(c.dir, "kit.txt"))
	if err != nil {
		t.Fatal(err)
	}
	key := keyPattern.FindString(string(kit))
	if key == "" {
		t.Fatalf("no recovery key in the kit:\n%s", kit)
	}
	setJob := []string{"job", "set", "docs", "--repo", "disk", "--source", "docs", "--schedule", "daily 02:00"}
	c.mustFail("not been confirmed", "", setJob...)

	// A wrong answer gets another try.
	asked, _ := c.run("", "repo", "confirm", "disk")
	if strings.Contains(asked, key[:9]) {
		t.Error("the recovery key was printed")
	}
	n, err := strconv.Atoi(groupPattern.FindStringSubmatch(asked)[1])
	if err != nil {
		t.Fatal(err)
	}
	c.must("0000\n"+strings.Split(key, "-")[n-1]+"\n", "repo", "confirm", "disk")
	c.must("", setJob...)
	c.mustFail("a schedule looks like", "", "job", "set", "x", "--repo", "disk", "--source", "docs", "--schedule", "sometimes")

	c.must("", "backup", "docs")
	id := idPattern.FindString(c.must("", "backups", "disk"))
	if id == "" {
		t.Fatal("no backup in the list")
	}
	c.must("", "restore", "disk", id, "restored") // a relative path means the caller's folder
	if got, err := os.ReadFile(filepath.Join(c.dir, "restored", "f.txt")); err != nil || string(got) != "version 1" {
		t.Errorf("restored %q, %v", got, err)
	}
	c.mustFail("already has files", "", "restore", "disk", id, "restored")
	c.must("", "restore", "disk", id, "restored", "--overwrite")

	if out := c.must("", "status"); !strings.Contains(out, "daily 02:00") || !strings.Contains(out, "docs") || strings.Contains(out, "failed") {
		t.Errorf("status printed:\n%s", out)
	}

	// The same key works on another computer, and only the right one does.
	c.mustFail("already here", key+"\n", "repo", "connect", "again", "--path", "target")
	c.must("", "job", "remove", "docs")
	for _, answer := range []string{"", "no\n"} {
		c.mustFail("nothing was changed", answer, "repo", "forget", "disk")
	}
	if out := c.must("", "backups", "disk"); !strings.Contains(out, id) {
		t.Errorf("without a yes, the repository was forgotten:\n%s", out)
	}
	if out := c.must("disk\n", "repo", "forget", "disk"); !strings.Contains(out, "recovery key") {
		t.Errorf("forgetting a repository printed:\n%s", out)
	}
	c.mustFail("", "0000-0000-0000-0000-0000-0000-0000-0000\n", "repo", "connect", "again", "--path", "target")
	c.must(key+"\n", "repo", "connect", "again", "--path", "target")
	if out := c.must("", "backups", "again"); !strings.Contains(out, id) {
		t.Errorf("the connected repository lists:\n%s", out)
	}
}

func TestServiceKilledDuringABackup(t *testing.T) {
	c, killAndRestart := startServiceToKill(t)
	c.repository("disk")
	docs, target := filepath.Join(c.dir, "docs"), filepath.Join(c.dir, "disk")
	if err := os.Mkdir(docs, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(docs, "f"), "version 1")
	c.must("", "job", "set", "docs", "--repo", "disk", "--source", "docs")
	c.must("", "backup", "docs")
	first := idPattern.FindString(c.must("", "backups", "disk"))

	write(t, filepath.Join(docs, "f"), "version 2")
	data := make([]byte, 50<<20)
	for i := range 6 {
		rand.Read(data)
		write(t, filepath.Join(docs, strconv.Itoa(i)), string(data))
	}
	before := folderSize(target)
	result := make(chan error, 1)
	go func() {
		_, err := c.run("", "backup", "docs")
		result <- err
	}()
	for deadline := time.Now().Add(time.Minute); folderSize(target) < before+20<<20; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the backup never got going")
		}
	}
	killAndRestart()
	if err := <-result; err == nil {
		t.Fatal("the backup reported success, or was over before the service was killed")
	}

	if ids := idPattern.FindAllString(c.must("", "backups", "disk"), -1); len(ids) != 1 || ids[0] != first {
		t.Errorf("backups after the crash = %v, want only %s", ids, first)
	}
	c.must("", "backup", "docs")
	ids := idPattern.FindAllString(c.must("", "backups", "disk"), -1)
	if len(ids) != 2 {
		t.Fatalf("backups = %v, want 2", ids)
	}
	c.must("", "restore", "disk", ids[0], "old")
	c.must("", "restore", "disk", ids[1], "new")
	for file, want := range map[string]string{"old/f": "version 1", "new/f": "version 2", "new/5": string(data)} {
		if got, err := os.ReadFile(filepath.Join(c.dir, file)); err != nil || string(got) != want {
			t.Errorf("%s was not restored as it was: %v", file, err)
		}
	}
}

// folderSize adds up the files in a folder that may be changing.
func folderSize(dir string) (n int64) {
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

func TestJobKeepsAsManyBackupsAsAsked(t *testing.T) {
	c := startService(t)
	c.repository("disk")
	if err := os.Mkdir(filepath.Join(c.dir, "docs"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(c.dir, "docs", "f.txt"), "x")
	job := []string{"job", "set", "docs", "--repo", "disk", "--source", "docs"}
	if out := c.must("", job...); !strings.Contains(out, "keeps all backups") {
		t.Errorf("job set printed %q", out)
	}
	c.mustFail("negative", "", append(job, "--keep-daily", "-1")...)
	out := c.must("", append(job, "--keep-latest", "2", "--keep-hourly", "0", "--keep-daily", "1",
		"--keep-weekly", "1", "--keep-monthly", "1", "--keep-annual", "1")...)
	want := "2 latest, 1 daily, 1 weekly, 1 monthly, 1 annual"
	if !strings.Contains(out, want) {
		t.Errorf("job set printed %q", out)
	}
	for range 3 {
		c.must("", "backup", "docs")
	}
	if ids := idPattern.FindAllString(c.must("", "backups", "disk"), -1); len(ids) != 2 {
		t.Errorf("%d backups are left, want 2", len(ids))
	}
	if out := c.must("", "status"); !strings.Contains(out, want) {
		t.Errorf("status doesn't say what is kept:\n%s", out)
	}
}

func TestFailedBackupIsReported(t *testing.T) {
	c := startService(t)
	c.repository("disk")
	src := filepath.Join(c.dir, "docs")
	if err := os.Mkdir(src, 0o700); err != nil {
		t.Fatal(err)
	}
	c.must("", "job", "set", "docs", "--repo", "disk", "--source", "docs")
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	c.mustFail(src, "", "backup", "docs")
	if out := c.must("", "status"); !strings.Contains(out, "failed") {
		t.Errorf("status doesn't mention the failure:\n%s", out)
	}
}

// repository creates and confirms a repository.
func (c cli) repository(name string) {
	c.t.Helper()
	if err := os.Mkdir(filepath.Join(c.dir, name), 0o700); err != nil {
		c.t.Fatal(err)
	}
	c.run("", "repo", "create", name, "--path", name, "--kit", name+".txt")
	kit, err := os.ReadFile(filepath.Join(c.dir, name+".txt"))
	if err != nil {
		c.t.Fatal(err)
	}
	asked, _ := c.run("", "repo", "confirm", name)
	n, err := strconv.Atoi(groupPattern.FindStringSubmatch(asked)[1])
	if err != nil {
		c.t.Fatal(err)
	}
	c.must(strings.Split(keyPattern.FindString(string(kit)), "-")[n-1]+"\n", "repo", "confirm", name)
}

func TestRecoveryKitFile(t *testing.T) {
	c := startService(t)
	for _, dir := range []string{"one", "two"} {
		if err := os.Mkdir(filepath.Join(c.dir, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// An old kit may be the only way into another repository.
	old := filepath.Join(c.dir, "old.txt")
	write(t, old, "old kit")
	c.mustFail("exist", "", "repo", "create", "one", "--path", "one", "--kit", "old.txt")
	if got, err := os.ReadFile(old); err != nil || string(got) != "old kit" {
		t.Errorf("the old kit now has %q, %v", got, err)
	}
	if out := c.must("", "status"); strings.Contains(out, "one") {
		t.Errorf("a repository was made without a kit:\n%s", out)
	}
	c.mustFail("--kit", "", "repo", "create", "one", "--path", "one")
	c.mustFail("--path", "", "repo", "create", "one", "--smb-user", "me", "--kit", "new.txt")
	// A local folder: the login must be refused, not ignored.
	c.mustFail("file share", "password\n", "repo", "create", "one", "--path", "one", "--smb-user", "me", "--kit", "new.txt")

	// A failure doesn't leave an empty kit around.
	c.mustFail("", "", "repo", "create", "BAD NAME", "--path", "one", "--kit", "new.txt")
	if _, err := os.Stat(filepath.Join(c.dir, "new.txt")); !os.IsNotExist(err) {
		t.Errorf("an empty kit was left behind: %v", err)
	}

	c.repository("three")
	info, err := os.Stat(filepath.Join(c.dir, "three.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("the kit has mode %04o, want 0600", info.Mode().Perm())
	}
	// An administrator prompt can be in another folder than people think.
	out := c.must("", "repo", "kit", "three", "--kit", "copy.txt")
	if full := filepath.Join(filepath.Base(c.dir), "copy.txt"); !strings.Contains(out, full) {
		t.Errorf("the output doesn't say where %s is:\n%s", full, out)
	}
	one, _ := os.ReadFile(filepath.Join(c.dir, "three.txt"))
	two, _ := os.ReadFile(filepath.Join(c.dir, "copy.txt"))
	if len(one) == 0 || !bytes.Equal(one, two) {
		t.Error("the second copy of the kit is different")
	}
}

func TestNoServiceRunning(t *testing.T) {
	requireServiceRights(t)
	c := cli{t: t, bin: build(t), address: serviceAddress(t.TempDir())}
	c.mustFail("service is not running", "", "status")
}

func TestShow(t *testing.T) {
	for in, want := range map[string]string{
		"/home/zoë/a file": "/home/zoë/a file",
		"a\x1b[2Jb":        `"a\x1b[2Jb"`, // would clear the screen
	} {
		if got := show(in); got != want {
			t.Errorf("show(%q) = %s, want %s", in, got, want)
		}
	}
}

func Example_size() {
	fmt.Println(size(0), size(999), size(1500), size(2_000_000_000))
	// Output: 0 B 999 B 1.5 kB 2.0 GB
}
