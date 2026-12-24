// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/volume"
)

// stored lists the files of the repository "disk" that hold file data ("p") or
// the lists of what is stored where ("x").
func stored(t *testing.T, a *Agent, prefix string) (list []string) {
	t.Helper()
	dir := a.Status().repository("disk").Target.Path
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if rel, _ := filepath.Rel(dir, p); strings.HasPrefix(rel, prefix) {
			list = append(list, p)
		}
		return nil
	})
	if err != nil || len(list) == 0 {
		t.Fatalf("found %d files named %s…: %v", len(list), prefix, err)
	}
	return list
}

// spoil changes files without changing their size, which only a full check sees.
func spoil(t *testing.T, files []string) {
	t.Helper()
	for _, p := range files {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for i := range data {
			data[i] ^= 0xff
		}
		if err := errors.Join(os.Chmod(p, 0o600), os.WriteFile(p, data, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
}

func remove(t *testing.T, files []string) {
	t.Helper()
	for _, p := range files {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
}

func checksOf(a *Agent) Checks { return a.Status().repository("disk").Checks }

func checkNow(t *testing.T, a *Agent, full bool) repo.CheckResult {
	t.Helper()
	res, err := a.Check(context.Background(), "disk", full)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// ids says which backups are damaged.
func ids(list []repo.DamagedBackup) (ids []string) {
	for _, d := range list {
		ids = append(ids, d.ID)
	}
	return ids
}

// backedUp has a repository with one backup in it.
func backedUp(t *testing.T, keep repo.Retention) (a *Agent, src, backupID string) {
	t.Helper()
	a = newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	src = folder(t)
	setJob(t, a, "j", keep, src)
	return a, src, runJob(t, a, "j").Results[0].BackupID
}

func TestCheckIsRemembered(t *testing.T) {
	a, _, id := backedUp(t, repo.Retention{})
	if c := checksOf(a); c.Quick != nil || c.Full != nil || c.Failed != nil {
		t.Errorf("before any check: %+v", c)
	}
	if res := checkNow(t, a, false); len(res.Backups) != 1 || len(res.Damaged) != 0 {
		t.Errorf("checked %+v", res)
	}
	if c := checksOf(a); c.Quick == nil || c.Quick.Backups != 1 || c.Quick.Start.IsZero() || c.Quick.End.Before(c.Quick.Start) || c.Full != nil || len(c.Damaged()) != 0 {
		t.Errorf("after a good check: %+v", c)
	}

	remove(t, stored(t, a, "p"))
	res := checkNow(t, a, false)
	if !slices.Equal(ids(res.Damaged), []string{id}) || len(res.Damaged[0].Problems) != 1 {
		t.Errorf("found %+v, want one file in %s", res.Damaged, id)
	}
	a = newAgent(t, a.dir) // it must outlast a restart
	d := checksOf(a).Damaged()
	if !slices.Equal(ids(d), []string{id}) || d[0].ProblemCount != 1 {
		t.Errorf("remembered %+v, want %s", d, id)
	}
	// There can be thousands of them, and all are saved with every change.
	if d[0].Problems != nil {
		t.Errorf("the state keeps the names of the files: %+v", d[0].Problems)
	}
}

// A quick check can't see all that a full one can, so it must not take back what
// that found. Once the backup is gone, there is nothing left to warn about.
func TestQuickCheckKeepsWhatAFullOneFound(t *testing.T) {
	a, src, id := backedUp(t, repo.Retention{Latest: 1})
	spoil(t, stored(t, a, "p"))
	if res := checkNow(t, a, false); len(res.Damaged) != 0 {
		t.Fatalf("a quick check found %+v", res.Damaged)
	}
	if res := checkNow(t, a, true); !slices.Equal(ids(res.Damaged), []string{id}) {
		t.Fatalf("a full check found %+v, want %s", res.Damaged, id)
	}
	checkNow(t, a, false)
	if got := ids(checksOf(a).Damaged()); !slices.Equal(got, []string{id}) {
		t.Errorf("after a quick check, %v is damaged, want %s", got, id)
	}

	writeFile(t, filepath.Join(src, "f"), "something else")
	runJob(t, a, "j")
	checkNow(t, a, false)
	if got := checksOf(a).Damaged(); len(got) != 0 {
		t.Errorf("still warns about a deleted backup: %+v", got)
	}
}

func TestFullCheckReplacesEarlierOnes(t *testing.T) {
	a, _, _ := backedUp(t, repo.Retention{})
	pack := stored(t, a, "p")[0]
	if err := os.Rename(pack, pack+".away"); err != nil {
		t.Fatal(err)
	}
	if res := checkNow(t, a, false); len(res.Damaged) != 1 {
		t.Fatalf("found %+v", res.Damaged)
	}
	if err := os.Rename(pack+".away", pack); err != nil {
		t.Fatal(err)
	}
	checkNow(t, a, true)
	if c := checksOf(a); len(c.Damaged()) != 0 || c.Full == nil {
		t.Errorf("after a good full check: %+v", c)
	}
}

// Without part of the list of what is stored, newer backups are gone without a
// trace. Only this computer still knows about them.
func TestCheckMissesABackup(t *testing.T) {
	a, src, first := backedUp(t, repo.Retention{})
	before := stored(t, a, "x")
	time.Sleep(10 * time.Millisecond) // Windows has a coarse clock
	writeFile(t, filepath.Join(src, "f"), "new")
	second := runJob(t, a, "j").Results[0].BackupID
	remove(t, slices.DeleteFunc(stored(t, a, "x"), func(p string) bool { return slices.Contains(before, p) }))

	res := checkNow(t, a, false)
	if len(res.Backups) != 1 || res.Backups[0].ID != first {
		t.Fatalf("checked %+v, want only %s", res.Backups, first)
	}
	if !slices.Equal(ids(res.Damaged), []string{second}) || res.Damaged[0].Source != src || res.Damaged[0].ProblemCount != 1 ||
		!strings.Contains(res.Damaged[0].Problems[0].Message, "no longer") {
		t.Errorf("found %+v, want the lost backup %s", res.Damaged, second)
	}
	if got := ids(checksOf(a).Damaged()); !slices.Equal(got, []string{second}) {
		t.Errorf("remembered %v, want %s", got, second)
	}
}

func TestFailedCheckIsRememberedUntilAGoodOne(t *testing.T) {
	a, _, id := backedUp(t, repo.Retention{})
	remove(t, stored(t, a, "p"))
	checkNow(t, a, false)

	dir := a.Status().repository("disk").Target.Path
	if err := os.Rename(dir, dir+".away"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Check(context.Background(), "disk", false); err == nil {
		t.Fatal("a check without its repository succeeded")
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the check made a folder where the repository was: %v", err)
	}
	c := checksOf(newAgent(t, a.dir))
	if c.Failed == nil || c.Failed.Error == "" || c.Failed.Start.IsZero() {
		t.Errorf("the failed check isn't remembered: %+v", c)
	}
	if !slices.Equal(ids(c.Damaged()), []string{id}) {
		t.Errorf("a check that didn't work took back what an earlier one found: %+v", c)
	}
	if err := os.Rename(dir+".away", dir); err != nil {
		t.Fatal(err)
	}
	checkNow(t, a, false)
	if c := checksOf(a); c.Failed != nil {
		t.Errorf("after a check that worked: %+v", c.Failed)
	}
}

func TestCheckThatIsNotRemembered(t *testing.T) {
	a, _, _ := backedUp(t, repo.Retention{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Check(ctx, "disk", false); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled check: %v", err)
	}
	if _, err := a.Check(context.Background(), "other", false); !errors.Is(err, ErrNotFound) {
		t.Errorf("a repository that isn't there: %v", err)
	}
	if c := checksOf(a); c.Quick != nil || c.Failed != nil {
		t.Errorf("remembered %+v", c)
	}
}

// Neither a backup nor a restore has to wait for a check, which can take hours.
func TestCheckIsInNobodysWay(t *testing.T) {
	a, _, id := backedUp(t, repo.Retention{})
	if err := a.checking.take(context.Background()); err != nil { // as a running check does
		t.Fatal(err)
	}
	r, sec, err := a.repository("disk")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	opened, err := a.open(ctx, r, sec, "check")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunJob(ctx, "j"); err != nil {
		t.Errorf("a backup during a check: %v", err)
	}
	if err := a.Restore(ctx, "disk", id, t.TempDir(), repo.RestoreOptions{}); err != nil {
		t.Errorf("a restore during a check: %v", err)
	}
	if res, err := opened.Check(ctx, true); err != nil || len(res.Damaged) != 0 {
		t.Errorf("the check, after both: %+v, %v", res.Damaged, err)
	}
	if err := opened.Close(ctx); err != nil {
		t.Error(err)
	}
	a.checking.release()

	// And a check doesn't wait for a backup.
	if err := a.backing.take(ctx); err != nil {
		t.Fatal(err)
	}
	defer a.backing.release()
	if _, err := a.Check(ctx, "disk", false); err != nil {
		t.Errorf("a check during a backup: %v", err)
	}
	cfg := a.config(r, sec, "check")
	if !cfg.ReadOnly || cfg.StateDir == a.config(r, sec, "backup").StateDir || cfg.StateDir == a.config(r, sec, "restore").StateDir {
		t.Errorf("a check opens the repository with %+v", cfg)
	}
}

func TestChecksRunByThemselves(t *testing.T) {
	a, _, _ := backedUp(t, repo.Retention{})
	created := a.Status().repository("disk").Created
	at := func(after time.Duration) {
		a.now = func() time.Time { return created.Add(after) }
		a.checkDue(context.Background())
	}
	day := 24 * time.Hour
	at(6 * day)
	if c := checksOf(a); c.Quick != nil {
		t.Fatalf("checked a new repository after 6 days: %+v", c.Quick)
	}
	at(7 * day)
	first := checksOf(a).Quick
	if first == nil || !first.Start.Equal(created.Add(7*day)) {
		t.Fatalf("after a week: %+v", first)
	}
	at(8 * day)
	if c := checksOf(a); !c.Quick.Start.Equal(first.Start) {
		t.Errorf("checked again after a day: %+v", c.Quick)
	}

	// A check that fails is tried again soon, but not every minute.
	dir := a.Status().repository("disk").Target.Path
	if err := os.Rename(dir, dir+".away"); err != nil {
		t.Fatal(err)
	}
	at(14 * day)
	failed := checksOf(a).Failed
	if failed == nil {
		t.Fatal("the failed check isn't remembered")
	}
	at(14*day + time.Minute)
	if c := checksOf(a); !c.Failed.Start.Equal(failed.Start) {
		t.Errorf("tried again after a minute: %+v", c.Failed)
	}
	if err := os.Rename(dir+".away", dir); err != nil {
		t.Fatal(err)
	}
	at(14*day + time.Hour)
	if c := checksOf(a); c.Failed != nil || c.Quick.Start.Equal(first.Start) {
		t.Errorf("an hour later: %+v", c)
	}

	// Damage is no reason to look all the time.
	remove(t, stored(t, a, "p"))
	at(22 * day)
	found := checksOf(a)
	if len(found.Damaged()) != 1 {
		t.Fatalf("found %+v", found)
	}
	at(23 * day)
	if c := checksOf(a); !c.Quick.Start.Equal(found.Quick.Start) {
		t.Errorf("checked again a day after it found damage: %+v", c.Quick)
	}
}

func TestNextCheck(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) *Check { return &Check{Start: now.Add(-d)} }
	const day = 24 * time.Hour
	for name, tc := range map[string]struct {
		checks Checks
		want   time.Duration // from now
	}{
		"new":                 {Checks{}, 4 * day},
		"quick":               {Checks{Quick: ago(day), Full: ago(5 * day)}, 6 * day},
		"full":                {Checks{Full: ago(2 * day)}, 5 * day},
		"failed":              {Checks{Quick: ago(8 * day), Failed: &FailedCheck{Start: now.Add(-time.Minute)}}, 59 * time.Minute},
		"the clock went back": {Checks{Quick: ago(-300 * day)}, 0},
		"also for a failure":  {Checks{Failed: &FailedCheck{Start: now.Add(300 * day)}}, 0},
	} {
		r := Repository{Created: now.Add(-3 * day), Checks: tc.checks}
		if got := r.nextCheck(now).Sub(now); got != tc.want {
			t.Errorf("%s: in %v, want %v", name, got, tc.want)
		}
	}
	if got := (Repository{Created: now.Add(day)}).nextCheck(now); !got.Equal(now) {
		t.Errorf("made in the future: %v, want %v", got, now)
	}
}

// A backup has the disk to itself, unless there never is a quiet moment.
func TestDueCheckLetsABackupFinish(t *testing.T) {
	a, _, _ := backedUp(t, repo.Retention{})
	created := a.Status().repository("disk").Created
	a.setRunning("j")
	a.now = func() time.Time { return created.Add(checkEvery) }
	a.checkDue(context.Background())
	if c := checksOf(a); c.Quick != nil {
		t.Errorf("checked during a backup: %+v", c.Quick)
	}
	a.now = func() time.Time { return created.Add(checkEvery + checkPatience) }
	a.checkDue(context.Background())
	if c := checksOf(a); c.Quick == nil {
		t.Error("backups that never stop keep the check from ever running")
	}
}

func TestNoCheckWithoutBackupsOrDisk(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	a.now = func() time.Time { return time.Now().Add(30 * 24 * time.Hour) }
	a.checkDue(context.Background())
	if c := checksOf(a); c != (Checks{}) {
		t.Errorf("checked a repository that no job uses: %+v", c)
	}

	a, u := usbJob(t)
	if _, err := a.RunJob(context.Background(), "j"); err != nil {
		t.Fatal(err)
	}
	u.unplug()
	a.now = func() time.Time { return time.Now().Add(30 * 24 * time.Hour) }
	a.checkDue(context.Background())
	usb := func() Checks { return a.Status().repository("usb").Checks }
	if c := usb(); c != (Checks{}) {
		t.Errorf("a disk that isn't connected counts as a failed check: %+v", c.Failed)
	}
	if _, err := a.Check(context.Background(), "usb", false); !errors.Is(err, volume.ErrOffline) {
		t.Errorf("asking for a check without the disk: %v", err)
	}
	u.plugInAt(filepath.Join(t.TempDir(), "F"))
	a.checkDue(context.Background())
	if c := usb(); c.Quick == nil {
		t.Errorf("not checked when the disk was back: %+v", c)
	}
}

// The service's own loop has to do it, and stopping has to wait for it.
func TestServiceChecks(t *testing.T) {
	a, _, _ := backedUp(t, repo.Retention{})
	a.now = func() time.Time { return time.Now().Round(0).Add(30 * 24 * time.Hour) }
	start(t, a)
	waitUntil(t, "a check has run", func() bool { return checksOf(a).Quick != nil })
}

// Members learn that something is wrong, and nothing about what or where.
func TestOverviewWarnsAboutChecks(t *testing.T) {
	a, src, id := backedUp(t, repo.Retention{})
	if j := overviewOf(t, a, "j"); j.Damaged || j.CheckFailed {
		t.Error("warned before there is anything to warn about")
	}
	good, err := json.Marshal(a.Overview())
	if err != nil {
		t.Fatal(err)
	}
	bad := &Check{Backups: 1, Damaged: []repo.DamagedBackup{{ID: id, Source: src, ProblemCount: 7}}}
	for name, c := range map[string]struct {
		checks          Checks
		damaged, failed bool
	}{
		"damage":             {Checks{Quick: bad}, true, false},
		"damage by a full":   {Checks{Quick: &Check{Backups: 1}, Full: bad}, true, false},
		"a check that fails": {Checks{Failed: &FailedCheck{Error: "can't read " + src}}, false, true},
	} {
		if err := a.update(func(s *state) error { s.repository("disk").Checks = c.checks; return nil }); err != nil {
			t.Fatal(err)
		}
		o := a.Overview()
		if j := &o.Jobs[0]; j.Damaged != c.damaged || j.CheckFailed != c.failed || j.Failed || j.Warned {
			t.Errorf("%s: %+v, want only a warning about that", name, *j)
		}
		o.Jobs[0].Damaged, o.Jobs[0].CheckFailed = false, false
		if text, err := json.Marshal(o); err != nil || string(text) != string(good) {
			t.Errorf("%s: the overview says more than that: %s, %v", name, text, err)
		}
	}
}

func TestStateFromBeforeChecks(t *testing.T) {
	a, _, _ := backedUp(t, repo.Retention{})
	data, err := os.ReadFile(filepath.Join(a.dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "checks") {
		t.Fatalf("this isn't what an earlier version writes:\n%s", data)
	}
	a = newAgent(t, a.dir)
	if c := checksOf(a); c != (Checks{}) || len(c.Damaged()) != 0 {
		t.Errorf("checks = %+v", c)
	}
	checkNow(t, a, false)
}

// loseBackup runs the job j and takes its backup out of the repository's index
// again. The files with the data and with the backup itself stay.
func loseBackup(t *testing.T, a *Agent) (backupID string) {
	t.Helper()
	before := stored(t, a, "x")
	id := runJob(t, a, "j").Results[0].BackupID
	remove(t, slices.DeleteFunc(stored(t, a, "x"), func(p string) bool { return slices.Contains(before, p) }))
	time.Sleep(10 * time.Millisecond) // Windows has a coarse clock
	return id
}

// The newest backup of a folder may be another computer's, which has a folder
// with the same path. It says nothing about ours.
func TestCheckMissesABackupOfThisComputer(t *testing.T) {
	src := folder(t)
	a := newAgent(t, t.TempDir())
	key := addRepository(t, a, "disk")
	setJob(t, a, "j", repo.Retention{}, src)
	runJob(t, a, "j")
	lost := loseBackup(t, a)

	b := newAgent(t, t.TempDir())
	if err := b.ConnectRepository(context.Background(), "disk", a.Status().repository("disk").Target, Credentials{}, key); err != nil {
		t.Fatal(err)
	}
	if err := b.update(func(s *state) error { s.Computer = "another"; return nil }); err != nil {
		t.Fatal(err)
	}
	setJob(t, b, "j", repo.Retention{Latest: 1}, src)
	runJob(t, b, "j")

	if res := checkNow(t, a, false); len(res.Backups) != 2 || !slices.Equal(ids(res.Damaged), []string{lost}) {
		t.Errorf("checked %+v and found %+v, want the lost backup %s", res.Backups, res.Damaged, lost)
	}
	if res := checkNow(t, b, false); len(res.Damaged) != 0 {
		t.Errorf("the other computer misses %+v", res.Damaged)
	}
}

// With daily backups and a weekly check, the one that is lost is rarely the last.
func TestCheckMissesAnOlderBackup(t *testing.T) {
	a, src, first := backedUp(t, repo.Retention{})
	lost := loseBackup(t, a)
	runJob(t, a, "j")
	a = newAgent(t, a.dir) // it must outlast a restart

	for _, full := range []bool{false, true, false} { // it stays lost
		res := checkNow(t, a, full)
		if len(res.Backups) != 2 || res.Backups[0].ID != first {
			t.Fatalf("checked %+v, want the first and the last", res.Backups)
		}
		if !slices.Equal(ids(res.Damaged), []string{lost}) || res.Damaged[0].Source != src || res.Damaged[0].Start.IsZero() ||
			!strings.Contains(res.Damaged[0].Problems[0].Message, "on purpose") {
			t.Errorf("full %v: found %+v, want the lost backup %s", full, res.Damaged, lost)
		}
		if got := ids(checksOf(a).Damaged()); !slices.Equal(got, []string{lost}) {
			t.Errorf("full %v: remembered %v, want %s", full, got, lost)
		}
	}
}

// A backup that is gone from the list is no better than a damaged one.
func TestQuickCheckKeepsDamageOfALostBackup(t *testing.T) {
	a, src, damaged := backedUp(t, repo.Retention{})
	index := stored(t, a, "x")
	spoil(t, stored(t, a, "p"))
	writeFile(t, filepath.Join(src, "f"), "something else")
	runJob(t, a, "j")
	if res := checkNow(t, a, true); !slices.Equal(ids(res.Damaged), []string{damaged}) {
		t.Fatalf("a full check found %+v, want %s", res.Damaged, damaged)
	}
	// Nothing but the last full check knows about this one, as if another
	// computer had made it.
	if err := a.update(func(s *state) error { delete(s.Made, s.repository("disk").ID); return nil }); err != nil {
		t.Fatal(err)
	}
	remove(t, index)
	if res := checkNow(t, a, false); len(res.Backups) != 1 {
		t.Fatalf("checked %+v, want only the second backup", res.Backups)
	}
	if got := ids(checksOf(a).Damaged()); !slices.Equal(got, []string{damaged}) {
		t.Errorf("after a quick check, %v is damaged, want %s", got, damaged)
	}
}

func TestPrunedBackupsAreNotMissed(t *testing.T) {
	a, _, _ := backedUp(t, repo.Retention{Latest: 1})
	for range 2 {
		time.Sleep(10 * time.Millisecond)
		runJob(t, a, "j")
		if res := checkNow(t, a, false); len(res.Backups) != 1 || len(res.Damaged) != 0 {
			t.Errorf("checked %+v and found %+v, want one good backup", res.Backups, res.Damaged)
		}
	}
}

// expects lists the IDs of the backups that a should find in the repository "disk".
func expects(a *Agent) (ids []string) {
	for _, b := range a.state.Made[a.Status().repository("disk").ID] {
		ids = append(ids, b.ID)
	}
	return ids
}

// A crash between saving what is to be deleted and deleting it, or after it, must
// not lead to a false alarm, and what wasn't deleted has to be missed later.
func TestCrashWhilePruning(t *testing.T) {
	ctx := context.Background()
	for _, deletes := range []bool{false, true} {
		a, src, first := backedUp(t, repo.Retention{})
		time.Sleep(10 * time.Millisecond)
		second := runJob(t, a, "j").Results[0].BackupID

		r, sec, err := a.repository("disk")
		if err != nil {
			t.Fatal(err)
		}
		opened, err := a.open(ctx, r, sec, "backup")
		if err != nil {
			t.Fatal(err)
		}
		crash := errors.New("crash")
		_, err = opened.Prune(ctx, src, repo.Retention{Latest: 1}, func(old []repo.Backup) error {
			if err := a.forget(r.ID, madeBackups(old)); err != nil || deletes {
				return err
			}
			return crash
		})
		if !deletes && !errors.Is(err, crash) || deletes && err != nil {
			t.Fatal(err)
		}
		if err := opened.Close(ctx); err != nil {
			t.Fatal(err)
		}

		a = newAgent(t, a.dir)
		if got := expects(a); !slices.Equal(got, []string{second}) {
			t.Errorf("deletes %v: expects %v, want %s", deletes, got, second)
		}
		want := []string{first, second}
		if deletes {
			want = want[1:]
		}
		if res := checkNow(t, a, false); len(res.Backups) != len(want) || len(res.Damaged) != 0 {
			t.Errorf("deletes %v: checked %+v and found %+v", deletes, res.Backups, res.Damaged)
		}
		want = append(want, runJob(t, a, "j").Results[0].BackupID)
		if got := expects(a); !slices.Equal(got, want) {
			t.Errorf("deletes %v: after another run it expects %v, want %v", deletes, got, want)
		}
	}
}

func TestPruneDuringACheck(t *testing.T) {
	a, _, first := backedUp(t, repo.Retention{Latest: 1})
	remove(t, stored(t, a, "p"))
	time.Sleep(10 * time.Millisecond)
	now, ran := a.now, false
	a.now = func() time.Time { // the check asks once it knows what to expect
		if !ran {
			ran = true
			if runJob(t, a, "j").Results[0].BackupID == first {
				t.Error("no new backup")
			}
		}
		return now()
	}
	res := checkNow(t, a, false)
	if len(res.Backups) != 1 || slices.Contains(ids(res.Damaged), first) || slices.Contains(ids(checksOf(a).Damaged()), first) {
		t.Errorf("checked %+v and found %+v, but %s was deleted meanwhile", res.Backups, res.Damaged, first)
	}
}

// An earlier version didn't save which backups it made, nor, at first, the
// name of the computer.
func TestStateFromBeforeMade(t *testing.T) {
	a, _, _ := backedUp(t, repo.Retention{Latest: 1})
	time.Sleep(10 * time.Millisecond)
	runJob(t, a, "j") // deletes the first
	older := func() {
		t.Helper()
		path := filepath.Join(a.dir, "state.json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var s map[string]any
		if err := json.Unmarshal(data, &s); err != nil {
			t.Fatal(err)
		}
		if s["made"] == nil {
			t.Fatalf("no backups in the state:\n%s", data)
		}
		delete(s, "made")
		delete(s, "computer")
		if data, err = json.Marshal(s); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		a = newAgent(t, a.dir)
	}
	older()
	if res := checkNow(t, a, false); len(res.Backups) != 1 || len(res.Damaged) != 0 {
		t.Errorf("checked %+v and found %+v, want one good backup", res.Backups, res.Damaged)
	}
	if got := expects(a); len(got) != 1 {
		t.Errorf("after a check it expects %v", got)
	}

	setJob(t, a, "j", repo.Retention{}, a.Status().job("j").Sources...)
	time.Sleep(10 * time.Millisecond)
	lost := loseBackup(t, a)
	older()
	for range 2 {
		if res := checkNow(t, a, false); !slices.Equal(ids(res.Damaged), []string{lost}) {
			t.Errorf("found %+v, want the lost backup %s", res.Damaged, lost)
		}
	}
}

func TestAcceptMissing(t *testing.T) {
	a, _, _ := backedUp(t, repo.Retention{})
	first := loseBackup(t, a)
	checkNow(t, a, true)
	second := loseBackup(t, a)
	if err := a.AcceptMissing("disk"); err != nil {
		t.Fatal(err)
	}
	if got := checksOf(a).Damaged(); len(got) != 0 {
		t.Errorf("still warns about %+v", got)
	}
	a = newAgent(t, a.dir)
	// Nobody has been told about the second one, so nobody can have accepted it.
	if res := checkNow(t, a, false); !slices.Equal(ids(res.Damaged), []string{second}) {
		t.Errorf("found %+v, want %s and not %s", res.Damaged, second, first)
	}

	// Damage is nothing to accept.
	remove(t, stored(t, a, "p"))
	checkNow(t, a, false)
	if err := a.AcceptMissing("disk"); err != nil {
		t.Fatal(err)
	}
	if got := checksOf(a).Damaged(); len(got) != 1 || got[0].Missing {
		t.Errorf("after accepting what is missing: %+v, want the damaged backup", got)
	}
	if err := a.AcceptMissing("other"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a repository that isn't there: %v", err)
	}
}

func TestMissing(t *testing.T) {
	day := func(n int) time.Time { return time.Date(2026, 12, n, 0, 0, 0, 7, time.UTC) }
	r := Repository{Name: "disk", ID: "r"}
	last := []Job{{Repository: "disk", Last: &Run{Results: []Result{{Source: "/a", Start: day(2), BackupID: "2"}}}}}
	made := map[string][]madeBackup{"r": {{"2", "/a", day(2)}, {"1", "/a", day(1)}}, "other": {{"9", "/a", day(1)}}}
	for name, tc := range map[string]struct {
		s    state
		list []repo.Backup
		want []string
	}{
		"nothing listed":          {state{Made: made}, nil, []string{"1", "2"}},
		"pinned with kopia":       {state{Made: made}, []repo.Backup{{ID: "1", Host: "me"}, {ID: "3", Host: "me", Source: "/a", Start: day(2).Local()}}, nil},
		"another computer's":      {state{Made: made}, []repo.Backup{{ID: "1", Host: "me"}, {ID: "3", Host: "you", Source: "/a", Start: day(2)}}, []string{"2"}},
		"earlier, listed":         {state{Jobs: last}, []repo.Backup{{ID: "2", Host: "old name", Source: "/a", Start: day(2)}}, nil},
		"earlier, replaced":       {state{Jobs: last}, []repo.Backup{{ID: "3", Host: "me", Source: "/a", Start: day(3)}}, nil},
		"earlier, not replaced":   {state{Jobs: last}, []repo.Backup{{ID: "3", Host: "you", Source: "/a", Start: day(3)}}, []string{"2"}},
		"earlier, only older":     {state{Jobs: last}, []repo.Backup{{ID: "1", Host: "me", Source: "/a", Start: day(1)}}, []string{"2"}},
		"earlier, another folder": {state{Jobs: last}, []repo.Backup{{ID: "3", Host: "me", Source: "/b", Start: day(3)}}, []string{"2"}},
	} {
		tc.s.Computer = "me"
		if got := ids(tc.s.missing(r, tc.list)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v are missing, want %v", name, got, tc.want)
		}
	}
}

func TestForgottenRepositoryLeavesNoList(t *testing.T) {
	a, _, _ := backedUp(t, repo.Retention{})
	if len(expects(a)) != 1 {
		t.Fatal("the backup isn't in the state")
	}
	if err := errors.Join(a.RemoveJob("j"), a.ForgetRepository(context.Background(), "disk")); err != nil {
		t.Fatal(err)
	}
	if len(a.state.Made) != 0 {
		t.Errorf("still has %+v", a.state.Made)
	}
}

// If the state can't be saved, it doesn't say when the last check was.
func TestCheckThatCantBeSavedIsNotRepeatedAtOnce(t *testing.T) {
	a, _, _ := backedUp(t, repo.Retention{})
	due := a.Status().repository("disk").Created.Add(checkEvery)
	at := func(after time.Duration) {
		a.now = func() time.Time { return due.Add(after) }
		a.checkDue(context.Background())
	}
	path := filepath.Join(a.dir, "state.json")
	if err := errors.Join(os.Rename(path, path+".away"), os.Mkdir(path, 0o700)); err != nil {
		t.Fatal(err)
	}
	at(0)
	if err := errors.Join(os.Remove(path), os.Rename(path+".away", path)); err != nil {
		t.Fatal(err)
	}
	at(time.Minute)
	if c := checksOf(a); c != (Checks{}) {
		t.Errorf("checked again after a minute: %+v", c)
	}
	at(time.Hour)
	if c := checksOf(a); c.Quick == nil {
		t.Errorf("an hour later: %+v", c)
	}
}
