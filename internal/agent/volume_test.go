// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/volume"
)

// usb is a disk that can be unplugged and come back somewhere else.
type usb struct {
	t     *testing.T
	drive string // where it's mounted, or "" if it isn't
	parts string // where its files are while it's unplugged
}

func plugIn(t *testing.T, a *Agent) *usb {
	u := &usb{t: t, parts: filepath.Join(t.TempDir(), "unplugged")}
	u.drive = filepath.Join(t.TempDir(), "E")
	if err := os.MkdirAll(filepath.Join(u.drive, "kauri"), 0o700); err != nil {
		t.Fatal(err)
	}
	a.volumes = volumes{
		identify: func(path string) (volume.Place, error) {
			if rel, err := filepath.Rel(u.drive, path); u.drive != "" && err == nil && filepath.IsLocal(rel) {
				return volume.Place{Volume: "usb", Folder: rel}, nil
			}
			return volume.Place{}, nil
		},
		find: func(p volume.Place) (string, error) {
			if u.drive == "" || p.Volume != "usb" {
				return "", volume.ErrOffline
			}
			return filepath.Join(u.drive, p.Folder), nil
		},
		onSystem: func(string) bool { return false },
	}
	return u
}

func (u *usb) move(from, to string) {
	u.t.Helper()
	if err := os.Rename(from, to); err != nil {
		u.t.Fatal(err)
	}
}

func (u *usb) unplug() { u.move(u.drive, u.parts); u.drive = "" }

func (u *usb) plugInAt(drive string) { u.move(u.parts, drive); u.drive = drive }

