// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	kfs "github.com/kopia/kopia/fs"
	kopia "github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/repo/content"
	"github.com/kopia/kopia/repo/object"
	"github.com/kopia/kopia/snapshot"

	"github.com/j-stuff/kauri/internal/repo"
)

// lost is the contents of a file or folder that is no longer in the repository.
const lost = "\x00lost"

// half is the contents of a file that is lost after the first few bytes.
const half = "\x00half"

// madeUp is a file in a backup that Kauri itself wouldn't make here. A link has
// its target as data. A folder has only its entries.
type madeUp struct {
	name, data string
	link       bool
	entries    []madeUp
	uid        uint32
	mode       fs.FileMode // instead of 0o644, or 0o755 for a folder
}

// backupOf stores a folder with entries in a new repository, and returns the
// open repository and the backup's ID.
func backupOf(t *testing.T, entries ...madeUp) (*repo.Repo, string) {
	t.Helper()
	cfg, id := createRepo(t)
	// Any other object ID will do for contents that are lost.
	missing, err := object.ParseID("ffffffffffffffffffffffffffffffff")
	if err != nil {
		t.Fatal(err)
	}
	mtime := kfs.UTCTimestampFromTime(time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC))
	var backupID string
	openRepo(t, cfg, id) // writes the connection file
	kopiaWrite(t, openKopia(t, cfg, id), func(ctx context.Context, w kopia.DirectRepositoryWriter) error {
		var store func(prefix, data string) object.ID
		store = func(prefix, data string) object.ID {
			if data == lost {
				return missing
			}
			if data == half {
				// Kopia's list of the pieces of a large file.
				list := store("x", fmt.Sprintf(`{"stream":"kopia:indirect","entries":[{"l":5,"o":%q},{"s":5,"l":5,"o":%q}]}`,
					store("", "first"), missing))
				oid, err := object.ParseID("I" + list.String())
				if err != nil {
					t.Fatal(err)
				}
				return oid
			}
			ow := w.NewObjectWriter(ctx, object.WriterOptions{Prefix: content.IDPrefix(prefix)})
			defer ow.Close() //nolint:errcheck // Result reports what matters
			if _, err := ow.Write([]byte(data)); err != nil {
				t.Fatal(err)
			}
			oid, err := ow.Result()
			if err != nil {
				t.Fatal(err)
			}
			return oid
		}
		var folder func(name, data string, entries []madeUp) *snapshot.DirEntry
		folder = func(name, data string, entries []madeUp) *snapshot.DirEntry {
			list := snapshot.DirManifest{StreamType: "kopia:directory", Summary: &kfs.DirectorySummary{}}
			for _, e := range entries {
				de := &snapshot.DirEntry{Name: e.name, Permissions: 0o644, ModTime: mtime, UserID: uint32(os.Getuid()), GroupID: uint32(os.Getgid())}
				if e.uid != 0 {
					de.UserID = e.uid
				}
				if e.mode != 0 {
					de.Permissions = snapshot.Permissions(e.mode)
				}
				switch {
				case e.entries != nil:
					uid := de.UserID
					de = folder(e.name, e.data, e.entries)
					de.UserID = uid
					if e.mode != 0 {
						de.Permissions = snapshot.Permissions(e.mode)
					}
				case e.link:
					de.Type, de.ObjectID = snapshot.EntryTypeSymlink, store("", e.data)
				default:
					de.Type, de.ObjectID, de.FileSize = snapshot.EntryTypeFile, store("", e.data), int64(len(e.data))
				}
				list.Entries = append(list.Entries, de)
			}
			text, err := json.Marshal(list)
			if err != nil {
				t.Fatal(err)
			}
			if data != lost {
				data = string(text)
			}
			return &snapshot.DirEntry{Name: name, Type: snapshot.EntryTypeDirectory, Permissions: 0o755, ModTime: mtime,
				UserID: uint32(os.Getuid()), GroupID: uint32(os.Getgid()), ObjectID: store("k", data)}
		}
		mid, err := snapshot.SaveSnapshot(ctx, w, &snapshot.Manifest{
			Source:    snapshot.SourceInfo{Host: "h", UserName: "kauri", Path: "/made-up"},
			StartTime: mtime, EndTime: mtime, RootEntry: folder("made-up", "", entries),
		})
		backupID = string(mid)
		return err
	})
	return openRepo(t, cfg, id), backupID
}

func file(name, data string) madeUp { return madeUp{name: name, data: data} }

func dir(name string, entries ...madeUp) madeUp { return madeUp{name: name, entries: entries} }

