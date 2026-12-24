// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
	kfs "github.com/kopia/kopia/fs"
	kopia "github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/repo/content"
	"github.com/kopia/kopia/repo/maintenance"
	"github.com/kopia/kopia/repo/manifest"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/snapshotmaintenance"
	"github.com/kopia/kopia/snapshot/upload"
)

// openKopia opens the repository with Kopia directly.
func openKopia(t *testing.T, cfg repo.Config, id string) kopia.DirectRepository {
	t.Helper()
	ctx := repo.Guarded(context.Background(), id)
	st, err := repo.OpenStorage(ctx, cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	// Kauri's own name for this computer, which decides who owns the maintenance.
	host := cfg.Computer
	if host == "" {
		if host, err = os.Hostname(); err != nil {
			t.Fatal(err)
		}
	}
	configFile := filepath.Join(t.TempDir(), "kopia.config")
	err = kopia.Connect(ctx, configFile, st, testKey.Reveal(), &kopia.ConnectOptions{
		ClientOptions: kopia.ClientOptions{Hostname: host, Username: "kauri"},
	})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := kopia.Open(ctx, configFile, testKey.Reveal(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := rep.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return rep.(kopia.DirectRepository)
}

func kopiaWrite(t *testing.T, rep kopia.DirectRepository, f func(context.Context, kopia.DirectRepositoryWriter) error) {
	t.Helper()
	if err := kopia.DirectWriteSession(context.Background(), rep, kopia.WriteSessionOptions{}, f); err != nil {
		t.Fatal(err)
	}
}

// history is a repository whose backups were made at times the test chose.
type history struct {
	cfg      repo.Config
	id       string
	src      string
	rep      kopia.DirectRepository
	template *snapshot.Manifest
}

// newHistory backs up a small folder, then removes that backup's manifest and
// keeps it as the template for add.
func newHistory(t *testing.T, more ...string) *history {
	t.Helper()
	h := &history{src: filepath.Join(t.TempDir(), "s")}
	for _, name := range append(more, "f.txt") {
		write(t, filepath.Join(h.src, name), []byte("hello"))
	}
	h.cfg, h.id = createRepo(t)
	b := backup(t, openRepo(t, h.cfg, h.id), h.src)
	h.rep = openKopia(t, h.cfg, h.id)
	var err error
	if h.template, err = snapshot.LoadSnapshot(context.Background(), h.rep, manifest.ID(b.ID)); err != nil {
		t.Fatal(err)
	}
	kopiaWrite(t, h.rep, func(ctx context.Context, w kopia.DirectRepositoryWriter) error {
		return w.DeleteManifest(ctx, manifest.ID(b.ID))
	})
	return h
}

// add records a backup of h.src that started at the given time, after applying
// edits to its manifest.
func (h *history) add(t *testing.T, start time.Time, edits ...func(*snapshot.Manifest)) string {
	t.Helper()
	m := *h.template
	m.StartTime = kfs.UTCTimestampFromTime(start)
	m.EndTime = m.StartTime.Add(time.Minute)
	for _, edit := range edits {
		edit(&m)
	}
	kopiaWrite(t, h.rep, func(ctx context.Context, w kopia.DirectRepositoryWriter) error {
		_, err := snapshot.SaveSnapshot(ctx, w, &m)
		return err
	})
	return string(m.ID)
}

// prune opens the repository afresh, so that it sees what add wrote.
func (h *history) prune(t *testing.T, source string, keep repo.Retention) int {
	t.Helper()
	n, err := openRepo(t, h.cfg, h.id).Prune(context.Background(), source, keep, nil)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	return n
}

// manifests returns the IDs of all backups and checkpoints on the target, as a
// machine that has never opened it before sees them.
func (h *history) manifests(t *testing.T) []string {
	t.Helper()
	cfg := h.cfg
	cfg.StateDir = t.TempDir()
	openRepo(t, cfg, h.id)
	ids, err := snapshot.ListSnapshotManifests(context.Background(), openKopia(t, cfg, h.id), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var list []string
	for _, id := range ids {
		list = append(list, string(id))
	}
	return list
}

func (h *history) assertManifests(t *testing.T, want ...string) {
	t.Helper()
	got := h.manifests(t)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("on the target: %v\nwant: %v", got, want)
	}
}

// files gives a backup another number of files and problems.
func files(count int64, problems int) func(*snapshot.Manifest) {
	return func(m *snapshot.Manifest) {
		root := *m.RootEntry
		summary := *root.DirSummary
		summary.TotalFileCount, summary.FatalErrorCount = count, problems
		root.DirSummary = &summary
		m.RootEntry = &root
	}
}

func checkpoint(m *snapshot.Manifest) { m.IncompleteReason = upload.IncompleteReasonCheckpoint }

func TestPruneKeepsWhatTheRulesCover(t *testing.T) {
	t.Parallel()
	h := newHistory(t)
	starts := []string{ // newest first, named a to g in the table
		"2024-06-14T12:30:00Z",
		"2024-06-14T12:10:00Z",
		"2024-06-14T09:00:00Z",
		"2024-06-13T09:00:00Z",
		"2024-06-05T09:00:00Z",
		"2024-05-21T09:00:00Z",
		"2023-12-30T09:00:00Z",
	}
	tests := []struct {
		name string
		keep repo.Retention
		want string
	}{
		{"latest", repo.Retention{Latest: 2}, "ab"},
		{"hourly", repo.Retention{Hourly: 4}, "acde"},
		{"daily", repo.Retention{Daily: 2}, "ad"},
		{"weekly", repo.Retention{Weekly: 2}, "ae"},
		{"monthly", repo.Retention{Monthly: 2}, "af"},
		{"annual", repo.Retention{Annual: 2}, "ag"},
		{"rules add up", repo.Retention{Latest: 2, Monthly: 2}, "abf"},
		// The newest backup survives whichever rule is the only one.
		{"1 latest", repo.Retention{Latest: 1}, "a"},
		{"1 hourly", repo.Retention{Hourly: 1}, "a"},
		{"1 daily", repo.Retention{Daily: 1}, "a"},
		{"1 weekly", repo.Retention{Weekly: 1}, "a"},
		{"1 monthly", repo.Retention{Monthly: 1}, "a"},
		{"1 annual", repo.Retention{Annual: 1}, "a"},
		// Asking for a huge number must not overflow into keeping nothing.
		{"huge hourly", repo.Retention{Hourly: math.MaxInt}, "acdefg"},
		{"huge everything", repo.Retention{Latest: math.MaxInt, Hourly: math.MaxInt, Daily: math.MaxInt,
			Weekly: math.MaxInt, Monthly: math.MaxInt, Annual: math.MaxInt}, "abcdefg"},
	}
	name := map[string]string{} // ID to "case/letter"
	for _, tc := range tests {
		for i, s := range starts {
			start, err := time.Parse(time.RFC3339, s)
			if err != nil {
				t.Fatal(err)
			}
			id := h.add(t, start, func(m *snapshot.Manifest) { m.Source.Path = filepath.Join(h.src, tc.name) })
			name[id] = tc.name + "/" + string(rune('a'+i))
		}
	}
	r := openRepo(t, h.cfg, h.id)
	for _, tc := range tests {
		n, err := r.Prune(context.Background(), filepath.Join(h.src, tc.name), tc.keep, nil)
		if err != nil || n != len(starts)-len(tc.want) {
			t.Errorf("%s: Prune = %d, %v; want %d", tc.name, n, err, len(starts)-len(tc.want))
		}
	}
	got := map[string]string{}
	for _, id := range h.manifests(t) {
		c, letter, _ := strings.Cut(name[id], "/")
		got[c] += letter
	}
	for _, tc := range tests {
		kept := []byte(got[tc.name])
		slices.Sort(kept)
		if string(kept) != tc.want {
			t.Errorf("%s: kept %q, want %q", tc.name, kept, tc.want)
		}
	}
}

// A computer that was off for a while, or whose clock was once far ahead, must
// not lose its history to the next backup.
func TestPruneCountsOnlyPeriodsWithBackups(t *testing.T) {
	t.Parallel()
	h := newHistory(t)
	last := time.Date(2020, 6, 30, 9, 0, 0, 0, time.UTC)
	var days []string // newest first
	for i := range 10 {
		days = append(days, h.add(t, last.AddDate(0, 0, -i)))
	}
	newest := h.add(t, last.AddDate(3, 0, 0))
	if n := h.prune(t, h.src, repo.Retention{Daily: 7}); n != 4 {
		t.Errorf("Prune = %d, want 4", n)
	}
	h.assertManifests(t, append(days[:6:6], newest)...)
}

func TestPruneRefusesRetentionThatKeepsNothing(t *testing.T) {
	t.Parallel()
	h := newHistory(t)
	now := time.Now()
	ids := []string{h.add(t, now.Add(-2*time.Hour)), h.add(t, now.Add(-time.Hour))}
	r := openRepo(t, h.cfg, h.id)
	for _, keep := range []repo.Retention{{}, {Latest: -1}, {Latest: 1, Daily: -1}} {
		if n, err := r.Prune(context.Background(), h.src, keep, nil); err == nil || n != 0 {
			t.Errorf("Prune(%+v) = %d, %v; want an error", keep, n, err)
		}
	}
	h.assertManifests(t, ids...)
}

func TestPruneOnlyTouchesThisMachinesBackupsOfTheSource(t *testing.T) {
	t.Parallel()
	h := newHistory(t)
	now := time.Now()
	h.add(t, now.Add(-3*time.Hour))
	want := []string{h.add(t, now.Add(-2*time.Hour))}
	for _, edit := range []func(*snapshot.Manifest){
		func(m *snapshot.Manifest) { m.Source.Host = "another-machine" },
		func(m *snapshot.Manifest) { m.Source.UserName = "someone" },
		func(m *snapshot.Manifest) { m.Source.Path = filepath.Dir(h.src) },
		func(m *snapshot.Manifest) { m.Source.Path = filepath.Join(h.src, "sub") },
	} {
		want = append(want, h.add(t, now.Add(-5*time.Hour), edit), h.add(t, now.Add(-time.Hour), edit))
	}
	if n := h.prune(t, h.src, repo.Retention{Latest: 1}); n != 1 {
		t.Errorf("Prune = %d, want 1", n)
	}
	h.assertManifests(t, want...)
}

func TestPruneRemovesCheckpointsOnceABackupCompletes(t *testing.T) {
	t.Parallel()
	h := newHistory(t)
	now := time.Now()
	h.add(t, now.Add(-9*time.Hour))
	h.add(t, now.Add(-8*time.Hour), checkpoint)
	older := h.add(t, now.Add(-7*time.Hour))
	newer := h.add(t, now.Add(-6*time.Hour))
	// An interrupted backup resumes from this, and it must not use up a place.
	resume := h.add(t, now.Add(-time.Hour), checkpoint)

	if n := h.prune(t, h.src, repo.Retention{Latest: 2}); n != 1 {
		t.Errorf("Prune = %d, want 1: checkpoints aren't backups", n)
	}
	h.assertManifests(t, older, newer, resume)

	done := h.add(t, now.Add(-time.Minute))
	if n := h.prune(t, h.src, repo.Retention{Latest: 2}); n != 1 {
		t.Errorf("Prune = %d, want 1: checkpoints aren't backups", n)
	}
	h.assertManifests(t, newer, done)
}

// A backup made while the clock was wrong must not make every later one look
// old enough to delete.
func TestPruneIgnoresBackupsDatedInTheFuture(t *testing.T) {
	t.Parallel()
	h := newHistory(t)
	now := time.Now()
	h.add(t, now.Add(-48*time.Hour))
	newest := h.add(t, now.Add(-time.Hour))
	future := h.add(t, now.AddDate(5, 0, 0))
	if n := h.prune(t, h.src, repo.Retention{Latest: 1, Daily: 1}); n != 1 {
		t.Errorf("Prune = %d, want 1", n)
	}
	h.assertManifests(t, newest, future)
}

func TestPruneKeepsPinnedBackups(t *testing.T) {
	t.Parallel()
	h := newHistory(t)
	now := time.Now()
	pinned := h.add(t, now.Add(-3*time.Hour), func(m *snapshot.Manifest) { m.Pins = []string{"keep"} })
	h.add(t, now.Add(-2*time.Hour))
	newest := h.add(t, now.Add(-time.Hour))
	if n := h.prune(t, h.src, repo.Retention{Latest: 1}); n != 1 {
		t.Errorf("Prune = %d, want 1", n)
	}
	h.assertManifests(t, pinned, newest)
}

// Kopia applies its own default retention, 10 latest and so on, each time a
// long backup saves a checkpoint. Not parallel: it changes a package variable.
// Kopia doesn't wait for a checkpoint that is being saved when the backup
// finishes, so it can look newer than the backup it belongs to.
func TestPruneRemovesACheckpointSavedAfterItsBackup(t *testing.T) {
	h := newHistory(t)
	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	late := func(m *snapshot.Manifest) { m.EndTime = m.StartTime.Add(2 * time.Minute) }
	done := h.add(t, start)
	h.add(t, start, checkpoint, late)
	h.prune(t, h.src, repo.Retention{Latest: 100})
	h.assertManifests(t, done)

	// One of a backup that didn't finish is where the next one goes on.
	unfinished := h.add(t, start.Add(time.Hour), checkpoint, late)
	h.prune(t, h.src, repo.Retention{Latest: 100})
	h.assertManifests(t, done, unfinished)
}

func TestLongBackupDoesNotDeleteOldBackups(t *testing.T) {
	h := newHistory(t)
	h.src = sourceTree(t)
	h.template.Source.Path = h.src
	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	var want []string
	for i := range 15 {
		want = append(want, h.add(t, start.Add(time.Duration(i)*time.Minute)))
	}

	interval := *repo.CheckpointInterval
	*repo.CheckpointInterval = time.Millisecond
	defer func() { *repo.CheckpointInterval = interval }()
	r := openRepo(t, h.cfg, h.id)
	want = append(want, backup(t, r, h.src).ID)

	got := h.manifests(t)
	missing := 0
	for _, id := range want {
		if !slices.Contains(got, id) {
			missing++
		}
	}
	if missing > 0 {
		t.Errorf("%d of %d backups were deleted", missing, len(want))
	}
	if len(got) == len(want)-missing {
		t.Fatal("the backup made no checkpoints, so this proves nothing")
	}
	h.prune(t, h.src, repo.Retention{Latest: 100})
	h.assertManifests(t, want...)
}

// A computer that was renamed passes the name it had before, so that its older
// backups and the upkeep of the repository stay its own.
func TestComputerNameIsTheOneGiven(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg, id := createRepo(t)
	cfg.Computer = "name-from-before"
	src := t.TempDir()
	write(t, filepath.Join(src, "file"), []byte("x"))
	r := openRepo(t, cfg, id)
	backup(t, r, src)
	latest := backup(t, r, src)
	man, err := snapshot.LoadSnapshot(ctx, openKopia(t, cfg, id), manifest.ID(latest.ID))
	if err != nil {
		t.Fatal(err)
	}
	if man.Source.Host != cfg.Computer {
		t.Errorf("the backup is from %q, want %q", man.Source.Host, cfg.Computer)
	}
	if n, err := r.Prune(ctx, src, repo.Retention{Latest: 1}, nil); n != 1 || err != nil {
		t.Errorf("Prune = %d, %v, want 1 deleted", n, err)
	}
	if err := r.Maintain(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := owner(t, cfg, id), "kauri@"+cfg.Computer; got != want {
		t.Errorf("owner = %q, want %q", got, want)
	}
}

func schedule(t *testing.T, cfg repo.Config, id string) *maintenance.Schedule {
	t.Helper()
	s, err := maintenance.GetSchedule(context.Background(), openKopia(t, cfg, id))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func owner(t *testing.T, cfg repo.Config, id string) string {
	t.Helper()
	p, err := maintenance.GetParams(context.Background(), openKopia(t, cfg, id))
	if err != nil {
		t.Fatal(err)
	}
	return p.Owner
}

func TestMaintainRunsWhenDue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHistory(t)
	r := openRepo(t, h.cfg, h.id)
	if err := r.Maintain(ctx); err != nil {
		t.Fatalf("Maintain: %v", err)
	}
	if got, want := owner(t, h.cfg, h.id), "kauri@"+h.template.Source.Host; got != want {
		t.Errorf("owner = %q, want %q", got, want)
	}
	first := schedule(t, h.cfg, h.id)
	for _, task := range []maintenance.TaskType{maintenance.TaskSnapshotGarbageCollection, maintenance.TaskCleanupLogs} {
		if runs := first.Runs[task]; len(runs) != 1 || !runs[0].Success {
			t.Errorf("%s runs = %+v, want one success", task, runs)
		}
	}

	if err := r.Maintain(ctx); err != nil {
		t.Fatalf("second Maintain: %v", err)
	}
	if n := len(schedule(t, h.cfg, h.id).Runs[maintenance.TaskSnapshotGarbageCollection]); n != 1 {
		t.Errorf("garbage collection ran %d times, but it isn't due again yet", n)
	}

	kopiaWrite(t, openKopia(t, h.cfg, h.id), func(ctx context.Context, w kopia.DirectRepositoryWriter) error {
		s, err := maintenance.GetSchedule(ctx, w)
		if err != nil {
			return err
		}
		s.NextFullMaintenanceTime = time.Now().Add(-time.Minute)
		return maintenance.SetSchedule(ctx, w, s)
	})
	if err := r.Maintain(ctx); err != nil {
		t.Fatalf("third Maintain: %v", err)
	}
	if n := len(schedule(t, h.cfg, h.id).Runs[maintenance.TaskSnapshotGarbageCollection]); n != 2 {
		t.Errorf("garbage collection ran %d times, want 2", n)
	}
}

func TestMaintainLeavesAnotherOwnersRepositoryAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newHistory(t)
	r := openRepo(t, h.cfg, h.id)
	if _, err := r.Backups(ctx); err != nil { // r has now cached what is there
		t.Fatal(err)
	}
	kopiaWrite(t, openKopia(t, h.cfg, h.id), func(ctx context.Context, w kopia.DirectRepositoryWriter) error {
		p := maintenance.DefaultParams()
		p.Owner = "kauri@another-machine"
		return maintenance.SetParams(ctx, w, &p)
	})
	if err := r.Maintain(ctx); err != nil {
		t.Errorf("Maintain: %v", err)
	}
	if got := owner(t, h.cfg, h.id); got != "kauri@another-machine" {
		t.Errorf("owner = %q", got)
	}
	if s := schedule(t, h.cfg, h.id); len(s.Runs) != 0 {
		t.Errorf("maintenance ran: %+v", s.Runs)
	}
}

// packBytes is the space taken by file data on the target.
func packBytes(t *testing.T, cfg repo.Config) int64 {
	t.Helper()
	var total int64
	err := filepath.WalkDir(cfg.Path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(cfg.Path, p)
		if err != nil || !strings.HasPrefix(rel, string(content.PackBlobIDPrefixRegular)) {
			return err
		}
		info, err := d.Info()
		if err == nil {
			total += info.Size()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return total
}

func random(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// prunedRepo returns a repository that had two backups of the same folder, with
// 14 MB in each and nothing in common, and was pruned to the second.
//
// Both details matter. Kopia only frees whole packs. It moves live data out of
// packs with less than about 12 MB of it, but not if there is just one.
func prunedRepo(t *testing.T) (cfg repo.Config, id, src string, kept repo.Backup) {
	t.Helper()
	cfg, id = createRepo(t)
	r := openRepo(t, cfg, id)
	src = filepath.Join(t.TempDir(), "s")
	write(t, filepath.Join(src, "old.bin"), random(t, 14<<20))
	backup(t, r, src)
	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(sourceTree(t), src); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(src, "big2.bin"), random(t, 5<<20))
	kept = backup(t, r, src)
	if n, err := r.Prune(context.Background(), src, repo.Retention{Latest: 1}, nil); err != nil || n != 1 {
		t.Fatalf("Prune = %d, %v; want 1", n, err)
	}
	return cfg, id, src, kept
}

// reclaim runs full maintenance without Kopia's safety delays, which would
// spread it over days.
func reclaim(t *testing.T, cfg repo.Config, id string) {
	t.Helper()
	before := packBytes(t, cfg)
	kopiaWrite(t, openKopia(t, cfg, id), func(ctx context.Context, w kopia.DirectRepositoryWriter) error {
		return snapshotmaintenance.Run(ctx, w, maintenance.ModeFull, false, maintenance.SafetyNone)
	})
	if after := packBytes(t, cfg); before < 28<<20 || after > 15<<20 {
		t.Errorf("file data went from %d to %d bytes, want about half", before, after)
	}
}

func TestSpaceIsReclaimedAndTheKeptBackupRestores(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg, id, src, kept := prunedRepo(t)
	before := packBytes(t, cfg)
	long := openRepo(t, cfg, id) // stays open throughout, like the service
	if err := long.Maintain(ctx); err != nil {
		t.Fatalf("Maintain: %v", err)
	}
	if after := packBytes(t, cfg); after < before {
		t.Errorf("Maintain skipped the safety delays: file data went from %d to %d bytes", before, after)
	}
	reclaim(t, cfg, id)

	fresh := cfg
	fresh.StateDir = t.TempDir() // a cache would hide missing data
	for name, r := range map[string]*repo.Repo{"fresh": openRepo(t, fresh, id), "long-open": long} {
		dest := filepath.Join(t.TempDir(), "d")
		if err := r.Restore(ctx, kept.ID, dest, repo.RestoreOptions{}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		assertSameTree(t, src, dest)
	}
	// The next backup still works, and doesn't rely on data that is gone.
	write(t, filepath.Join(src, "new.txt"), []byte("new"))
	b := backup(t, long, src)
	fresh.StateDir = t.TempDir()
	dest := filepath.Join(t.TempDir(), "d")
	if err := openRepo(t, fresh, id).Restore(ctx, b.ID, dest, repo.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	assertSameTree(t, src, dest)
}

// A disk that starts to fail gives backups with most files missing. They must
// not push out the last good one.
func TestPruneKeepsTheMostCompleteBackup(t *testing.T) {
	h := newHistory(t)
	now := time.Now()
	h.add(t, now.Add(-7*time.Hour), files(100, 1))
	good := h.add(t, now.Add(-6*time.Hour), files(100, 1)) // one file is always locked
	h.add(t, now.Add(-5*time.Hour), files(3, 97))
	h.add(t, now.Add(-4*time.Hour), files(0, 0)) // an empty folder has no problems either
	h.add(t, now.Add(-3*time.Hour), files(3, 97))
	latest := h.add(t, now.Add(-2*time.Hour), files(3, 97))
	h.prune(t, h.src, repo.Retention{Latest: 1})
	h.assertManifests(t, good, latest)
}

// Most files can be gone without a single problem: a disk under the folder isn't
// mounted, or someone deleted them by mistake.
func TestPruneKeepsTheLastFullerBackup(t *testing.T) {
	day := 24 * time.Hour
	h := newHistory(t)
	now := time.Now()
	h.add(t, now.Add(-22*day), files(100, 0))
	fuller := h.add(t, now.Add(-20*day), files(90, 0))
	h.add(t, now.Add(-2*day), files(40, 0))
	latest := h.add(t, now.Add(-1*day), files(40, 0))
	h.prune(t, h.src, repo.Retention{Latest: 1})
	h.assertManifests(t, fuller, latest)

	// It doesn't stay for ever, or deleting files would never free their space.
	h = newHistory(t)
	h.add(t, now.Add(-31*day), files(90, 0))
	latest = h.add(t, now.Add(-1*day), files(40, 0))
	h.prune(t, h.src, repo.Retention{Latest: 1})
	h.assertManifests(t, latest)
}

func TestBackupSaysThatMostFilesAreGone(t *testing.T) {
	day := 24 * time.Hour
	h := newHistory(t) // its folder has one file
	now := time.Now()
	h.add(t, now.Add(-20*day), files(3, 0))
	h.add(t, now.Add(-1*day), files(2, 0)) // not more than twice as many
	b := backup(t, openRepo(t, h.cfg, h.id), h.src)
	if b.FilesBefore != 3 || b.Before.Sub(now.Add(-20*day)).Abs() > time.Second {
		t.Errorf("one file is left, and the backup says there were %d on %v", b.FilesBefore, b.Before)
	}

	// An empty folder is worth a warning however long ago there were files.
	other := newHistory(t)
	other.add(t, now.Add(-100*day), files(1, 0))
	if err := os.Remove(filepath.Join(other.src, "f.txt")); err != nil {
		t.Fatal(err)
	}
	if b := backup(t, openRepo(t, other.cfg, other.id), other.src); b.Files != 0 || b.FilesBefore != 1 {
		t.Errorf("a backup with %d files says there were %d", b.Files, b.FilesBefore)
	}

	same := newHistory(t)
	same.add(t, now.Add(-1*day))
	if b := backup(t, openRepo(t, same.cfg, same.id), same.src); b.FilesBefore != 0 || !b.Before.IsZero() {
		t.Errorf("nothing is gone, but the backup says there were %d files", b.FilesBefore)
	}
}

// Some programs change a file and put its time back, and a disk can damage one
// without anyone writing to it. Such a file looks like the one in the last backup.
func TestFirstBackupOfAMonthReadsEveryFile(t *testing.T) {
	h := newHistory(t)
	file := filepath.Join(h.src, "f.txt")
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	change := func(content string) {
		t.Helper()
		write(t, file, []byte(content))
		if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	h.add(t, time.Now().AddDate(0, -1, -3))
	for _, tc := range []struct{ now, backedUp string }{
		{"HELLO", "HELLO"}, // the first of this month
		{"later", "HELLO"}, // shows that the test fools the ordinary check
	} {
		change(tc.now)
		r := openRepo(t, h.cfg, h.id)
		b := backup(t, r, h.src)
		dest := filepath.Join(t.TempDir(), "d")
		if err := r.Restore(context.Background(), b.ID, dest, repo.RestoreOptions{}); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(dest, "f.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.backedUp {
			t.Errorf("the file has %q, and its backup %q, want %q", tc.now, got, tc.backedUp)
		}
	}
}

// A crash halfway must not leave anyone wondering where the backups went, so
// whoever wants to know has to hear of it first, and can still refuse.
func TestPruneSaysFirstWhatItWillDelete(t *testing.T) {
	t.Parallel()
	h := newHistory(t)
	now := time.Now()
	old := h.add(t, now.Add(-3*time.Hour))
	checkpoint := h.add(t, now.Add(-150*time.Minute), func(m *snapshot.Manifest) { m.IncompleteReason = "checkpoint" })
	kept := h.add(t, now.Add(-2*time.Hour))

	refused := errors.New("refused")
	calls := 0
	n, err := openRepo(t, h.cfg, h.id).Prune(context.Background(), h.src, repo.Retention{Latest: 1}, func(list []repo.Backup) error {
		calls++
		if len(list) != 1 || list[0].ID != old || list[0].Source != h.src || list[0].Host == "" {
			t.Errorf("about to delete %+v, want only %s", list, old)
		}
		return refused
	})
	if !errors.Is(err, refused) || n != 0 || calls != 1 {
		t.Errorf("Prune = %d, %v after %d calls, want it to stop", n, err, calls)
	}
	h.assertManifests(t, old, checkpoint, kept)

	never := func(list []repo.Backup) error {
		t.Errorf("called for %+v", list)
		return nil
	}
	if n := h.prune(t, h.src, repo.Retention{Latest: 1}); n != 1 {
		t.Errorf("Prune = %d, want 1", n)
	}
	if _, err := openRepo(t, h.cfg, h.id).Prune(context.Background(), h.src, repo.Retention{Latest: 1}, never); err != nil {
		t.Error(err)
	}
	h.assertManifests(t, kept)
}