func usbJob(t *testing.T) (*Agent, *usb) {
	t.Helper()
	a := newAgent(t, t.TempDir())
	u := plugIn(t, a)
	kit, err := a.CreateRepository(context.Background(), "usb", Target{Path: filepath.Join(u.drive, "kauri")}, Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ConfirmRepository("usb", group(keyIn(t, kit.Text), kit.ConfirmGroup)); err != nil {
		t.Fatal(err)
	}
	src := t.TempDir()
	writeFile(t, filepath.Join(src, "f"), "x")
	hourly, err := ParseSchedule("every 6h")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetJob(Job{Name: "j", Repository: "usb", Sources: []string{src}, Schedule: hourly}); err != nil {
		t.Fatal(err)
	}
	return a, u
}

func TestDiskWithAnotherDriveLetter(t *testing.T) {
	t.Parallel()
	a, u := usbJob(t)
	if _, err := a.RunJob(context.Background(), "j"); err != nil {
		t.Fatal(err)
	}
	u.unplug()
	u.plugInAt(filepath.Join(t.TempDir(), "F"))
	if _, err := a.RunJob(context.Background(), "j"); err != nil {
		t.Fatalf("the disk wasn't found at its new place: %v", err)
	}
	if list, err := a.Backups(context.Background(), "usb"); err != nil || len(list) != 2 {
		t.Errorf("Backups = %v, %v; want 2", list, err)
	}
	if got, want := a.Status().Repositories[0].Target.Path, filepath.Join(u.drive, "kauri"); got != want {
		t.Errorf("status says the repository is at %s, want %s", got, want)
	}
}

func TestUnpluggedDiskSkipsTheJobUntilItIsBack(t *testing.T) {
	t.Parallel()
	for _, left := range []string{"nothing", "an empty folder", "another repository"} {
		t.Run(left, func(t *testing.T) {
			t.Parallel()
			a, u := usbJob(t)
			now := time.Now().Round(0)
			a.now = func() time.Time { return now }
			a.runDue(context.Background())
			job := func() Job { return a.Status().Jobs[0] }
			good := job().LastSuccess
			if good.IsZero() {
				t.Fatalf("the first backup failed: %+v", job().Last)
			}

			old := filepath.Join(u.drive, "kauri")
			u.unplug()
			if left != "nothing" {
				if err := os.MkdirAll(old, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if left == "another repository" {
				addRepositoryAt(t, a, "other", old)
			}
			before := listFiles(t, filepath.Dir(old))

			now = now.Add(7 * time.Hour)
			missed := now
			a.runDue(context.Background())
			if last := job().Last; !last.Offline || last.Error == "" || !job().LastSuccess.Equal(good) {
				t.Fatalf("job without its disk = %+v, last good %v", last, job().LastSuccess)
			}
			if _, err := a.Backups(context.Background(), "usb"); !errors.Is(err, volume.ErrOffline) {
				t.Errorf("Backups without the disk: %v", err)
			}
			// It says since when, instead of a new skipped run every minute.
			now = now.Add(10 * time.Minute) // sooner than a failed job is tried again
			a.runDue(context.Background())
			if last := job().Last; !last.Start.Equal(missed) {
				t.Errorf("a job that was already skipped ran again at %v", last.Start)
			}
			if after := listFiles(t, filepath.Dir(old)); len(after) != len(before) {
				t.Errorf("something was written where the disk had been: %q, before %q", after, before)
			}

			now = now.Add(time.Minute)
			u.plugInAt(filepath.Join(t.TempDir(), "F"))
			a.runDue(context.Background())
			if last := job().Last; last.Offline || last.Error != "" || !job().LastSuccess.Equal(now) {
				t.Errorf("job with its disk back = %+v, last good %v", last, job().LastSuccess)
			}
		})
	}
}

// KAURI_TEST_MOVABLE_DISK is a formatted disk that isn't mounted: a device on
// Linux, a \\?\Volume{GUID}\ name on Windows. The test mounts it, which needs sudo
// or an administrator.
func TestRealDiskThatMoves(t *testing.T) {
	disk := os.Getenv("KAURI_TEST_MOVABLE_DISK")
	if disk == "" {
		t.Skip("KAURI_TEST_MOVABLE_DISK is not set")
	}
	command := func(args ...string) {
		t.Helper()
		if out, err := exec.Command(args[0], args[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%q: %v\n%s", args, err, out)
		}
	}
	mount := func(dir string) { t.Helper(); command("sudo", "-n", "mount", disk, dir) }
	unmount := func(dir string) { t.Helper(); command("sudo", "-n", "umount", dir) }
	if runtime.GOOS == "windows" {
		mount = func(dir string) { t.Helper(); command("mountvol", dir, disk) }
		unmount = func(dir string) { t.Helper(); command("mountvol", dir, "/D") }
	}

	ctx := context.Background()
	a := newAgent(t, t.TempDir())
	one, two, src := t.TempDir(), t.TempDir(), t.TempDir()
	mounted := ""
	defer func() {
		if mounted != "" {
			unmount(mounted)
		}
	}()
	mount(one)
	mounted = one
	path := filepath.Join(one, "kauri")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if mounted != "" {
			os.RemoveAll(filepath.Join(mounted, "kauri")) // so the test can run again
		}
	}()
	kit, err := a.CreateRepository(ctx, "usb", Target{Path: path}, Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	if kit.Warning != "" {
		t.Errorf("another disk was taken for the system's: %s", kit.Warning)
	}
	if err := a.ConfirmRepository("usb", group(keyIn(t, kit.Text), kit.ConfirmGroup)); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(src, "f"), "x")
	if err := a.SetJob(Job{Name: "j", Repository: "usb", Sources: []string{src}}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunJob(ctx, "j"); err != nil {
		t.Fatal(err)
	}

	unmount(one)
	mounted = ""
	if run, err := a.RunJob(ctx, "j"); !errors.Is(err, volume.ErrOffline) || !run.Offline {
		t.Errorf("without the disk: %+v, %v", run, err)
	}
	if left := listFiles(t, one); len(left) != 1 {
		t.Errorf("something was written to the empty mount point: %q", left)
	}

	mount(two)
	mounted = two
	if _, err := a.RunJob(ctx, "j"); err != nil {
		t.Fatalf("the disk wasn't found at its new place: %v", err)
	}
	if list, err := a.Backups(ctx, "usb"); err != nil || len(list) != 2 {
		t.Errorf("Backups = %v, %v; want 2", list, err)
	}
}

func addRepositoryAt(t *testing.T, a *Agent, name, path string) {
	t.Helper()
	if _, err := a.CreateRepository(context.Background(), name, Target{Path: path}, Credentials{}); err != nil {
		t.Fatal(err)
	}
}

func listFiles(t *testing.T, dir string) (list []string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, _ os.DirEntry, err error) error {
		if err == nil {
			list = append(list, path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// A disk that was still there under its old name, such as one that a file system
// check gave a new ID, or that the system mounts when it's first used.
func TestRepositoryAtItsOldPlaceIsEnough(t *testing.T) {
	t.Parallel()
	a, _ := usbJob(t)
	a.volumes.find = func(volume.Place) (string, error) { return "", volume.ErrOffline }
	if _, err := a.RunJob(context.Background(), "j"); err != nil {
		t.Fatal(err)
	}
}

// The first beta didn't save which disk a repository is on.
func TestLearnsTheDiskOfAnOlderRepository(t *testing.T) {
	t.Parallel()
	a, u := usbJob(t)
	if err := a.update(func(s *state) error { s.Repositories[0].Place = volume.Place{}; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunJob(context.Background(), "j"); err != nil {
		t.Fatal(err)
	}
	u.unplug()
	u.plugInAt(filepath.Join(t.TempDir(), "F"))
	if _, err := a.RunJob(context.Background(), "j"); err != nil {
		t.Fatal(err)
	}
}

// The disk is there but its repository isn't: that needs someone's attention.
func TestMissingRepositoryOnAConnectedDiskIsAFailure(t *testing.T) {
	t.Parallel()
	a, u := usbJob(t)
	if err := os.Rename(filepath.Join(u.drive, "kauri"), filepath.Join(u.drive, "moved")); err != nil {
		t.Fatal(err)
	}
	run, err := a.RunJob(context.Background(), "j")
	if !errors.Is(err, repo.ErrTargetMissing) || run.Offline {
		t.Errorf("run = %+v, %v", run, err)
	}
}

func TestWarnsAboutTheSystemDisk(t *testing.T) {
	t.Parallel()
	a := newAgent(t, t.TempDir())
	plugIn(t, a)
	for _, onSystem := range []bool{false, true} {
		a.volumes.onSystem = func(string) bool { return onSystem }
		name := map[bool]string{false: "usb", true: "system"}[onSystem]
		kit, err := a.CreateRepository(context.Background(), name, Target{Path: t.TempDir()}, Credentials{})
		if err != nil {
			t.Fatal(err)
		}
		if (kit.Warning != "") != onSystem {
			t.Errorf("%s: warning %q", name, kit.Warning)
		}
	}
}

// Windows and udev can take a moment to say what a new disk is.
func TestKeepsTheDiskThatItCannotIdentify(t *testing.T) {
	t.Parallel()
	a, u := usbJob(t)
	identify := a.volumes.identify
	a.volumes.identify = func(string) (volume.Place, error) { return volume.Place{}, errors.New("not now") }
	if _, err := a.RunJob(context.Background(), "j"); err != nil {
		t.Fatal(err)
	}
	a.volumes.identify = identify
	u.unplug()
	u.plugInAt(filepath.Join(t.TempDir(), "F"))
	if _, err := a.RunJob(context.Background(), "j"); err != nil {
		t.Errorf("the disk was forgotten: %v", err)
	}
}