// assertNotRestored checks which paths err says are missing from the restore.
func assertNotRestored(t *testing.T, err error, want ...string) {
	t.Helper()
	var missing *repo.NotRestored
	if len(want) == 0 && err == nil {
		return
	}
	if !errors.As(err, &missing) {
		t.Errorf("Restore: %v, want *NotRestored", err)
		return
	}
	var got []string
	for _, p := range missing.Problems {
		got = append(got, p.Path)
		if !strings.Contains(err.Error(), p.Path) || p.Message == "" {
			t.Errorf("the error leaves out %+v:\n%v", p, err)
		}
	}
	if !slices.Equal(got, want) || missing.Count != len(want) {
		t.Errorf("not restored: %d, %q, want %q", missing.Count, got, want)
	}
}

func assertFile(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Errorf("%s = %.40q, %v; want %.40q", path, got, err, want)
	}
}

// eachWay runs f for a restore into an empty folder, and into one with a file.
func eachWay(t *testing.T, f func(t *testing.T, dest string)) {
	t.Helper()
	t.Run("empty", func(t *testing.T) { f(t, t.TempDir()) })
	t.Run("not empty", func(t *testing.T) {
		dest := t.TempDir()
		write(t, filepath.Join(dest, "mine"), []byte("mine"))
		f(t, dest)
		assertFile(t, filepath.Join(dest, "mine"), "mine")
	})
}

var overwrite = repo.RestoreOptions{Overwrite: true}

func TestRestoreGoesOnAfterAFileThatCannotBeRead(t *testing.T) {
	t.Parallel()
	r, id := backupOf(t,
		file("a.txt", "a"),
		file("lost.txt", lost),
		madeUp{name: "lost folder", data: lost, entries: []madeUp{}},
		dir("z", file("deep.txt", "deep"), file("lost too.txt", lost)),
	)
	eachWay(t, func(t *testing.T, dest string) {
		err := r.Restore(context.Background(), id, dest, overwrite)
		assertNotRestored(t, err, "lost folder", "lost.txt", "z/lost too.txt")
		assertFile(t, filepath.Join(dest, "a.txt"), "a")
		assertFile(t, filepath.Join(dest, "z", "deep.txt"), "deep")
		for _, p := range []string{"lost.txt", "z/lost too.txt"} {
			if _, err := os.Lstat(filepath.Join(dest, p)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s: %v, want nothing there", p, err)
			}
		}
	})
}

// A file that was there first isn't the restore's to clean up.
func TestRestoreLeavesNoHalfFiles(t *testing.T) {
	t.Parallel()
	r, id := backupOf(t, file("mine", half), file("new", half))
	eachWay(t, func(t *testing.T, dest string) {
		before := len(readTree(t, dest))
		assertNotRestored(t, r.Restore(context.Background(), id, dest, overwrite), "mine", "new")
		if after := readTree(t, dest); len(after) != before {
			t.Errorf("half a file was left behind: %v", after)
		}
	})
}

// When every file has to be stored on the disk before the next one is written,
// many small files take many times as long. Only a file that replaces another one
// needs it.
func TestRestoreOnlyWaitsForTheDiskWhereFilesExist(t *testing.T) {
	r, id := backupOf(t, file("a", "a"), dir("sub", file("b", "b")))
	var waits atomic.Int32
	defer func(old func(*os.File) error) { *repo.SyncFile = old }(*repo.SyncFile)
	*repo.SyncFile = func(*os.File) error { waits.Add(1); return nil }
	eachWay(t, func(t *testing.T, dest string) {
		list, err := os.ReadDir(dest)
		if err != nil {
			t.Fatal(err)
		}
		waits.Store(0)
		assertNotRestored(t, r.Restore(context.Background(), id, dest, overwrite))
		if want := int32(2 * len(list)); waits.Load() != want {
			t.Errorf("waited for the disk %d times, want %d", waits.Load(), want)
		}
	})
}

