// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package volume

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const snapMounts = `22 1 253:0 / / rw - xfs /dev/mapper/vg-root rw
23 22 0:21 / /proc rw - proc proc rw
30 22 8:17 / /plain rw - ext4 /dev/sdb1 rw
32 22 0:40 /@home /home rw - btrfs /dev/sdc1 rw
33 32 8:33 / /home/me/disk rw - ext4 /dev/sdd1 rw
34 32 0:41 /@home/me/sub /bound rw - btrfs /dev/sdc1 rw
35 22 0:42 / /tank rw - zfs tank/data rw
36 22 253:1 /srv /srv rw - ext4 /dev/mapper/vg-thin rw
37 22 253:2 / /secret rw - ext4 /dev/mapper/luks-1 rw
38 22 253:3 / /data rw - ext4 /dev/mapper/vg-data rw
39 22 0:43 / /photos rw - zfs tank/my\040photos rw
`

// machine stands in for the commands and devices of a Linux computer.
type machine struct {
	t      *testing.T
	mu     sync.Mutex // a command that hangs is left behind while others run
	calls  []string
	fail   map[string]error  // by the start of a command
	lvs    map[string]string // LVM's answer for a volume
	inodes map[string]uint64
	have   []string // the snapshots that exist
	mounts mounts
	origin string // of the LVM snapshot
	hang   string // the start of a command that never ends
}

func newMachine(t *testing.T) (*machine, *snapshots) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Linux paths")
	}
	m := &machine{
		t:      t,
		fail:   map[string]error{},
		inodes: map[string]uint64{"/home": 256, "/home/me": 300, "/bound": 301},
		lvs: map[string]string{
			"/dev/mapper/vg-root": `{"report":[{"lv":[{"vg_name":"vg","lv_name":"root","lv_size":"34359738368","lv_layout":"linear","vg_free":"4194304"}]}],"log":[]}`,
			"/dev/mapper/vg-data": `{"report":[{"lv":[{"vg_name":"vg","lv_name":"data","lv_size":"34359738368","lv_layout":"cache","vg_free":"99999547392"}]}]}`,
			"/dev/mapper/vg-thin": `{"report":[{"lv":[{"vg_name":"vg","lv_name":"thin","lv_size":"1000000","lv_layout":"thin,sparse","vg_free":"0"}]}]}`,
		},
	}
	var err error
	if m.mounts, err = parseMounts(strings.NewReader(snapMounts)); err != nil {
		t.Fatal(err)
	}
	return m, &snapshots{
		dir:    filepath.Join(t.TempDir(), "snapshots"),
		mounts: func() (mounts, error) { return slices.Clone(m.mounts), nil },
		start:  m.run,
		inode: func(p string) (uint64, error) {
			if i := strings.Index(p, "/"+Prefix); i >= 0 {
				if !slices.ContainsFunc(m.have, func(s string) bool { return strings.HasPrefix(p, s) }) {
					return 0, fs.ErrNotExist
				}
			}
			if n, ok := m.inodes[p]; ok {
				return n, nil
			}
			return 1000, nil
		},
		isLVM: func(device string) bool { return strings.HasPrefix(device, "/dev/mapper/vg-") },
		id:    func() string { return "1" },
		pause: func() {},
		limit: time.Minute,
		destroy: func(parent, name string) error {
			_, err := m.run(context.Background(), "destroy", parent+"/"+name)
			return err
		},
	}
}

