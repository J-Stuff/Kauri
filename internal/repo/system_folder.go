// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// ErrSystemFolder means that a folder to back up has something like /proc in it.
var ErrSystemFolder = errors.New("a system folder without real files")

// CheckSource returns an error if a folder is, or has in it, one where Linux
// shows its own state as files. Reading some of those never ends. A folder that
// doesn't exist is fine, because it may be on a disk that is unplugged.
func CheckSource(source string) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	if resolved, err := filepath.EvalSymlinks(source); err == nil {
		source = resolved
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if errors.Is(err, fs.ErrNotExist) {
		return nil // no /proc to worry about
	}
	if err != nil {
		return err
	}
	if found := systemMountIn(string(mounts), source); found != "" {
		return fmt.Errorf("can't back up %s: %s is %w. Choose folders such as /home and /etc instead",
			source, found, ErrSystemFolder)
	}
	return nil
}

// systemMountIn returns the first system mount that path is in, or that is in
// path. mounts has the format of /proc/self/mountinfo.
func systemMountIn(mounts, path string) string {
	in := func(folder, path string) bool {
		return path == folder || strings.HasPrefix(path, strings.TrimSuffix(folder, "/")+"/")
	}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for line := range strings.Lines(mounts) {
		mount, kind, _ := strings.Cut(line, " - ")
		fields := strings.Fields(mount)
		kind, _, _ = strings.Cut(kind, " ")
		if len(fields) < 5 || !slices.Contains([]string{"proc", "sysfs", "devtmpfs"}, kind) {
			continue
		}
		if at := unescape.Replace(fields[4]); in(at, path) || in(path, at) {
			return at
		}
	}
	return ""
}
