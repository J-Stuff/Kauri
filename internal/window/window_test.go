// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package window

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/api"
	"github.com/j-stuff/kauri/internal/elevate"
	"github.com/j-stuff/kauri/internal/repo"
)

var now = time.Date(2026, 3, 1, 9, 0, 0, 0, time.Local)

func TestRows(t *testing.T) {
	night := now.Add(-7 * time.Hour)
	ran := agent.JobOverview{LastStart: night, LastEnd: night, LastSuccess: night}
	with := func(change func(*agent.JobOverview)) agent.JobOverview {
		j := ran
		change(&j)
		return j
	}
	for _, test := range []struct {
		job   agent.JobOverview
		state string
		level Level
	}{
		{agent.JobOverview{}, "Hasn't run yet", None},
		{ran, "Good", Good},
		{with(func(j *agent.JobOverview) { j.Failed = true }), "Failed today 02:00", Bad},
		{with(func(j *agent.JobOverview) { j.Failed, j.Offline = true, true }), "Skipped: its disk isn't connected", Warning},
		{with(func(j *agent.JobOverview) { j.Problems = 1 }), "Finished, but 1 file was left out", Warning},
		{with(func(j *agent.JobOverview) { j.Problems = 2 }), "Finished, but 2 files were left out", Warning},
		{with(func(j *agent.JobOverview) { j.Warned = true }), "Backed up, but the upkeep after it failed", Warning},
		{with(func(j *agent.JobOverview) { j.SnapshotWarned = true }), "Backed up, but there was a problem with a snapshot", Warning},
		{with(func(j *agent.JobOverview) { j.FilesGone, j.Problems = true, 1 }), "Most files are gone since an earlier backup", Warning},
		{with(func(j *agent.JobOverview) { j.Failed, j.FilesGone = true, true }), "Failed today 02:00", Bad},
		{with(func(j *agent.JobOverview) { j.CheckFailed = true }), "Backed up, but its backups couldn't be checked", Warning},
		{with(func(j *agent.JobOverview) { j.Damaged, j.Offline, j.Failed = true, true, true }), "There is a problem with some of its backups", Bad},
		{with(func(j *agent.JobOverview) { j.Damaged, j.Waiting = true, true }), "Waiting to start", Busy},
		{with(func(j *agent.JobOverview) { j.Failed, j.Waiting = true, true }), "Waiting to start", Busy},
		{with(func(j *agent.JobOverview) { j.Running, j.Waiting = now, true }), "Running since today 09:00", Busy},
	} {
		r := Rows(agent.Overview{Jobs: []agent.JobOverview{test.job}}, now)[0]
		if r.State != test.state || r.Level != test.level {
			t.Errorf("got %q (%d), want %q (%d)", r.State, r.Level, test.state, test.level)
		}
	}
}

func TestSummary(t *testing.T) {
	for _, test := range []struct {
		levels []Level
		want   string
		level  Level
	}{
		{nil, "Nothing is being backed up yet.", None},
		{[]Level{Good, Good}, "All backups are good.", Good},
		{[]Level{Good, None}, "Not every job has run yet.", None},
		{[]Level{Good, Busy}, "A backup is running or about to start.", Busy},
		{[]Level{Busy, Warning}, "1 job needs attention.", Warning},
		{[]Level{Bad, Warning, Good}, "2 jobs need attention.", Bad},
	} {
		var rows []Row
		for _, l := range test.levels {
			rows = append(rows, Row{Level: l})
		}
		if got, level := Summary(rows); got != test.want || level != test.level {
			t.Errorf("%v: got %q (%d)", test.levels, got, level)
		}
	}
}

func TestWhenAndSchedule(t *testing.T) {
	for _, test := range []struct {
		t    time.Time
		want string
	}{
		{now.Add(-9 * time.Hour), "today 00:00"},
		{now.Add(-10 * time.Hour), "yesterday 23:00"},
		{now.Add(-34 * time.Hour), "2026-02-27 23:00"},
	} {
		if got := when(test.t, now); got != test.want {
			t.Errorf("got %q, want %q", got, test.want)
		}
	}
	for s, want := range map[string]string{
		"daily 02:05": "Every day at 02:05", "manual": "Only when asked", "every 1h": "Every hour",
		"every 6h": "Every 6 hours", "every 90m": "Every 1h30m",
	} {
		parsed, err := agent.ParseSchedule(s)
		if got := schedule(parsed); err != nil || got != want {
			t.Errorf("%s: got %q, %v, want %q", s, got, err, want)
		}
	}
}

