// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package volume

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Prefix starts the name of every snapshot and of the folder it's visible in. A
// backup must skip folders with such a name, or it would contain the files twice.
const Prefix = ".kauri-snap-"

// ErrNoSnapshots means that the file system, or how the computer is set up,
// doesn't allow snapshots. Any other error means that making one failed.
var ErrNoSnapshots = errors.New("snapshots aren't available here")

// Snapshot is a folder as it was at one moment.
type Snapshot struct {
	Kind string // btrfs, lvm, zfs or vss
	Path string // where the folder's files can be read

	// Live returns the real path of something in the folder that the snapshot
	// doesn't have, because it's on another file system. Otherwise it returns "".
	Live func(rel string) string
	// Check returns an error if the snapshot has become unusable. What was read
	// before that can't be trusted.
	Check func(context.Context) error
	// Release removes the snapshot.
	Release func() error
}

// TakeSnapshot makes a snapshot of a folder, which must be a full path without
// links. It uses dir for its records and must be the only one to.
func TakeSnapshot(ctx context.Context, dir, folder string) (*Snapshot, error) {
	s, err := newSnapshots(dir)
	if err != nil {
		return nil, err
	}
	return s.take(ctx, folder)
}

// CleanSnapshots removes the snapshots that a crash or a failed Release has left.
// Never call it while one is in use.
func CleanSnapshots(ctx context.Context, dir string) error {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	s, err := newSnapshots(dir)
	if errors.Is(err, ErrNoSnapshots) {
		return nil
	} else if err != nil {
		return err
	}
	return s.clean(ctx)
}

type snapshots struct {
	dir    string
	id     func() string
	pause  func()
	limit  time.Duration // for each command
	mounts func() (mounts, error)
	start  func(ctx context.Context, name string, args ...string) (string, error)
	inode  func(path string) (uint64, error)
	isLVM  func(device string) bool
	// destroy removes a Btrfs subvolume, and must not follow a link with its name.
	destroy func(parent, name string) error
	shadows *shadows // only on Windows
}

// record is written before a snapshot is made, so that it can always be removed.
type record struct {
	id     string
	Kind   string `json:"kind"`
	Target string `json:"target"`           // what the system calls the snapshot
	Origin string `json:"origin,omitempty"` // the logical volume it was made from
}

// commandLimit leaves time for a busy disk to write what's waiting.
const commandLimit = 5 * time.Minute

func pause() { time.Sleep(time.Second) }

func randomID() string {
	b := make([]byte, 8)
	rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

const (
	// subvolumeInode is the number of the top folder of every Btrfs subvolume.
	subvolumeInode = 256
	// missingInode is the number of the empty folder that a Btrfs snapshot has in
	// place of another subvolume.
	missingInode = 2
)

func (s *snapshots) take(ctx context.Context, folder string) (*Snapshot, error) {
	if s.shadows != nil {
		return s.takeShadow(ctx, folder)
	}
	list, err := s.mounts()
	if err != nil {
		return nil, err
	}
	i := list.at(folder)
	if i < 0 {
		return nil, ErrNoSnapshots
	}
	m := list[i]
	rest, _ := below(m.point, folder)
	r := record{id: s.id(), Kind: m.kind}
	name := Prefix[1:] + r.id
	snap := &Snapshot{Check: func(context.Context) error { return nil }}
	var commands [][]string

	switch {
	case m.kind == "btrfs":
		top := folder
		for {
			n, err := s.inode(top)
			if err != nil {
				return nil, err
			}
			if n == subvolumeInode {
				break
			}
			if top == m.point {
				return nil, fmt.Errorf("%w: %s is only part of a Btrfs subvolume", ErrNoSnapshots, m.point)
			}
			top = path.Dir(top)
		}
		rest, _ = below(top, folder)
		r.Target = path.Join(top, Prefix+r.id)
		snap.Path = path.Join(r.Target, rest)
		commands = [][]string{{"btrfs", "subvolume", "snapshot", "-r", top, r.Target}}

	case m.kind == "zfs":
		if m.root != "/" {
			return nil, fmt.Errorf("%w: %s is only part of a ZFS dataset", ErrNoSnapshots, m.point)
		}
		r.Target = m.name + "@" + name
		snap.Path = path.Join(m.point, ".zfs/snapshot", name, rest)
		commands = [][]string{{"zfs", "snapshot", r.Target}}

	case s.isLVM(m.name):
		v, err := s.volume(ctx, m.name)
		if err != nil {
			return nil, err
		}
		create := []string{"lvcreate", "--yes", "--snapshot", "--name", name}
		if slices.Contains(strings.Split(v.Layout, ","), "thin") {
			create = append(create, "--setactivationskip", "n")
		} else {
			// The space is for what changes on the real volume during the backup.
			size, err := strconv.ParseInt(v.Size, 10, 64)
			free, err2 := strconv.ParseInt(v.Free, 10, 64)
			if err := errors.Join(err, err2); err != nil {
				return nil, fmt.Errorf("lvs: %w", err)
			}
			if size = min(size/10, free); size <= 0 {
				return nil, fmt.Errorf("%w: the volume group %s has no free space", ErrNoSnapshots, v.Group)
			}
			size -= size % 512 // LVM refuses part of a sector
			create = append(create, "--size", strconv.FormatInt(size, 10)+"b")
		}
		options := "ro,nodev,noexec,nosuid"
		if m.kind == "xfs" {
			options += ",nouuid"
		}
		r.Kind, r.Target, r.Origin = "lvm", v.Group+"/"+name, v.Name
		snap.Path = path.Join(s.point(r), m.root, rest)
		snap.Check = func(ctx context.Context) error { return s.checkLVM(ctx, r) }
		commands = [][]string{
			append(create, v.Group+"/"+v.Name),
			{"mount", "-t", m.kind, "-o", options, "/dev/" + r.Target, s.point(r)},
		}

	default:
		return nil, fmt.Errorf("%w: %s has no snapshots", ErrNoSnapshots, m.kind)
	}
	snap.Kind = r.Kind

	snap.Live = func(rel string) string {
		real := path.Join(folder, rel)
		if slices.ContainsFunc(list, func(o mount) bool { return o.point == real && real != folder }) {
			return real
		}
		if r.Kind == "btrfs" && rel != "" {
			if n, err := s.inode(path.Join(snap.Path, rel)); err == nil && n == missingInode {
				return real
			}
		}
		return ""
	}
	snap.Release = s.release(ctx, r)

	if err := s.write(r); err != nil {
		return nil, err
	}
	if r.Kind == "lvm" {
		err = os.Mkdir(s.point(r), 0o700)
	}
	for _, c := range commands {
		if err == nil {
			_, err = s.run(ctx, c[0], c[1:]...)
		}
	}
	if err != nil {
		return nil, errors.Join(err, snap.Release())
	}
	return snap, nil
}

// release returns a function that removes the snapshot, even if ctx is done.
func (s *snapshots) release(ctx context.Context, r record) func() error {
	return func() error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		return s.remove(ctx, r)
	}
}