func (m *machine) run(_ context.Context, name string, args ...string) (string, error) {
	line := name + " " + strings.Join(args, " ")
	m.mu.Lock()
	m.calls = append(m.calls, line)
	m.mu.Unlock()
	if m.hang != "" && strings.HasPrefix(line, m.hang) {
		select {} // like a program that waits for a dead disk, which can't be stopped
	}
	for start, err := range m.fail {
		if strings.HasPrefix(line, start) {
			return "", err
		}
	}
	last := args[len(args)-1]
	gone := func(s string) {
		if !slices.Contains(m.have, s) {
			m.t.Errorf("%s: there is no such snapshot", line)
		}
		m.have = slices.DeleteFunc(m.have, func(h string) bool { return h == s })
	}
	switch {
	case strings.HasPrefix(line, "btrfs subvolume snapshot"), strings.HasPrefix(line, "zfs snapshot"):
		m.have = append(m.have, last)
	case strings.HasPrefix(line, "lvcreate"):
		m.have = append(m.have, "vg/"+args[slices.Index(args, "--name")+1])
		m.origin = path.Base(last)
	case strings.HasPrefix(line, "mount "):
		m.mounts = append(m.mounts, mount{name: args[len(args)-2], root: "/", point: last})
	case strings.HasPrefix(line, "umount "):
		m.mounts = slices.DeleteFunc(m.mounts, func(o mount) bool { return o.point == last })
	case strings.HasPrefix(line, "lvremove") && slices.ContainsFunc(m.mounts, func(o mount) bool { return o.name == "/dev/"+last }):
		return "", errors.New("in use")
	case strings.HasPrefix(line, "destroy"), strings.HasPrefix(line, "zfs destroy"), strings.HasPrefix(line, "lvremove"):
		gone(last)
	case strings.HasPrefix(line, "zfs list"):
		return strings.Join(m.have, "\n") + "\n", nil
	case strings.HasPrefix(line, "lvs"):
		if out, ok := m.lvs[last]; ok {
			return out, nil
		}
		list := []string{`{"lv_name":"root","origin":"","lv_attr":"-wi-ao----"}`}
		for _, h := range m.have {
			list = append(list, fmt.Sprintf(`{"lv_name":%q,"origin":%q,"lv_attr":"swi-aos---"}`, path.Base(h), m.origin))
		}
		return `{"report":[{"lv":[` + strings.Join(list, ",") + `]}]}`, nil
	}
	return "", nil
}

func (m *machine) did(start string) string {
	for _, c := range m.calls {
		if strings.HasPrefix(c, start) {
			return c
		}
	}
	return ""
}

func TestSnapshotOfEachKind(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ source, kind, path, command string }{
		{"/home/me", "btrfs", "/home/" + Prefix + "1/me",
			"btrfs subvolume snapshot -r /home /home/" + Prefix + "1"},
		{"/home", "btrfs", "/home/" + Prefix + "1",
			"btrfs subvolume snapshot -r /home /home/" + Prefix + "1"},
		{"/tank/a b", "zfs", "/tank/.zfs/snapshot/" + Prefix[1:] + "1/a b",
			"zfs snapshot tank/data@" + Prefix[1:] + "1"},
		{"/photos", "zfs", "/photos/.zfs/snapshot/" + Prefix[1:] + "1",
			"zfs snapshot tank/my photos@" + Prefix[1:] + "1"},
		// A tenth of the volume would be more, but there is only 4 MB left.
		{"/etc", "lvm", "DIR/" + Prefix + "1/etc",
			"lvcreate --yes --snapshot --name " + Prefix[1:] + "1 --size 4194304b vg/root"},
		// A tenth is 3435973836.8 bytes, and LVM only takes whole sectors. This
		// volume has a cache, which has a pool but isn't thin.
		{"/data", "lvm", "DIR/" + Prefix + "1",
			"lvcreate --yes --snapshot --name " + Prefix[1:] + "1 --size 3435973632b vg/data"},
		// Part of the volume is mounted, and its snapshot is mounted whole.
		{"/srv/www", "lvm", "DIR/" + Prefix + "1/srv/www",
			"lvcreate --yes --snapshot --name " + Prefix[1:] + "1 --setactivationskip n vg/thin"},
	} {
		m, s := newMachine(t)
		snap, err := s.take(context.Background(), c.source)
		if err != nil {
			t.Errorf("%s: %v", c.source, err)
			continue
		}
		want := strings.Replace(c.path, "DIR", s.dir, 1)
		if snap.Kind != c.kind || snap.Path != want {
			t.Errorf("%s: %s at %s, want %s at %s", c.source, snap.Kind, snap.Path, c.kind, want)
		}
		if !slices.Contains(m.calls, c.command) {
			t.Errorf("%s: ran %q, want %q", c.source, m.calls, c.command)
		}
		if err := snap.Check(context.Background()); err != nil {
			t.Errorf("%s: Check: %v", c.source, err)
		}
		if err := snap.Release(); err != nil {
			t.Errorf("%s: Release: %v", c.source, err)
		}
		if len(m.have) > 0 || len(m.mounts) != strings.Count(snapMounts, "\n") {
			t.Errorf("%s: %q and %v are left", c.source, m.have, m.mounts)
		}
		if left, err := os.ReadDir(s.dir); err != nil || len(left) > 0 {
			t.Errorf("%s: files left: %v, %v", c.source, left, err)
		}
	}
}