// Many disks don't tell a.txt and A.txt apart. Two files must never end up as
// one with contents from both, and nobody should have to notice that one of
// them is gone.
func TestRestoreReportsNamesThatAreTheSameOnThisDisk(t *testing.T) {
	t.Parallel()
	pairs := [][2]string{{"a.txt", "A.txt"}, {"caf\u00e9", "cafe\u0301"}, {"twice", "twice"}, {"other", "names"}}
	contents := map[string]bool{}
	var entries []madeUp
	for i, p := range pairs {
		for j, name := range p {
			data := strings.Repeat(fmt.Sprintf("%d%d", i, j), 100_000*(j+1))
			contents[data] = true
			entries = append(entries, file(name, data))
		}
	}
	entries = append(entries, dir("folder", file("1", "1")), dir("FOLDER", file("2", "2")))
	if runtime.GOOS != "windows" { // where links need special rights
		entries = append(entries, madeUp{name: "link", data: "other", link: true}, file("LINK", "through the link"))
	}
	r, id := backupOf(t, entries...)

	eachWay(t, func(t *testing.T, dest string) {
		same := func(a, b string) bool {
			dir := t.TempDir()
			write(t, filepath.Join(dir, a), nil)
			_, err := os.Lstat(filepath.Join(dir, b))
			return err == nil
		}
		err := r.Restore(context.Background(), id, dest, overwrite)
		want := 0
		for _, p := range pairs {
			for _, name := range p {
				got, err := os.ReadFile(filepath.Join(dest, name))
				if err != nil || !contents[string(got)] {
					t.Errorf("%q has contents of more than one file: %d bytes, %v", name, len(got), err)
				}
			}
			if same(p[0], p[1]) {
				want++
			}
		}
		if same("folder", "FOLDER") {
			want++
			if list, err := os.ReadDir(filepath.Join(dest, "folder")); err != nil || len(list) != 1 {
				t.Errorf("two folders were mixed: %v, %v", list, err)
			}
		}
		if runtime.GOOS != "windows" && same("link", "LINK") {
			want++
		}
		var missing *repo.NotRestored
		if !errors.As(err, &missing) || missing.Count != want {
			t.Errorf("Restore: %v\nwant %d not restored", err, want)
		}
	})
}

// Someone who can write to the folder could make a restore by root write
// anywhere.
func TestRestoreDoesNotFollowLinksInTheFolder(t *testing.T) {
	t.Parallel()
	r, id := backupOf(t, dir("sub", file("f.txt", "from backup")), dir("file", file("g.txt", "g")), file("z.txt", "z"))
	dest, outside := t.TempDir(), t.TempDir()
	write(t, filepath.Join(outside, "f.txt"), []byte("mine"))
	write(t, filepath.Join(dest, "file"), []byte("not a folder"))
	if err := os.Symlink(outside, filepath.Join(dest, "sub")); err != nil {
		t.Fatal(err)
	}
	assertNotRestored(t, r.Restore(context.Background(), id, dest, overwrite), "file", "sub")
	assertFile(t, filepath.Join(outside, "f.txt"), "mine")
	assertFile(t, filepath.Join(dest, "file"), "not a folder")
	assertFile(t, filepath.Join(dest, "z.txt"), "z")

	// The folder itself may be a link: that's what they asked for.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	assertNotRestored(t, r.Restore(context.Background(), id, link, repo.RestoreOptions{}))
	assertFile(t, filepath.Join(link, "sub", "f.txt"), "from backup")
}

// A restore into someone's folder can take hours, and they can change it meanwhile.
func TestRestoreDoesNotFollowLinksPutThereMeanwhile(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("an open folder can't be renamed on Windows")
	}
	var files []madeUp
	for i := range 300 {
		files = append(files, dir(fmt.Sprintf("sub%d", i), file("f", "f")))
	}
	r, id := backupOf(t, dir("theirs", files...))
	dest, outside := t.TempDir(), t.TempDir()
	stop, stopped := make(chan struct{}), make(chan int)
	go func() {
		swaps := 0
		theirs, aside := filepath.Join(dest, "theirs"), filepath.Join(dest, "aside")
		for {
			select {
			case <-stop:
				stopped <- swaps
				return
			default:
			}
			if os.Rename(theirs, aside) == nil {
				if os.Symlink(outside, theirs) == nil {
					swaps++
					time.Sleep(time.Millisecond)
					os.Remove(theirs) //nolint:errcheck // the next round tells
				}
				os.Rename(aside, theirs) //nolint:errcheck // the next round tells
			}
		}
	}()
	err := r.Restore(context.Background(), id, dest, overwrite)
	close(stop)
	if swaps := <-stopped; swaps == 0 {
		t.Errorf("the folder was never swapped during the restore: %v", err)
	}
	if list, err := os.ReadDir(outside); err != nil || len(list) != 0 {
		t.Errorf("the restore wrote %d folders outside its own: %v", len(list), err)
	}
}

