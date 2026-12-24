// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/volume"
)

// snapshotJob backs up a folder that holds "live", with a stand-in for a snapshot
// that holds "frozen".
type snapshotJob struct {
	a        *Agent
	source   string
	job      Job
	snap     *volume.Snapshot
	released int
}

func newSnapshotJob(t *testing.T) *snapshotJob {
	t.Helper()
	s := &snapshotJob{a: newAgent(t, t.TempDir()), source: t.TempDir()}
	addRepository(t, s.a, "disk")
	writeFile(t, filepath.Join(s.source, "live"), "x")
	at := t.TempDir()
	writeFile(t, filepath.Join(at, "frozen"), "x")
	s.snap = &volume.Snapshot{
		Kind: "btrfs", Path: at,
		Live:    func(string) string { return "" },
		Check:   func(context.Context) error { return nil },
		Release: func() error { s.released++; return nil },
	}
	s.a.takeSnapshot = func(_ context.Context, folder string) (*volume.Snapshot, error) {
		if real, err := filepath.EvalSymlinks(s.source); err != nil || folder != real {
			t.Errorf("asked for a snapshot of %s, want %s without links (%v)", folder, s.source, err)
		}
		return s.snap, nil
	}
	s.job = Job{Name: "j", Repository: "disk", Sources: []string{s.source}}
	return s
}

// run returns the job's result, and the name of the file in the backup.
func (s *snapshotJob) run(t *testing.T) (Result, string, error) {
	t.Helper()
	if err := s.a.SetJob(s.job); err != nil {
		t.Fatal(err)
	}
	run, err := s.a.RunJob(context.Background(), "j")
	if len(run.Results) != 1 {
		t.Fatalf("results = %+v", run.Results)
	}
	res := run.Results[0]
	if err != nil {
		return res, "", err
	}
	dest := filepath.Join(t.TempDir(), "d")
	if err := s.a.Restore(context.Background(), "disk", res.BackupID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dest, "*"))
	if err != nil || len(files) != 1 {
		t.Fatalf("restored %q, %v", files, err)
	}
	return res, filepath.Base(files[0]), nil
}

func TestJobUsesASnapshot(t *testing.T) {
	t.Parallel()
	s := newSnapshotJob(t)
	res, file, err := s.run(t)
	if err != nil || file != "frozen" || res.Snapshot != "btrfs" || res.NoSnapshot != "" || res.Warning != "" {
		t.Errorf("backed up %q with %+v, %v; want the snapshot's file", file, res, err)
	}
	if s.released != 1 {
		t.Errorf("the snapshot was released %d times", s.released)
	}
}

func TestResultHasTheBackupsNotes(t *testing.T) {
	online, changed := repo.Paths{Count: 1, First: []string{"a"}}, repo.Paths{Count: 2, First: []string{"b", "c"}}
	var res Result
	res.fill(repo.Backup{OnlineOnly: online, Changed: changed})
	if !reflect.DeepEqual(res.OnlineOnly, online) || !reflect.DeepEqual(res.Changed, changed) {
		t.Errorf("result = %+v", res)
	}
}

func TestJobWithoutASnapshot(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		set        func(*snapshotJob)
		noSnapshot string // part of Result.NoSnapshot
		warning    string // part of Result.Warning
		fails      bool   // if the job requires a snapshot
	}{
		{
			name: "none available",
			set: func(s *snapshotJob) {
				s.a.takeSnapshot = func(context.Context, string) (*volume.Snapshot, error) {
					return nil, fmt.Errorf("%w: ext4", volume.ErrNoSnapshots)
				}
			},
			noSnapshot: "ext4", fails: true,
		},
		{
			name: "making one fails",
			set: func(s *snapshotJob) {
				s.a.takeSnapshot = func(context.Context, string) (*volume.Snapshot, error) { return nil, errors.New("broken") }
			},
			warning: "broken", fails: true,
		},
		{
			name: "it runs out of space",
			set: func(s *snapshotJob) {
				s.snap.Check = func(context.Context) error { return errors.New("full") }
			},
			warning: "full", fails: true,
		},
		{
			name: "it can't be removed",
			set: func(s *snapshotJob) {
				s.snap.Release = func() error { return errors.New("busy") }
			},
			warning: "busy",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newSnapshotJob(t)
			c.set(s)
			res, file, err := s.run(t)
			if err != nil {
				t.Fatal(err)
			}
			want := "live"
			if !c.fails {
				want = "frozen"
			}
			if file != want || (res.Snapshot != "") == c.fails {
				t.Errorf("backed up %q with %+v, want %q", file, res, want)
			}
			if !strings.Contains(res.NoSnapshot, c.noSnapshot) || (res.NoSnapshot == "") != (c.noSnapshot == "") {
				t.Errorf("NoSnapshot = %q, want %q", res.NoSnapshot, c.noSnapshot)
			}
			if !strings.Contains(res.Warning, c.warning) || (res.Warning == "") != (c.warning == "") {
				t.Errorf("Warning = %q, want %q", res.Warning, c.warning)
			}

			s.job.RequireSnapshot = true
			if res, _, err := s.run(t); (err != nil) != c.fails || (res.Error != "") != c.fails {
				t.Errorf("with a required snapshot: %+v, %v; want failure: %v", res, err, c.fails)
			}
		})
	}
}

func TestJobThatWantsNoSnapshot(t *testing.T) {
	t.Parallel()
	s := newSnapshotJob(t)
	s.job.NoSnapshot = true
	res, file, err := s.run(t)
	if err != nil || file != "live" || res.Snapshot != "" || res.NoSnapshot != "" || res.Warning != "" {
		t.Errorf("backed up %q with %+v, %v", file, res, err)
	}
	s.job.RequireSnapshot = true
	if err := s.a.SetJob(s.job); err == nil {
		t.Error("a job can both require and refuse snapshots")
	}
}

// Nothing is wrong with the snapshot if the source is missing.
func TestMissingSourceIsNotASnapshotProblem(t *testing.T) {
	t.Parallel()
	s := newSnapshotJob(t)
	s.job.Sources = []string{filepath.Join(s.source, "gone")}
	if res, _, err := s.run(t); err == nil || res.Warning != "" || res.NoSnapshot != "" {
		t.Errorf("result = %+v, %v", res, err)
	}
}

func TestLeftoverSnapshotsAreRemovedAtStart(t *testing.T) {
	a := newAgent(t, t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	var cleaned bool
	a.cleanSnapshots = func(context.Context) error { cleaned = true; cancel(); return errors.New("busy") }
	a.Run(ctx)
	if !cleaned {
		t.Error("nothing was cleaned up")
	}
}

// Windows has no room for many shadow copies, and a service can run for months.
func TestLeftoverSnapshotsAreRemovedBeforeABackup(t *testing.T) {
	t.Parallel()
	s := newSnapshotJob(t)
	var steps []string
	take := s.a.takeSnapshot
	s.a.takeSnapshot = func(ctx context.Context, folder string) (*volume.Snapshot, error) {
		steps = append(steps, "take")
		return take(ctx, folder)
	}
	s.a.cleanSnapshots = func(context.Context) error { steps = append(steps, "clean"); return errors.New("busy") }
	if _, file, err := s.run(t); err != nil || file != "frozen" {
		t.Errorf("backed up %q, %v", file, err)
	}
	if want := []string{"clean", "take"}; !slices.Equal(steps, want) {
		t.Errorf("did %q, want %q", steps, want)
	}
}