func TestLVMSnapshotIsMountedReadOnly(t *testing.T) {
	t.Parallel()
	m, s := newMachine(t)
	if _, err := s.take(context.Background(), "/etc"); err != nil {
		t.Fatal(err)
	}
	// XFS refuses to mount a second file system with the same ID without nouuid.
	want := "mount -t xfs -o ro,nodev,noexec,nosuid,nouuid /dev/vg/" + Prefix[1:] + "1 " + filepath.Join(s.dir, Prefix+"1")
	if got := m.did("mount"); got != want {
		t.Errorf("ran %q, want %q", got, want)
	}
}

func TestNoSnapshotsHere(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"/plain", "/secret", "/bound", "/home/me/disk"} {
		m, s := newMachine(t)
		_, err := s.take(context.Background(), source)
		if !errors.Is(err, ErrNoSnapshots) {
			t.Errorf("%s: err = %v, want ErrNoSnapshots", source, err)
		}
		if len(m.have) > 0 {
			t.Errorf("%s: made %q", source, m.have)
		}
	}
}

// A snapshot shows an empty folder where another file system is mounted, and
// where a Btrfs subvolume is. Backing that up would lose the files.
func TestWhatASnapshotDoesNotHave(t *testing.T) {
	t.Parallel()
	m, s := newMachine(t)
	m.inodes["/home/"+Prefix+"1/me/vm"] = 2 // a subvolume's place in a snapshot
	snap, err := s.take(context.Background(), "/home/me")
	if err != nil {
		t.Fatal(err)
	}
	for folder, want := range map[string]string{
		"disk": "/home/me/disk", "vm": "/home/me/vm", "docs": "", "disk2": "",
	} {
		if got := snap.Live(folder); got != want {
			t.Errorf("Live(%q) = %q, want %q", folder, got, want)
		}
	}

	m, s = newMachine(t)
	m.inodes[filepath.Join(s.dir, Prefix+"1/plain2")] = 2 // means nothing on XFS
	if snap, err = s.take(context.Background(), "/"); err != nil {
		t.Fatal(err)
	}
	for folder, want := range map[string]string{"plain": "/plain", "home": "/home", "plain2": "", "home/me/disk": "/home/me/disk"} {
		if got := snap.Live(folder); got != want {
			t.Errorf("Live(%q) = %q, want %q", folder, got, want)
		}
	}
}

func TestFailedSnapshotLeavesNothing(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ source, command string }{
		{"/home", "btrfs subvolume snapshot"},
		{"/tank", "zfs snapshot"},
		{"/etc", "lvcreate"},
		{"/etc", "mount"},
	} {
		m, s := newMachine(t)
		broken := errors.New("broken")
		m.fail[c.command] = broken
		if _, err := s.take(context.Background(), c.source); !errors.Is(err, broken) || errors.Is(err, ErrNoSnapshots) {
			t.Errorf("%s: err = %v, want the command's", c.command, err)
		}
		if len(m.have) > 0 {
			t.Errorf("%s: %q are left", c.command, m.have)
		}
		if left, _ := os.ReadDir(s.dir); len(left) > 0 {
			t.Errorf("%s: files left: %v", c.command, left)
		}
	}
}

// A service that stops without cleaning up leaves snapshots, which take space.
func TestCleanRemovesLeftovers(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"/home", "/tank", "/etc"} {
		m, s := newMachine(t)
		if _, err := s.take(context.Background(), source); err != nil {
			t.Fatal(err)
		}
		m.fail["destroy"], m.fail["zfs"], m.fail["lv"] = errors.New("busy"), errors.New("busy"), errors.New("busy")
		if err := s.clean(context.Background()); err == nil {
			t.Errorf("%s: clean hides that it failed", source)
		}
		clear(m.fail)
		if err := s.clean(context.Background()); err != nil {
			t.Errorf("%s: clean: %v", source, err)
		}
		if len(m.have) > 0 {
			t.Errorf("%s: %q are left", source, m.have)
		}
		if err := s.clean(context.Background()); err != nil {
			t.Errorf("%s: second clean: %v", source, err)
		}
	}
}

