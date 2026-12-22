// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package volume

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

func newSnapshots(dir string) (*snapshots, error) {
	if os.Geteuid() != 0 {
		return nil, fmt.Errorf("%w: only root can make them", ErrNoSnapshots)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// The system lists mounts by their real path.
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	return &snapshots{
		dir: dir, id: randomID, pause: pause, limit: commandLimit,
		mounts: current, start: start, inode: inode, isLVM: isLVM, destroy: destroySubvolume,
	}, nil
}

func start(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	// Killing an LVM command at the wrong moment can leave a volume suspended. LVM
	// holds back SIGTERM until it's safe.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var out, problem bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &problem
	if err := cmd.Run(); err != nil {
		if text := strings.TrimSpace(problem.String()); text != "" {
			return "", fmt.Errorf("%s (%w)", strings.ReplaceAll(text, "\n", "; "), err)
		}
		return "", err
	}
	return out.String(), nil
}

func inode(path string) (uint64, error) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		return 0, &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	return st.Ino, nil
}

func isLVM(device string) bool {
	id, err := os.ReadFile(filepath.Join("/sys/class/block", filepath.Base(resolve(device)), "dm/uuid"))
	return err == nil && strings.HasPrefix(string(id), "LVM-")
}

// destroySubvolume does what "btrfs subvolume delete" does, except that the
// command follows links. The kernel only takes a subvolume with this very name.
func destroySubvolume(parent, name string) error {
	dir, err := os.Open(parent)
	if err != nil {
		return err
	}
	defer dir.Close()
	const snapDestroy = 0x5000940f // BTRFS_IOC_SNAP_DESTROY
	var args struct {              // btrfs_ioctl_vol_args
		_    int64
		name [4088]byte
	}
	if len(name) >= len(args.name) {
		return unix.ENAMETOOLONG
	}
	copy(args.name[:], name)
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, dir.Fd(), snapDestroy, uintptr(unsafe.Pointer(&args))); errno != 0 {
		return &os.PathError{Op: "delete the Btrfs subvolume", Path: filepath.Join(parent, name), Err: errno}
	}
	return nil
}