func TestDetails(t *testing.T) {
	s := agent.Status{
		Repositories: []agent.Repository{{Name: "disk", Target: agent.Target{Path: "/mnt/disk"}}},
		Jobs: []agent.Job{{Name: "docs", Repository: "disk", Sources: []string{"/a", "/b"}, Last: &agent.Run{
			Error: "it broke", Warning: "upkeep broke",
			Results: []agent.Result{{Source: "/a", Files: 3, FilesBefore: 1200, Before: now, ProblemCount: 2, Problems: []repo.Problem{{Path: "x\x1b[2J", Message: "locked"}}}},
		}}},
	}
	text := fmt.Sprint(Details(s, "docs", now))
	for _, want := range []string{"/a\n/b", "/mnt/disk (disk)", "it broke", "upkeep broke", `"x\x1b[2J": locked`, "and 1 more", "never", "/a has 3 files, but the backup of 2026-03-01 09:00 has 1200"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in %s", want, text)
		}
	}
	if text := fmt.Sprint(Details(s, "gone", now)); !strings.Contains(text, "no job named gone") {
		t.Errorf("got %s", text)
	}
}

func TestDetailsSayWhatChecksFound(t *testing.T) {
	bad := []repo.DamagedBackup{{ID: "k1"}, {ID: "k2"}}
	for name, test := range map[string]struct {
		checks agent.Checks
		label  string
		want   []string // none means that there is no such label
	}{
		"never":              {agent.Checks{}, "Last checked", nil},
		"good":               {agent.Checks{Quick: &agent.Check{Start: now}}, "Last checked", []string{"2026-03-01 09:00"}},
		"good, so no damage": {agent.Checks{Quick: &agent.Check{Start: now}}, "Backups with a problem", nil},
		"damage":             {agent.Checks{Quick: &agent.Check{Damaged: bad}}, "Backups with a problem", []string{"2 backups are damaged, missing or couldn't be read", "kauri check disk"}},
		"damage only a full check sees": {agent.Checks{Quick: &agent.Check{}, Full: &agent.Check{Damaged: bad[:1]}},
			"Backups with a problem", []string{"1 backup is damaged, missing or couldn't be read", "kauri check disk --full"}},
		"any check sees what is missing": {agent.Checks{Full: &agent.Check{Damaged: []repo.DamagedBackup{{ID: "k1", Missing: true}}}},
			"Backups with a problem", []string{"1 backup is", "kauri check disk"}},
		"failed": {agent.Checks{Failed: &agent.FailedCheck{Start: now, Error: "no\x1b"}}, "The last check failed", []string{"2026-03-01 09:00", `"no\x1b"`}},
	} {
		s := agent.Status{
			Repositories: []agent.Repository{{Name: "disk", Checks: test.checks}},
			Jobs:         []agent.Job{{Name: "docs", Repository: "disk"}},
		}
		got := ""
		for _, d := range Details(s, "docs", now) {
			if d.Label == test.label {
				got = d.Text
			}
		}
		if (got == "") != (test.want == nil) {
			t.Errorf("%s: %q", name, got)
		}
		if name == "any check sees what is missing" && strings.Contains(got, "--full") {
			t.Errorf("%s: a full check can take hours, and isn't needed: %q", name, got)
		}
		for _, want := range test.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: no %q in %q", name, want, got)
			}
		}
	}
}

func TestDetailsNameEveryKindOfFile(t *testing.T) {
	s := agent.Status{Jobs: []agent.Job{{Name: "docs", Last: &agent.Run{Results: []agent.Result{{
		ProblemCount: 5, Problems: []repo.Problem{{Path: "a", Message: "locked"}},
		OnlineOnly: repo.Paths{Count: 3, First: []string{"b", "c\x1b"}},
		Changed:    repo.Paths{Count: 1, First: []string{"d"}},
	}}}}}}
	got := map[string]string{}
	for _, d := range Details(s, "docs", now) {
		got[d.Label] = d.Text
	}
	for label, want := range map[string]string{
		"Left out":                               "a: locked\nand 1 more",
		"Left out, because they are only online": "b\n\"c\\x1b\"\nand 1 more",
		"Changed while they were read":           "d",
	} {
		if got[label] != want {
			t.Errorf("%s: %q, want %q", label, got[label], want)
		}
	}
}