// The records say what to delete, so a damaged one must not reach a command that
// could delete real data.
func TestCleanOnlyDeletesSnapshots(t *testing.T) {
	t.Parallel()
	for _, record := range []string{
		`{"kind":"btrfs","target":"/home"}`,
		`{"kind":"btrfs","target":"/home/` + Prefix + `1/.."}`,
		`{"kind":"zfs","target":"tank/data"}`,
		`{"kind":"zfs","target":"tank/data@monday"}`,
		`{"kind":"lvm","target":"vg/root"}`,
		`{"kind":"lvm","target":"vg"}`,
		`{"kind":"vss","target":"/home"}`,
		`{"kind":"what","target":"/home/` + Prefix + `1"}`,
		`{`,
	} {
		m, s := newMachine(t)
		if err := os.MkdirAll(s.dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.dir, "1.json"), []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.clean(context.Background()); err == nil {
			t.Errorf("%s: no error", record)
		}
		if len(m.calls) > 0 {
			t.Errorf("%s: ran %q", record, m.calls)
		}
	}

	// Someone's own volume can have a name like Kauri's.
	m, s := newMachine(t)
	if _, err := s.take(context.Background(), "/etc"); err != nil {
		t.Fatal(err)
	}
	m.lvs["vg"] = `{"report":[{"lv":[{"lv_name":"` + Prefix[1:] + `1","origin":"","lv_attr":"-wi-a-----"}]}]}`
	if err := s.clean(context.Background()); err == nil || m.did("lvremove") != "" {
		t.Errorf("clean = %v after %q, want no lvremove", err, m.calls)
	}
}

// LVM drops a snapshot that has no room left for changes to the real volume.
// What was read from it can't be trusted.
func TestFullLVMSnapshotIsNoticed(t *testing.T) {
	t.Parallel()
	m, s := newMachine(t)
	snap, err := s.take(context.Background(), "/etc")
	if err != nil {
		t.Fatal(err)
	}
	m.lvs["vg"] = `{"report":[{"lv":[{"lv_name":"` + Prefix[1:] + `1","origin":"root","lv_attr":"swi-Ios---"}]}]}`
	if err := snap.Check(context.Background()); err == nil {
		t.Error("Check doesn't notice a snapshot that is no longer valid")
	}
}

// Some installers give all of a disk to the volumes, so there's no room to note
// what changes. That's how the computer is set up, not a failure.
func TestNoRoomForLVMSnapshot(t *testing.T) {
	t.Parallel()
	m, s := newMachine(t)
	m.lvs["/dev/mapper/vg-root"] = strings.Replace(m.lvs["/dev/mapper/vg-root"], `"4194304"`, `"0"`, 1)
	if _, err := s.take(context.Background(), "/etc"); !errors.Is(err, ErrNoSnapshots) || !strings.Contains(err.Error(), "vg") {
		t.Errorf("err = %v, want ErrNoSnapshots with the volume group's name", err)
	}
}

// A snapshot is in a folder that other users may own, and they could put a link
// to something else in its place. The btrfs command follows links.
func TestBtrfsSnapshotIsRemovedByItsOwnName(t *testing.T) {
	t.Parallel()
	m, s := newMachine(t)
	snap, err := s.take(context.Background(), "/home/me")
	if err != nil {
		t.Fatal(err)
	}
	if err := snap.Release(); err != nil {
		t.Fatal(err)
	}
	if m.did("btrfs subvolume delete") != "" || m.did("destroy") != "destroy /home/"+Prefix+"1" {
		t.Errorf("ran %q", m.calls)
	}
}

// The disk with the source is not the one with the repository.
func TestSnapshotOnADiskThatIsGone(t *testing.T) {
	t.Parallel()
	m, s := newMachine(t)
	snap, err := s.take(context.Background(), "/home")
	if err != nil {
		t.Fatal(err)
	}
	m.have, m.inodes["/home"] = nil, 2
	if err := snap.Release(); err == nil || errors.Is(err, ErrOffline) {
		t.Errorf("err = %v, want one that doesn't say the repository is offline", err)
	}
	if left, _ := os.ReadDir(s.dir); len(left) != 1 {
		t.Errorf("the record is gone, so the snapshot would stay: %v", left)
	}
}

func TestCommandThatHangs(t *testing.T) {
	t.Parallel()
	for source, command := range map[string]string{"/etc": "lvs", "/tank": "zfs snapshot"} {
		m, s := newMachine(t)
		m.hang, s.limit = command, time.Millisecond
		done := make(chan error, 1)
		go func() {
			_, err := s.take(context.Background(), source)
			done <- err
		}()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: err = %v, want one about the time", command, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: still waiting", command)
		}
	}
}

