// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package volume

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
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
		dir: dir, mounts: current, run: run, inode: inode, isLVM: isLVM,
		id: func() string {
			b := make([]byte, 8)
			rand.Read(b) // never fails
			return hex.EncodeToString(b)
		},
		pause: func() { time.Sleep(time.Second) },
	}, nil
}

func run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	// Killing an LVM command at the wrong moment can leave a volume suspended. LVM
	// holds back SIGTERM until it's safe.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var out, problem bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &problem
	if err := cmd.Run(); err != nil {
		if text := strings.TrimSpace(problem.String()); text != "" {
			return "", fmt.Errorf("%s: %s (%w)", name, strings.ReplaceAll(text, "\n", "; "), err)
		}
		return "", fmt.Errorf("%s: %w", name, err)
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
