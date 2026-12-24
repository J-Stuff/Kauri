// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
	kopia "github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/repo/content"
	"github.com/kopia/kopia/repo/content/index"
	"github.com/kopia/kopia/repo/logging"
	"github.com/kopia/kopia/repo/manifest"
	"github.com/kopia/kopia/repo/object"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/snapshotfs"
	"github.com/minio/minio-go/v7"
)

// closed runs f with an open repository and closes it, so that everything is
// stored and the next one to open it starts from what the target has.
func closed(t *testing.T, cfg repo.Config, id string, f func(*repo.Repo)) {
	t.Helper()
	r, err := repo.Open(context.Background(), cfg, id, testKey)
	if err != nil {
		t.Fatal(err)
	}
	f(r)
	if err := r.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func openToCheck(t *testing.T, cfg repo.Config, id string) *repo.Repo {
	t.Helper()
	cfg.ReadOnly, cfg.StateDir = true, t.TempDir()
	return openRepo(t, cfg, id)
}

func check(t *testing.T, r *repo.Repo, full bool) repo.CheckResult {
	t.Helper()
	res, err := r.Check(context.Background(), full)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	return res
}

// packs lists the files in the target that hold file data ("p") or folders and
// the list of backups ("q").
func packs(t *testing.T, cfg repo.Config, prefix string) []string {
	t.Helper()
	var list []string
	err := filepath.WalkDir(cfg.Path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if rel, _ := filepath.Rel(cfg.Path, p); strings.HasPrefix(rel, prefix) {
			list = append(list, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func rewrite(t *testing.T, path string, change func([]byte) []byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err == nil {
		err = os.Chmod(path, 0o600)
	}
	if err == nil {
		err = os.WriteFile(path, change(data), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func flip(data []byte) []byte {
	for i := 0; i < len(data); i += 16 { // even an encrypted single byte is longer than that
		data[i] ^= 0xff
	}
	return data
}

func paths(d repo.DamagedBackup) []string {
	var list []string
	for _, p := range d.Problems {
		list = append(list, p.Path)
	}
	return list
}

func TestCheckHealthyRepository(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	src := sourceTree(t)
	write(t, filepath.Join(src, "huge.bin"), random(t, 25<<20)) // needs an index of its own
	var made []string
	closed(t, cfg, id, func(r *repo.Repo) {
		made = append(made, backup(t, r, src).ID)
		write(t, filepath.Join(src, "docs", "new.txt"), []byte("new"))
		made = append(made, backup(t, r, src).ID)
	})
	before := readTree(t, cfg.Path)

	state := t.TempDir()
	cfg.ReadOnly, cfg.StateDir = true, state
	r := openRepo(t, cfg, id)
	for _, full := range []bool{false, true} {
		res := check(t, r, full)
		var ids []string
		for _, b := range res.Backups {
			ids = append(ids, b.ID)
		}
		if !slices.Equal(ids, made) || len(res.Damaged) != 0 {
			t.Errorf("full %v: checked %v and found %+v, want %v and no damage", full, ids, res.Damaged, made)
		}
	}
	if !maps.Equal(before, readTree(t, cfg.Path)) {
		t.Error("the check changed the repository")
	}
	for p := range readTree(t, state) {
		if p != "." && p != id+".config" {
			t.Errorf("%s was left in the state folder", p)
		}
	}
}

// A cache would answer for folders the target has lost.
func TestCheckNeedsAReadOnlyRepository(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	if _, err := openRepo(t, cfg, id).Check(context.Background(), false); err == nil {
		t.Error("a repository with a cache was checked")
	}
}

func TestCheckFindsDamagedFiles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		damage func(*testing.T, string)
		quick  bool // whether a quick check finds it too
		says   string
	}{
		{"missing", func(t *testing.T, p string) {
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
		}, true, "missing"},
		{"cut short", func(t *testing.T, p string) {
			rewrite(t, p, func(b []byte) []byte { return b[:8] })
		}, true, "cut short"},
		{"empty", func(t *testing.T, p string) {
			rewrite(t, p, func(b []byte) []byte { return nil })
		}, true, "cut short"},
		{"changed", func(t *testing.T, p string) { rewrite(t, p, flip) }, false, "damaged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg, id := createRepo(t)
			src := t.TempDir()
			write(t, filepath.Join(src, "same.txt"), []byte("same"))
			var bad, good repo.Backup
			var old []string
			closed(t, cfg, id, func(r *repo.Repo) {
				write(t, filepath.Join(src, "a", "b", "old.bin"), random(t, 9<<20))
				write(t, filepath.Join(src, "a", "old.txt"), []byte("old"))
				bad = backup(t, r, src)
			})
			old = packs(t, cfg, "p")
			closed(t, cfg, id, func(r *repo.Repo) {
				if err := os.RemoveAll(filepath.Join(src, "a")); err != nil {
					t.Fatal(err)
				}
				write(t, filepath.Join(src, "same.txt"), []byte("not the same"))
				good = backup(t, r, src)
			})
			for _, p := range old {
				tc.damage(t, p)
			}
			r := openToCheck(t, cfg, id)
			for _, full := range []bool{false, true} {
				start := time.Now()
				res := check(t, r, full)
				// Kopia tries for 11 seconds to read a piece of an empty file, and
				// one file can hold thousands of pieces.
				if took := time.Since(start); took > time.Minute/2 {
					t.Errorf("full %v: took %v", full, took)
				}
				if len(res.Backups) != 2 {
					t.Errorf("checked %+v, want two backups", res.Backups)
				}
				if !full && !tc.quick {
					if len(res.Damaged) != 0 {
						t.Errorf("a quick check found %+v", res.Damaged)
					}
					continue
				}
				if len(res.Damaged) != 1 {
					t.Fatalf("full %v: found %+v, want damage in %s but not in %s", full, res.Damaged, bad.ID, good.ID)
				}
				d := res.Damaged[0]
				want := []string{"a/b/old.bin", "a/old.txt", "same.txt"}
				if d.ID != bad.ID || d.Source != bad.Source || !d.Start.Equal(bad.Start) || d.ProblemCount != 3 || !slices.Equal(paths(d), want) {
					t.Errorf("full %v: got %+v, want %v in %+v", full, d, want, bad)
				}
				for _, p := range d.Problems {
					if !strings.Contains(p.Message, tc.says) {
						t.Errorf("full %v: %s: %q doesn't say %q", full, p.Path, p.Message, tc.says)
					}
				}
			}
		})
	}
}

// A new backup trusts the list of what is stored, and doesn't store again what
// the target has lost. So it succeeds, and can't be restored either.
func TestCheckFindsNewBackupsOfLostData(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	src := t.TempDir()
	write(t, filepath.Join(src, "lost.txt"), []byte("lost"))
	var made []string
	add := func(r *repo.Repo) {
		b := backup(t, r, src)
		if b.ProblemCount != 0 {
			t.Errorf("the backup noticed by itself: %+v", b.Problems)
		}
		made = append(made, b.ID)
	}
	closed(t, cfg, id, add)
	for _, p := range packs(t, cfg, "p") {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	closed(t, cfg, id, add)
	cfg.StateDir = t.TempDir() // no cache, and no memory of the first backup
	closed(t, cfg, id, add)

	res := check(t, openToCheck(t, cfg, id), false)
	var found []string
	for _, d := range res.Damaged {
		found = append(found, d.ID)
		if !slices.Equal(paths(d), []string{"lost.txt"}) {
			t.Errorf("found %+v, want lost.txt", d)
		}
	}
	if !slices.Equal(found, made) {
		t.Errorf("found damage in %v, want it in all of %v", found, made)
	}
}

// What is left of a shortened file can still be restored, so only the files that
// lost something count. Reading all of it is the proof.
func TestCheckKnowsWhatACutLeft(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	src := t.TempDir()
	for i := range 8 {
		write(t, filepath.Join(src, fmt.Sprint(i)), random(t, 100_000))
	}
	closed(t, cfg, id, func(r *repo.Repo) { backup(t, r, src) })
	for _, p := range packs(t, cfg, "p") {
		rewrite(t, p, func(b []byte) []byte { return b[:len(b)/2] })
	}
	r := openToCheck(t, cfg, id)
	quick, full := check(t, r, false), check(t, r, true)
	if len(quick.Damaged) != 1 || len(full.Damaged) != 1 {
		t.Fatalf("found %+v, and by reading everything %+v", quick.Damaged, full.Damaged)
	}
	if got, want := paths(quick.Damaged[0]), paths(full.Damaged[0]); !slices.Equal(got, want) || len(want) == 8 {
		t.Errorf("found %v, but %v can't be read", got, want)
	}
}

// Only the first few files are listed, but all of them count, in each backup
// that has them.
func TestCheckCountsWhatItDoesNotList(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	src := t.TempDir()
	for i := range 30 {
		write(t, filepath.Join(src, fmt.Sprint(i%3), fmt.Sprintf("%02d", i)), random(t, 100))
	}
	closed(t, cfg, id, func(r *repo.Repo) {
		backup(t, r, src)
		write(t, filepath.Join(src, "1", "none"), nil)
		backup(t, r, src)
	})
	for _, p := range packs(t, cfg, "p") {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	res := check(t, openToCheck(t, cfg, id), false)
	if len(res.Damaged) != 2 {
		t.Fatalf("got %+v, want two damaged backups", res.Damaged)
	}
	for _, d := range res.Damaged {
		if d.ProblemCount < 30 || len(d.Problems) != 10 || !strings.HasPrefix(d.Problems[0].Path, "0/") {
			t.Errorf("got %d problems and listed %v, want 30 and the first 10", d.ProblemCount, paths(d))
		}
	}
}

// folderObject finds where a folder of a backup is stored.
func folderObject(t *testing.T, cfg repo.Config, id, backupID, name string) (file string, offset, length int) {
	t.Helper()
	ctx := context.Background()
	rep := openKopia(t, cfg, id)
	man, err := snapshot.LoadSnapshot(ctx, rep, manifest.ID(backupID))
	if err != nil {
		t.Fatal(err)
	}
	root, err := snapshotfs.SnapshotRoot(rep, man)
	if err != nil {
		t.Fatal(err)
	}
	e, err := snapshotfs.GetNestedEntry(ctx, root, strings.Split(name, "/"))
	if err != nil {
		t.Fatal(err)
	}
	cid, _, _ := e.(object.HasObjectID).ObjectID().ContentID()
	info, err := rep.ContentInfo(ctx, cid)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range packs(t, cfg, "q") {
		rel, _ := filepath.Rel(cfg.Path, p)
		if strings.HasPrefix(strings.ReplaceAll(filepath.ToSlash(rel), "/", ""), string(info.PackBlobID)) {
			return p, int(info.PackOffset), int(info.PackedLength)
		}
	}
	t.Fatalf("no file for %s", info.PackBlobID)
	return "", 0, 0
}

// A folder that can't be read takes everything in it along. Even a quick check
// reads every folder.
func TestCheckFindsADamagedFolder(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	src := sourceTree(t)
	var b repo.Backup
	closed(t, cfg, id, func(r *repo.Repo) { b = backup(t, r, src) })
	file, offset, length := folderObject(t, cfg, id, b.ID, "docs")
	rewrite(t, file, func(data []byte) []byte {
		data[offset+length/2] ^= 0xff
		return data
	})
	r := openToCheck(t, cfg, id)
	for _, full := range []bool{false, true} {
		res := check(t, r, full)
		if len(res.Damaged) != 1 {
			t.Fatalf("full %v: got %+v, want one damaged backup", full, res.Damaged)
		}
		// The folder and the two files in it.
		d := res.Damaged[0]
		if d.ProblemCount != 3 || !slices.Equal(paths(d), []string{"docs"}) || !strings.Contains(d.Problems[0].Message, "2 files") {
			t.Errorf("full %v: got %+v, want the folder docs and its 2 files", full, d)
		}
	}
}

// Kopia tries for 11 seconds to read a folder from an empty file. A big
// repository has files with thousands of folders and nothing else.
func TestCheckDoesNotWaitForAnEmptyFile(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	closed(t, cfg, id, func(r *repo.Repo) { backup(t, r, sourceTree(t)) })
	before := packs(t, cfg, "q")
	kopiaWrite(t, openKopia(t, cfg, id), func(ctx context.Context, w kopia.DirectRepositoryWriter) error {
		var folders []content.ID
		err := w.ContentReader().IterateContents(ctx, content.IterateOptions{Range: index.PrefixRange("k")}, func(i content.Info) error {
			folders = append(folders, i.ContentID)
			return nil
		})
		for _, f := range folders {
			err = errors.Join(err, w.ContentManager().RewriteContent(ctx, f))
		}
		return err
	})
	emptied := 0
	for _, p := range packs(t, cfg, "q") {
		if !slices.Contains(before, p) {
			rewrite(t, p, func([]byte) []byte { return nil })
			emptied++
		}
	}
	if emptied != 1 {
		t.Fatalf("emptied %d files, want the one with the folders", emptied)
	}
	r := openToCheck(t, cfg, id)
	for _, full := range []bool{false, true} {
		start := time.Now()
		res := check(t, r, full)
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("full %v: took %v", full, took)
		}
		if len(res.Damaged) != 1 || !slices.Equal(paths(res.Damaged[0]), []string{"."}) || !strings.Contains(res.Damaged[0].Problems[0].Message, "cut short") {
			t.Errorf("full %v: got %+v, want the whole backup cut short", full, res.Damaged)
		}
	}
}

// The list of backups is in there too. Without it there is no telling what is
// damaged, which must not look like good news.
func TestCheckWithoutTheListOfBackupsFails(t *testing.T) {
	t.Parallel()
	for name, damage := range map[string]func([]byte) []byte{
		"missing":   nil,
		"cut short": func(b []byte) []byte { return b[:10] },
		"changed":   flip,
	} {
		t.Run(name, func(t *testing.T) {
			cfg, id := createRepo(t)
			closed(t, cfg, id, func(r *repo.Repo) { backup(t, r, sourceTree(t)) })
			for _, p := range packs(t, cfg, "q") {
				if damage != nil {
					rewrite(t, p, damage)
				} else if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
			}
			cfg.ReadOnly, cfg.StateDir = true, t.TempDir()
			r, err := repo.Open(context.Background(), cfg, id, testKey)
			if err != nil {
				return // that's a failure as well
			}
			defer r.Close(context.Background()) //nolint:errcheck // not what is tested
			if res, err := r.Check(context.Background(), false); err == nil {
				t.Errorf("got %+v and no error", res)
			}
		})
	}
}

// onListing calls f each time a check starts to list the target.
type onListing func()

func (f onListing) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("Listing blobs")) {
		f()
	}
	return len(p), nil
}

// Maintenance moves data while a check runs, and a share may hiccup. Damage has
// to be there twice.
func TestCheckLooksTwiceBeforeItReportsDamage(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	closed(t, cfg, id, func(r *repo.Repo) { backup(t, r, sourceTree(t)) })
	r := openToCheck(t, cfg, id)
	for _, full := range []bool{false, true} {
		listed, looks := 0, 2
		if full {
			looks = 4 // it also lists what there is before it reads
		}
		aside := filepath.Join(t.TempDir(), "pack")
		pack := packs(t, cfg, "p")[0]
		if err := os.Rename(pack, aside); err != nil {
			t.Fatal(err)
		}
		ctx := logging.WithLogger(context.Background(), logging.ToWriter(onListing(func() {
			if listed++; listed == looks/2+1 { // the second time round
				if err := os.Rename(aside, pack); err != nil {
					t.Error(err)
				}
			}
		})))
		res, err := r.Check(ctx, full)
		if err != nil || len(res.Damaged) != 0 || listed != looks {
			t.Errorf("full %v: got %+v, %v after looking %d times, want no damage after %d", full, res.Damaged, err, listed, looks)
		}
	}
}

func TestCheckAfterDataWasMoved(t *testing.T) {
	t.Parallel()
	cfg, id, _, kept := prunedRepo(t)
	closed(t, cfg, id, func(r *repo.Repo) {
		if err := r.Maintain(context.Background()); err != nil { // decides who may do the rest
			t.Fatal(err)
		}
	})
	r := openToCheck(t, cfg, id) // before the packs it knows are deleted
	reclaim(t, cfg, id)
	for _, full := range []bool{false, true} {
		res := check(t, r, full)
		if len(res.Backups) != 1 || res.Backups[0].ID != kept.ID || len(res.Damaged) != 0 {
			t.Errorf("full %v: got %+v, want only %s and no damage", full, res, kept.ID)
		}
	}
}

func TestCheckDuringABackup(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	src := sourceTree(t)
	w := openRepo(t, cfg, id)
	backup(t, w, src)
	r := openToCheck(t, cfg, id)
	for i := range 4 {
		write(t, filepath.Join(src, "more", fmt.Sprint(i)), random(t, 25<<20))
	}
	done := make(chan error, 1)
	go func() {
		_, err := w.Backup(context.Background(), src, repo.BackupOptions{})
		done <- err
	}()
	for running := true; running; {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("the backup failed: %v", err)
			}
			running = false
		default:
		}
		if res := check(t, r, !running); len(res.Damaged) != 0 {
			t.Fatalf("got %+v", res.Damaged)
		}
	}
	if res := check(t, r, true); len(res.Backups) != 2 {
		t.Errorf("checked %+v, want both backups", res.Backups)
	}
}

// A check that is stopped has found nothing out, whenever that happens.
func TestCancelledCheckIsNotAResult(t *testing.T) {
	t.Parallel()
	cfg, id := createRepo(t)
	closed(t, cfg, id, func(r *repo.Repo) { backup(t, r, sourceTree(t)) })
	r := openToCheck(t, cfg, id)
	cancelled := 0
	for i := range 40 {
		ctx, cancel := context.WithCancel(context.Background())
		if i == 0 {
			cancel()
		}
		time.AfterFunc(time.Duration(i)*time.Millisecond, cancel)
		res, err := r.Check(ctx, i%2 == 0)
		cancel()
		if err != nil {
			cancelled++
			if !errors.Is(err, context.Canceled) {
				t.Errorf("after %d ms: %v, want it to say it was cancelled", i, err)
			}
		}
		if len(res.Damaged) != 0 {
			t.Errorf("after %d ms: found %+v", i, res.Damaged)
		}
	}
	if cancelled == 0 {
		t.Error("no check was cancelled")
	}
}

func TestS3Check(t *testing.T) {
	t.Parallel()
	s := s3ForTest(t)
	cfg, id := s.createRepo(t)
	src := sourceTree(t)
	closed(t, cfg, id, func(r *repo.Repo) { backup(t, r, src) })
	r := openToCheck(t, cfg, id)
	for _, full := range []bool{false, true} {
		if res := check(t, r, full); len(res.Backups) != 1 || len(res.Damaged) != 0 {
			t.Errorf("full %v: got %+v, want one good backup", full, res)
		}
	}
	bucket := cfg.S3.Bucket
	for _, damage := range []string{"changed", "cut short", "missing"} {
		for key := range s.objects(t, bucket) {
			if !strings.HasPrefix(strings.TrimPrefix(key, cfg.S3.Prefix+"/"), "p") {
				continue
			}
			switch data := s.get(t, bucket, key); damage {
			case "changed":
				s.put(t, bucket, key, flip(data))
			case "cut short":
				s.put(t, bucket, key, data[:len(data)/2])
			case "missing":
				if err := s.client.RemoveObject(context.Background(), bucket, key, minio.RemoveObjectOptions{}); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, full := range []bool{false, true} {
			want := full || damage != "changed"
			res := check(t, r, full)
			if found := len(res.Damaged) == 1 && slices.Contains(paths(res.Damaged[0]), "big.bin"); found != want {
				t.Errorf("%s, full %v: got %+v, want it found: %v", damage, full, res.Damaged, want)
			}
		}
	}
}

// Without the right to read a file, or if a storage server refuses, nobody knows
// whether the data is good. Calling it damage would have people give up a good
// repository.
func TestCheckTellsUnreadableFromDamaged(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("this user can read every file")
	}
	cfg, id := createRepo(t)
	src := t.TempDir()
	write(t, filepath.Join(src, "f.txt"), []byte("hello"))
	closed(t, cfg, id, func(r *repo.Repo) { backup(t, r, src) })
	pack := packs(t, cfg, "p")[0]
	if err := os.Chmod(pack, 0); err != nil {
		t.Fatal(err)
	}
	r := openToCheck(t, cfg, id)
	res := check(t, r, true)
	if len(res.Damaged) != 1 || res.Damaged[0].ProblemCount != 1 || res.Damaged[0].UnreadCount != 1 {
		t.Fatalf("found %+v, want one file that can't be read", res.Damaged)
	}
	if m := res.Damaged[0].Problems[0].Message; !strings.Contains(m, "permission denied") || strings.Contains(m, "damaged") || strings.Contains(m, "missing") {
		t.Errorf("it says %q", m)
	}

	if err := os.Chmod(pack, 0o600); err != nil {
		t.Fatal(err)
	}
	rewrite(t, pack, flip)
	if res := check(t, r, true); len(res.Damaged) != 1 || res.Damaged[0].UnreadCount != 0 {
		t.Errorf("found %+v, want one damaged file", res.Damaged)
	}
}