const shadowID = "{0A1B2C3D-0000-1111-2222-333344445555}"

// shadowMachine stands in for a Windows computer.
func shadowMachine(t *testing.T) (have map[string]bool, s *snapshots) {
	have = map[string]bool{"{FFFFFFFF-0000-1111-2222-333344445555}": true} // someone else's
	n := 0
	return have, &snapshots{
		dir:   filepath.Join(t.TempDir(), "snapshots"),
		id:    func() string { return "1" },
		pause: func() {},
		limit: time.Minute,
		shadows: &shadows{
			create: func(string) (string, error) {
				if n++; n < 3 {
					return "", errShadowBusy
				}
				have[shadowID] = true
				return shadowID, nil
			},
			path:   func(id, folder string) (string, error) { return id + folder, nil },
			exists: func(id string) (bool, error) { return have[id], nil },
			remove: func(id string) error {
				if !have[id] {
					return errors.New("not found")
				}
				delete(have, id)
				return nil
			},
		},
	}
}

func TestShadowCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	have, s := shadowMachine(t)
	snap, err := s.take(ctx, `C:\docs`)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Kind != "vss" || snap.Path != shadowID+`C:\docs` || snap.Live("a") != "" {
		t.Errorf("snapshot = %+v", snap)
	}
	if err := snap.Check(ctx); err != nil {
		t.Errorf("Check: %v", err)
	}
	if err := snap.Release(); err != nil || len(have) != 1 {
		t.Errorf("Release: %v; left: %v", err, have)
	}
	if left, err := os.ReadDir(s.dir); err != nil || len(left) > 0 {
		t.Errorf("records left: %v, %v", left, err)
	}
}

// Windows drops a shadow copy that has no room left for changes to the disk.
func TestShadowCopyThatWindowsRemoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	have, s := shadowMachine(t)
	snap, err := s.take(ctx, `C:\docs`)
	if err != nil {
		t.Fatal(err)
	}
	delete(have, shadowID)
	if err := snap.Check(ctx); err == nil {
		t.Error("Check doesn't notice")
	}
	if err := snap.Release(); err != nil {
		t.Errorf("Release: %v", err)
	}
}

func TestLeftoverShadowCopyIsRemoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	have, s := shadowMachine(t)
	if _, err := s.take(ctx, `C:\docs`); err != nil {
		t.Fatal(err)
	}
	if err := s.clean(ctx); err != nil || len(have) != 1 {
		t.Errorf("clean: %v; left: %v", err, have)
	}
}

func TestShadowCopyFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	have, s := shadowMachine(t)
	s.shadows.path = func(string, string) (string, error) { return "", errors.New("broken") }
	if _, err := s.take(ctx, `C:\docs`); err == nil || errors.Is(err, ErrNoSnapshots) || len(have) != 1 {
		t.Errorf("err = %v; left: %v", err, have)
	}
	_, s = shadowMachine(t)
	s.shadows.create = func(string) (string, error) { return "", errShadowBusy }
	if _, err := s.take(ctx, `C:\docs`); !errors.Is(err, errShadowBusy) {
		t.Errorf("err = %v, want errShadowBusy in the end", err)
	}
	if _, err := s.take(ctx, `\\nas\docs`); !errors.Is(err, ErrNoSnapshots) {
		t.Errorf("a network folder: %v, want ErrNoSnapshots", err)
	}
}

// Without a record nobody would remove it after a crash.
func TestShadowCopyWithoutARecordIsRemoved(t *testing.T) {
	t.Parallel()
	have, s := shadowMachine(t)
	s.dir = filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(s.dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.take(context.Background(), `C:\docs`); err == nil || errors.Is(err, ErrNoSnapshots) || len(have) != 1 {
		t.Errorf("err = %v; left: %v", err, have)
	}
}

func TestCleanRefusesABadShadowCopyID(t *testing.T) {
	t.Parallel()
	have, s := shadowMachine(t)
	have["/all"] = true
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "1.json"), []byte(`{"kind":"vss","target":"/all"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.clean(context.Background()); err == nil || !have["/all"] {
		t.Errorf("err = %v; left: %v", err, have)
	}
}
