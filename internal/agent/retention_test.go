// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/j-stuff/kauri/internal/repo"
)

// setJob saves a job called name that backs up sources to the repository "disk".
func setJob(t *testing.T, a *Agent, name string, keep repo.Retention, sources ...string) {
	t.Helper()
	if err := a.SetJob(Job{Name: name, Repository: "disk", Sources: sources, Keep: keep}); err != nil {
		t.Fatal(err)
	}
}

func runJob(t *testing.T, a *Agent, name string) Run {
	t.Helper()
	run, err := a.RunJob(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// backupsOf counts the backups of one folder.
func backupsOf(t *testing.T, a *Agent, source string) (n int) {
	t.Helper()
	list, err := a.Backups(context.Background(), "disk")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range list {
		if b.Source == source {
			n++
		}
	}
	return n
}

// folder returns a folder with one file in it.
func folder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "f"), "x")
	return dir
}

func TestJobKeepsWhatItsRulesSay(t *testing.T) {
	t.Parallel()
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	few, all := folder(t), folder(t)
	setJob(t, a, "few", repo.Retention{Latest: 2}, few)
	setJob(t, a, "all", repo.Retention{}, all)
	for range 3 {
		runJob(t, a, "all")
		runJob(t, a, "few")
	}
	if n := backupsOf(t, a, few); n != 2 {
		t.Errorf("%d backups of the job that keeps 2", n)
	}
	if n := backupsOf(t, a, all); n != 3 {
		t.Errorf("%d backups of the job without rules, want all 3", n)
	}
}

// An empty folder is often a disk that isn't mounted, and a failed backup is no
// reason to delete the good ones before it.
func TestNothingIsDeletedAfterAnEmptyOrFailedBackup(t *testing.T) {
	t.Parallel()
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	src := folder(t)
	setJob(t, a, "j", repo.Retention{Latest: 1}, src)
	runJob(t, a, "j")

	if err := os.Remove(filepath.Join(src, "f")); err != nil {
		t.Fatal(err)
	}
	empty := runJob(t, a, "j")
	if r := empty.Results[0]; r.FilesBefore != 1 || r.Before.IsZero() {
		t.Errorf("the run doesn't say that all files are gone: %+v", r)
	}
	if j := a.Overview().Jobs[0]; !j.FilesGone || j.Warned || j.SnapshotWarned {
		t.Error("members don't see that something is wrong")
	}
	if n := backupsOf(t, a, src); n != 2 {
		t.Errorf("%d backups after an empty one, want 2", n)
	}
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunJob(context.Background(), "j"); err == nil {
		t.Fatal("a missing folder was backed up")
	}
	if n := backupsOf(t, a, src); n != 2 {
		t.Errorf("%d backups after a failed one, want 2", n)
	}
}

// Pruning goes by folder, so the stricter of two jobs would delete the other's
// backups.
func TestSetJobRefusesRulesThatCannotWork(t *testing.T) {
	t.Parallel()
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	src := folder(t)
	setJob(t, a, "year", repo.Retention{Daily: 365}, src)
	for name, keep := range map[string]repo.Retention{
		"other rules":     {Latest: 1},
		"no rules":        {},
		"negative number": {Daily: 365, Latest: -1},
	} {
		if err := a.SetJob(Job{Name: "j", Repository: "disk", Sources: []string{src}, Keep: keep}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	setJob(t, a, "same", repo.Retention{Daily: 365}, src)
	if err := a.RemoveJob("same"); err != nil {
		t.Fatal(err)
	}
	setJob(t, a, "year", repo.Retention{Daily: 30}, src) // a job doesn't clash with itself
}

// The backups without the excluded files would push out the ones with them.
func TestSetJobRefusesOtherExcludesWhenBackupsAreDeleted(t *testing.T) {
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	src, all := folder(t), folder(t)
	set := func(name, source string, keep repo.Retention, exclude ...string) error {
		return a.SetJob(Job{Name: name, Repository: "disk", Sources: []string{source}, Keep: keep, Exclude: exclude})
	}
	week := repo.Retention{Daily: 7}
	if err := set("full", src, week); err != nil {
		t.Fatal(err)
	}
	if err := set("light", src, week, "*.iso"); err == nil {
		t.Error("accepted a job that would delete the full backups")
	}
	if err := set("full", src, week, "*.iso"); err != nil {
		t.Errorf("a job clashes with itself: %v", err)
	}
	if err := set("light", src, week, "*.iso"); err != nil {
		t.Errorf("the same excludes: %v", err)
	}
	for _, exclude := range []string{"*.iso", "*.tmp"} { // nothing is deleted
		if err := set("all"+exclude[2:], all, repo.Retention{}, exclude); err != nil {
			t.Errorf("without rules: %v", err)
		}
	}
}

func TestRunMaintainsTheRepository(t *testing.T) {
	t.Parallel()
	a := newAgent(t, t.TempDir())
	addRepository(t, a, "disk")
	log := filepath.Join(a.Status().Repositories[0].Target.Path, "kopia.maintenance.f")
	src := folder(t)
	setJob(t, a, "j", repo.Retention{}, filepath.Join(src, "gone"))
	if _, err := a.RunJob(context.Background(), "j"); err == nil {
		t.Fatal("a missing folder was backed up")
	}
	if _, err := os.Stat(log); err != nil {
		t.Errorf("no maintenance ran after a failed backup: %v", err)
	}

	// The backup is good even if the upkeep after it isn't.
	if err := os.WriteFile(log, []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	setJob(t, a, "j", repo.Retention{}, src)
	run := runJob(t, a, "j")
	if run.Warning == "" || run.Error != "" {
		t.Errorf("run = %+v, want a warning and no error", run)
	}
	if a.Status().Jobs[0].LastSuccess.IsZero() {
		t.Error("the backup was not counted as good")
	}
}