// Files from a backup must not end up in place of a repository's own.
func TestRestoreKeepsOutOfTheRepository(t *testing.T) {
	t.Parallel()
	r, id := backupOf(t, dir("001", file("kopia.repository.f", "bad")), file("a", "a"))
	target := r.Path()
	dest := filepath.Dir(target)
	if filepath.Base(target) != "001" {
		t.Fatalf("this test needs a repository in a folder named 001, not %s", target)
	}
	before, err := os.ReadFile(filepath.Join(target, "kopia.repository.f"))
	if err != nil {
		t.Fatal(err)
	}
	assertNotRestored(t, r.Restore(context.Background(), id, dest, overwrite), "001")
	assertFile(t, filepath.Join(target, "kopia.repository.f"), string(before))
	assertFile(t, filepath.Join(dest, "a"), "a")
}

// A name from another system must not lead out of the folder.
func TestRestoreReportsNamesThisSystemCannotUse(t *testing.T) {
	t.Parallel()
	names := []string{"..", ".", "../up.txt", "in/side.txt"}
	if runtime.GOOS == "windows" {
		names = append(names, `a\b.txt`, "a:b.txt", "NUL", "what?", "dot.")
	}
	entries := []madeUp{file("fine.txt", "fine"), dir("..", file("up.txt", "up"))}
	for _, n := range names {
		entries = append(entries, file(n, "bad"))
	}
	r, id := backupOf(t, dir("sub", entries...))
	parent := t.TempDir()
	dest := filepath.Join(parent, "dest")
	err := r.Restore(context.Background(), id, dest, repo.RestoreOptions{})
	var missing *repo.NotRestored
	if !errors.As(err, &missing) || missing.Count != len(names)+1 {
		t.Errorf("Restore: %v\nwant %d not restored", err, len(names)+1)
	}
	var got []string
	for p := range readTree(t, parent) {
		got = append(got, filepath.ToSlash(p))
	}
	slices.Sort(got)
	if want := []string{".", "dest", "dest/sub", "dest/sub/fine.txt"}; !slices.Equal(got, want) {
		t.Errorf("restored %q, want %q", got, want)
	}
}

// A USB stick often can't hold owners and permissions. The files matter more.
func TestRestoreKeepsFilesWhoseOwnerCannotBeSet(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a system and a user that can't give files away")
	}
	defer func(old bool) { *repo.RestoreOwners = old }(*repo.RestoreOwners)
	*repo.RestoreOwners = true
	r, id := backupOf(t, madeUp{name: "theirs.txt", data: "theirs", uid: 12345, mode: 0o755 | fs.ModeSetuid},
		madeUp{name: "folder", uid: 12345, entries: []madeUp{file("in.txt", "in")}},
		madeUp{name: "link", data: "in.txt", link: true, uid: 12345})
	eachWay(t, func(t *testing.T, dest string) {
		err := r.Restore(context.Background(), id, dest, overwrite)
		var lost *repo.NotRestored
		if !errors.As(err, &lost) || lost.Count != 0 || lost.Details != 3 || !strings.Contains(err.Error(), "owner") {
			t.Errorf("Restore: %v, want 3 without details", err)
		}
		assertFile(t, filepath.Join(dest, "theirs.txt"), "theirs")
		assertFile(t, filepath.Join(dest, "folder", "in.txt"), "in")
		if got, err := os.Readlink(filepath.Join(dest, "link")); got != "in.txt" {
			t.Errorf("link = %q, %v", got, err)
		}
		if st, err := os.Stat(filepath.Join(dest, "theirs.txt")); err != nil || st.Mode() != 0o755 {
			t.Errorf("theirs.txt: %v, %v; want 0755 without the right to run as whoever restored it", st, err)
		}
		// What can be set still is.
		want := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
		for _, p := range []string{"theirs.txt", "folder"} {
			if st, err := os.Stat(filepath.Join(dest, p)); err != nil || !st.ModTime().Equal(want) {
				t.Errorf("%s: %v, %v; want the time from the backup", p, st, err)
			}
		}
	})
}