// within runs f, but not for longer than the limit. A program that waits for a
// dead disk can't even be killed, so in the end f is left behind: only use what
// it sets if within returns nil.
func (s *snapshots) within(ctx context.Context, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, s.limit)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	// It may still stop properly.
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		return fmt.Errorf("no answer from the system: %w", ctx.Err())
	}
}

func (s *snapshots) run(ctx context.Context, name string, args ...string) (string, error) {
	var out string
	err := s.within(ctx, func(ctx context.Context) (err error) {
		out, err = s.start(ctx, name, args...)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return out, nil
}

// point is the folder that an LVM snapshot is mounted on.
func (s *snapshots) point(r record) string { return filepath.Join(s.dir, Prefix+r.id) }

func (s *snapshots) file(r record) string { return filepath.Join(s.dir, r.id+".json") }

func (s *snapshots) write(r record) error {
	if err := r.check(); err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(s.file(r), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Sync(), f.Close())
}

func (s *snapshots) clean(ctx context.Context) error {
	files, err := filepath.Glob(filepath.Join(s.dir, "*.json"))
	if err != nil {
		return err
	}
	var failed []error
	for _, name := range files {
		r := record{id: strings.TrimSuffix(filepath.Base(name), ".json")}
		data, err := os.ReadFile(name)
		if err == nil {
			err = json.Unmarshal(data, &r)
		}
		if err == nil {
			err = s.remove(ctx, r)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(failed...)
}

var (
	hexID = regexp.MustCompile(`^[0-9a-f]+$`)
	guid  = regexp.MustCompile(`^\{[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}\}$`)
)

// check makes sure that the record names a snapshot of Kauri's and nothing else.
func (r record) check() error {
	name := Prefix[1:] + r.id
	ok := hexID.MatchString(r.id) && !strings.HasPrefix(r.Target, "-")
	switch r.Kind {
	case "btrfs":
		ok = ok && path.IsAbs(r.Target) && path.Clean(r.Target) == r.Target && path.Base(r.Target) == Prefix+r.id
	case "zfs":
		dataset, snapshot, _ := strings.Cut(r.Target, "@")
		ok = ok && dataset != "" && snapshot == name
	case "lvm":
		group, volume, _ := strings.Cut(r.Target, "/")
		ok = ok && group != "" && volume == name && r.Origin != ""
	case "vss":
		ok = ok && guid.MatchString(r.Target)
	default:
		ok = false
	}
	if !ok {
		return fmt.Errorf("%s %q isn't a snapshot made by Kauri", r.Kind, r.Target)
	}
	return nil
}

// remove removes a snapshot, if it exists, and then its record.
func (s *snapshots) remove(ctx context.Context, r record) error {
	if err := r.check(); err != nil {
		return err
	}
	var err error
	switch r.Kind {
	case "btrfs":
		_, err = s.inode(r.Target)
		if err == nil {
			err = s.retry(ctx, func(context.Context) error {
				return s.destroy(path.Dir(r.Target), path.Base(r.Target))
			})
		} else if errors.Is(err, fs.ErrNotExist) {
			// It's only gone if the disk is there.
			var n uint64
			if n, err = s.inode(path.Dir(r.Target)); err == nil && n != subvolumeInode {
				err = errors.New("its disk isn't connected")
			}
		}

	case "zfs":
		dataset, _, _ := strings.Cut(r.Target, "@")
		var out string
		out, err = s.run(ctx, "zfs", "list", "-H", "-t", "snapshot", "-o", "name", dataset)
		if err == nil && slices.Contains(strings.Split(out, "\n"), r.Target) {
			err = s.retryRun(ctx, "zfs", "destroy", r.Target)
		}

	case "lvm":
		err = s.removeLVM(ctx, r)

	case "vss":
		err = s.removeShadow(ctx, r)
	}
	if err != nil {
		return fmt.Errorf("remove the snapshot %s: %w", r.Target, err)
	}
	return os.Remove(s.file(r))
}

func (s *snapshots) removeLVM(ctx context.Context, r record) error {
	list, err := s.mounts()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(list, func(m mount) bool { return m.point == s.point(r) }) {
		if err := s.retryRun(ctx, "umount", s.point(r)); err != nil {
			return err
		}
	}
	// Remove only takes an empty folder, so it can't delete files.
	if err := os.Remove(s.point(r)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	v, err := s.snapshotVolume(ctx, r)
	if err != nil || v == nil {
		return err
	}
	return s.retryRun(ctx, "lvremove", "--yes", r.Target)
}

// retry repeats what fails while something, such as a virus scanner, still has a
// file open.
func (s *snapshots) retry(ctx context.Context, f func(context.Context) error) error {
	for i := 0; ; i++ {
		err := s.within(ctx, f)
		if err == nil || i == 4 || ctx.Err() != nil {
			return err
		}
		s.pause()
	}
}

func (s *snapshots) retryRun(ctx context.Context, name string, args ...string) error {
	return s.retry(ctx, func(ctx context.Context) error {
		_, err := s.start(ctx, name, args...)
		return err
	})
}

type logicalVolume struct {
	Group  string `json:"vg_name"`
	Name   string `json:"lv_name"`
	Size   string `json:"lv_size"`
	Layout string `json:"lv_layout"` // such as "linear" or "thin,sparse"
	Free   string `json:"vg_free"`
	Origin string `json:"origin"`
	Attr   string `json:"lv_attr"`
}

// lvs lists a volume, or those in a volume group.
func (s *snapshots) lvs(ctx context.Context, what string) ([]logicalVolume, error) {
	out, err := s.run(ctx, "lvs", "--reportformat", "json", "--units", "b", "--nosuffix",
		"-o", "vg_name,lv_name,lv_size,lv_layout,vg_free,origin,lv_attr", what)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Report []struct {
			LV []logicalVolume `json:"lv"`
		} `json:"report"`
	}
	if err := json.Unmarshal([]byte(out), &answer); err != nil {
		return nil, fmt.Errorf("lvs: %w", err)
	}
	var list []logicalVolume
	for _, r := range answer.Report {
		list = append(list, r.LV...)
	}
	return list, nil
}

func (s *snapshots) volume(ctx context.Context, device string) (logicalVolume, error) {
	list, err := s.lvs(ctx, device)
	if err != nil {
		return logicalVolume{}, err
	}
	if len(list) != 1 || list[0].Group == "" || list[0].Name == "" {
		return logicalVolume{}, fmt.Errorf("lvs: %s isn't one logical volume", device)
	}
	return list[0], nil
}

// snapshotVolume returns the record's snapshot, or nil if it doesn't exist.
func (s *snapshots) snapshotVolume(ctx context.Context, r record) (*logicalVolume, error) {
	group, name, _ := strings.Cut(r.Target, "/")
	list, err := s.lvs(ctx, group)
	if err != nil {
		return nil, err
	}
	for _, v := range list {
		if v.Name != name {
			continue
		}
		if v.Origin != r.Origin {
			return nil, fmt.Errorf("%s isn't a snapshot of %s", r.Target, r.Origin)
		}
		return &v, nil
	}
	return nil, nil
}

func (s *snapshots) checkLVM(ctx context.Context, r record) error {
	v, err := s.snapshotVolume(ctx, r)
	if err != nil {
		return err
	}
	// The fifth letter is I or S once the snapshot is invalid; see lvs(8).
	if v == nil || len(v.Attr) < 5 || v.Attr[4] == 'I' || v.Attr[4] == 'S' {
		return errors.New("the LVM snapshot ran out of space, because too much changed during the backup")
	}
	return nil
}