func TestExplain(t *testing.T) {
	denied := &fs.PathError{Op: "dial", Err: fs.ErrPermission}
	for name, test := range map[string]struct {
		s                 situation
		commands, without string
	}{
		"stopped":          {situation{err: api.ErrNoService, stopped: true, noGroup: true}, "systemctl start kauri", "group"},
		"no group":         {situation{err: api.ErrNoService, noGroup: true}, "groupadd --system " + api.MembersGroup, ""},
		"not a member":     {situation{err: denied}, "usermod --append --groups " + api.MembersGroup + " jo", "restart"},
		"new group":        {situation{err: api.ErrNoService}, "systemctl restart kauri", "groupadd"},
		"something else":   {situation{err: errors.New("odd")}, "systemctl restart kauri", "group"},
		"Windows":          {situation{err: api.ErrNoService, noGroup: true, os: "windows"}, `" /add`, "sudo"},
		"Windows, stopped": {situation{err: api.ErrNoService, stopped: true, os: "windows"}, "net start kauri", "sudo"},
		// Whoever isn't in the group may not hear about it any other way.
		"stopped, not a member": {situation{err: denied, stopped: true}, "systemctl start kauri", "usermod"},
		"odd name":              {situation{err: denied, user: `AD\jo's`}, `'AD\jo'\''s'`, ""},
	} {
		if test.s.user == "" {
			test.s.user = "jo"
		}
		got := test.s.explain()
		if got.Why == "" || got.After == "" && name != "something else" || !strings.Contains(got.Commands, test.commands) ||
			test.without != "" && strings.Contains(got.Commands, test.without) {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

func TestExplainLooksForTheService(t *testing.T) {
	address := filepath.Join(t.TempDir(), "s")
	if os.PathSeparator == '\\' {
		address = `\\.\pipe\kauri-test-that-does-not-exist`
	}
	if got := Explain(t.Context(), address, api.ErrNoService); !strings.Contains(got.Why, "isn't running") {
		t.Errorf("got %+v", got)
	}
}

// abs makes a full path on every system.
func abs(t *testing.T, name string) string {
	t.Helper()
	path, err := filepath.Abs(filepath.FromSlash("/" + name))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCommands(t *testing.T) {
	id := "0123"
	usb, kit, to, ca := abs(t, "usb"), abs(t, "kit.txt"), abs(t, "to"), abs(t, "ca.pem")
	s3 := Place{S3: &agent.S3Target{Endpoint: "s3.example.com", Bucket: "b", Prefix: "p", Region: "r"}, S3CAFile: ca, S3AccessKey: "SECRET1", S3SecretKey: "SECRET2"}
	share := Place{Path: usb, SMBUser: "jo", SMBPassword: "SECRET3"}
	command := func(args []string, err error) string {
		t.Helper()
		if err != nil {
			t.Error(err)
		}
		return strings.Join(args, "|")
	}
	for _, test := range [][2]string{
		{command(ListBackups(Source{Repository: "disk"})), "backups|disk"},
		{command(ListBackups(Source{KitFile: kit, Place: share})), "restore|--kit=" + kit + "|--path=" + usb + "|--smb-user=jo"},
		{command(Restore(Source{Repository: "disk"}, id, to, false)), "restore|disk|" + id + "|" + to},
		{command(Restore(Source{KitFile: kit, Place: Place{Path: usb}}, id, to, true)), "restore|--kit=" + kit + "|--path=" + usb + "|--overwrite|" + id + "|" + to},
		{command(CreateRepository("nas", s3)), "repo|create|--s3-endpoint=s3.example.com|--s3-bucket=b|--s3-prefix=p|--s3-region=r|--s3-ca=" + ca + "|nas"},
		{command(CreateJob(Job{Name: "docs", Repository: "disk", Folders: []string{usb, to}, Schedule: "daily 02:00"})),
			"job|set|--new|--repo=disk|--schedule=daily 02:00|--source=" + usb + "|--source=" + to + "|--keep-daily=7|--keep-weekly=4|--keep-monthly=12|docs"},
		{command(CreateJob(Job{Name: "docs", Repository: "disk", Folders: []string{usb}, Schedule: "manual", KeepAll: true})),
			"job|set|--new|--repo=disk|--schedule=manual|--source=" + usb + "|docs"},
	} {
		if test[0] != test[1] {
			t.Errorf("got  %s\nwant %s", test[0], test[1])
		}
		if strings.Contains(test[0], "SECRET") {
			t.Errorf("a secret is among the arguments: %s", test[0])
		}
	}
}

func TestWhatIsMissing(t *testing.T) {
	full := t.TempDir()
	if err := os.WriteFile(filepath.Join(full, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	disk := Source{Repository: "disk"}
	for name, try := range map[string]func() ([]string, error){
		"no place":         func() ([]string, error) { return CreateRepository("disk", Place{}) },
		"not a full path":  func() ([]string, error) { return CreateRepository("disk", Place{Path: "usb"}) },
		"bad name":         func() ([]string, error) { return CreateRepository("My disk", Place{Path: full}) },
		"option as a name": func() ([]string, error) { return ListBackups(Source{Repository: "--path"}) },
		"no password":      func() ([]string, error) { return CreateRepository("disk", Place{Path: full, SMBUser: "jo"}) },
		"no user name":     func() ([]string, error) { return CreateRepository("disk", Place{Path: full, SMBPassword: "x"}) },
		"no bucket":        func() ([]string, error) { return CreateRepository("s3", Place{S3: &agent.S3Target{Endpoint: "e"}}) },
		"no S3 keys": func() ([]string, error) {
			return CreateRepository("s3", Place{S3: &agent.S3Target{Endpoint: "e", Bucket: "b"}})
		},
		"no backup":         func() ([]string, error) { return Restore(disk, "", filepath.Join(full, "new"), false) },
		"no folder":         func() ([]string, error) { return Restore(disk, "id", "", false) },
		"folder with files": func() ([]string, error) { return Restore(disk, "id", full, false) },
		"nothing to back up": func() ([]string, error) {
			return CreateJob(Job{Name: "docs", Repository: "disk", Schedule: "manual"})
		},
	} {
		if args, err := try(); err == nil {
			t.Errorf("%s: got %q", name, args)
		}
	}
	if _, err := Restore(disk, "id", full, true); err != nil {
		t.Errorf("overwriting on purpose: %v", err)
	}
}

// The command refuses links to the folder, and whoever approves it should see
// where the files really go.
func TestRestoreNamesTheRealFolder(t *testing.T) {
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(folder, "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	for typed, want := range map[string]string{
		link:                              real,
		filepath.Join(link, "new", "one"): filepath.Join(real, "new", "one"),
		filepath.Join(folder, "new"):      filepath.Join(folder, "new"),
	} {
		args, err := Restore(Source{Repository: "disk"}, "id", typed, false)
		if err != nil || args[len(args)-1] != want {
			t.Errorf("%s: got %q, %v; want %s", typed, args, err, want)
		}
	}
}

func TestAnswer(t *testing.T) {
	p := Place{SMBPassword: "a", S3AccessKey: "b", S3SecretKey: "c"}
	for q, want := range map[elevate.Question]string{elevate.SMBPassword: "a", elevate.S3AccessKey: "b", elevate.S3SecretKey: "c"} {
		if got, err := p.Answer(q); err != nil || got != want {
			t.Errorf("%s: got %q, %v", q, got, err)
		}
	}
	if _, err := p.Answer(elevate.RecoveryKey); err == nil {
		t.Error("answered a question that this window never expects")
	}
}

func TestSuggestions(t *testing.T) {
	for folder, want := range map[string]string{
		"/home/jo/Documents": "documents", `C:\Users\Jo\My Files`: "my-files", "/": "files", `D:\`: "files",
		"/home/Ünal": "nal", "/x/" + strings.Repeat("a", 90): strings.Repeat("a", 40),
	} {
		if got := SuggestName(folder, "files"); got != want {
			t.Errorf("%s: got %q, want %q", folder, got, want)
		}
	}
	home := t.TempDir()
	first := RestoreFolder(home, now)
	if err := os.Mkdir(first, 0o700); err != nil {
		t.Fatal(err)
	}
	if second := RestoreFolder(home, now); second == first || filepath.Dir(second) != home {
		t.Errorf("got %q and %q", first, second)
	}
}

func TestKitFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kit.txt")
	k, err := NewKitFile(path, Place{Path: filepath.Join(dir, "disk")})
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Close(); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("without a kit the file stays: %v", err)
	}
	if k, err = NewKitFile(path, Place{}); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(k.Save(agent.Kit{Text: "the kit"}), k.Close()); err != nil {
		t.Error(err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "the kit" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := NewKitFile(path, Place{}); err == nil || !strings.Contains(err.Error(), "another name") {
		t.Errorf("replacing a kit: %v", err)
	}
	if _, err := NewKitFile(filepath.Join(dir, "other.txt"), Place{Path: dir}); err == nil || !strings.Contains(err.Error(), "with the backups") {
		t.Errorf("a kit next to its backups: %v", err)
	}
	if _, err := OpenKit(path); !errors.Is(err, agent.ErrNotAKit) {
		t.Errorf("opened something that isn't a kit: %v", err)
	}
}

func TestOpenKit(t *testing.T) {
	a, err := agent.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	kit, err := a.CreateRepository(context.Background(), "disk", agent.Target{Path: target}, agent.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "kit.txt")
	if err := os.WriteFile(path, []byte(kit.Text), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, err := OpenKit(path); err != nil || p.Path != target || p.S3 != nil {
		t.Errorf("got %+v, %v", p, err)
	}
}

func TestSentence(t *testing.T) {
	for text, want := range map[string]string{
		"there is no job named \"x\"":    "There is no job named \"x\".",
		"it failed\nTry again.":          "It failed\nTry again.",
		"the file a\x1b[2Jb is missing":  `"the file a\x1b[2Jb is missing"`,
		"/home/me/kit.txt doesn't exist": "/home/me/kit.txt doesn't exist.",
		"éclair.txt isn't a kit":         "Éclair.txt isn't a kit.",
	} {
		if got := Sentence(errors.New(text)); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}