// withoutLinks returns the real path of a folder. On macOS, temporary folders are
// behind a link.
func withoutLinks(t *testing.T, folder string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

// Someone can make a backup with a program that belongs to root, and ask an
// administrator to restore it to their own folder.
func TestRestoreForSomeoneElseGivesNoRights(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no setuid")
	}
	const both = fs.ModeSetuid | fs.ModeSetgid
	r, id := backupOf(t, madeUp{name: "tool", data: "#!", mode: 0o755 | both}, file("a", "a"),
		madeUp{name: "folder", mode: 0o770 | fs.ModeSetgid, entries: []madeUp{{name: "tool", data: "#!", mode: 0o711 | fs.ModeSetuid}}})
	eachWay(t, func(t *testing.T, dest string) {
		err := r.Restore(context.Background(), id, withoutLinks(t, dest), repo.RestoreOptions{Overwrite: true, ForSomeoneElse: true})
		var lost *repo.NotRestored
		if !errors.As(err, &lost) || lost.Count != 0 || lost.Details != 3 || !strings.Contains(err.Error(), "setuid") {
			t.Errorf("Restore: %v, want 3 without setuid or setgid", err)
		}
		for name, want := range map[string]fs.FileMode{"tool": 0o755, "a": 0o644, "folder": 0o770 | fs.ModeDir, "folder/tool": 0o711} {
			if st, err := os.Stat(filepath.Join(dest, name)); err != nil || st.Mode() != want {
				t.Errorf("%s: %v, %v; want %v", name, st, err, want)
			}
		}
	})

	// An administrator who restores a system gets it back as it was.
	r, id = backupOf(t, madeUp{name: "tool", data: "#!", mode: 0o755 | fs.ModeSetuid})
	dest := t.TempDir()
	if err := r.Restore(context.Background(), id, dest, repo.RestoreOptions{}); err != nil {
		t.Error(err)
	}
	if st, err := os.Stat(filepath.Join(dest, "tool")); err != nil || st.Mode() != 0o755|fs.ModeSetuid {
		t.Errorf("%v, %v; want setuid", st, err)
	}
}

// Whoever asked can change their folder after an administrator approved it.
func TestRestoreForSomeoneElseDoesNotFollowLinksToTheFolder(t *testing.T) {
	t.Parallel()
	r, id := backupOf(t, file("f.txt", "from backup"))
	base := withoutLinks(t, t.TempDir())
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(outside, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for link, to := range map[string]string{"absolute": outside, "relative": "outside"} {
		if err := os.Symlink(to, filepath.Join(base, link)); err != nil {
			t.Fatal(err)
		}
		for _, dest := range []string{link, link + "/sub", link + "/new"} {
			for _, overwrite := range []bool{false, true} {
				err := r.Restore(context.Background(), id, filepath.Join(base, dest), repo.RestoreOptions{Overwrite: overwrite, ForSomeoneElse: true})
				if err == nil || !strings.Contains(err.Error(), filepath.Join(base, link)+" is a link") {
					t.Errorf("restoring to %s: %v, want an error about the link", dest, err)
				}
			}
		}
	}
	list, err := os.ReadDir(outside)
	if err != nil || len(list) != 1 {
		t.Errorf("the restore wrote outside: %v, %v", list, err)
	}
	if list, err := os.ReadDir(filepath.Join(outside, "sub")); err != nil || len(list) != 0 {
		t.Errorf("the restore wrote outside: %v, %v", list, err)
	}

	for _, dest := range []string{"new", "a/new/one", "outside/sub"} {
		dest = filepath.Join(base, dest)
		if err := r.Restore(context.Background(), id, dest, repo.RestoreOptions{ForSomeoneElse: true}); err != nil {
			t.Errorf("restoring to %s: %v", dest, err)
		}
		assertFile(t, filepath.Join(dest, "f.txt"), "from backup")
		if err := r.Restore(context.Background(), id, dest, repo.RestoreOptions{ForSomeoneElse: true}); !errors.Is(err, repo.ErrDestinationNotEmpty) {
			t.Errorf("restoring to %s again: %v", dest, err)
		}
	}
}

// Reading the rest of a large backup only to fail each time helps nobody.
func TestRestoreStopsWhenTheDiskIsFull(t *testing.T) {
	disk := os.Getenv("KAURI_TEST_SMALL_DISK")
	if disk == "" {
		t.Skip("KAURI_TEST_SMALL_DISK is not set to a folder on a disk of 50 to 200 MB")
	}
	src := t.TempDir()
	write(t, filepath.Join(src, "big"), nil)
	if err := os.Truncate(filepath.Join(src, "big"), 250<<20); err != nil {
		t.Fatal(err)
	}
	cfg, id := createRepo(t)
	r := openRepo(t, cfg, id)
	b := backup(t, r, src)
	dest, err := os.MkdirTemp(disk, "restore")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dest) //nolint:errcheck // the disk is thrown away
	err = r.Restore(context.Background(), b.ID, dest, repo.RestoreOptions{})
	if err == nil || errors.As(err, new(*repo.NotRestored)) {
		t.Errorf("Restore: %v, want it to stop at the full disk", err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "big")); err == nil {
		t.Error("half a file was left behind")
	}
}
