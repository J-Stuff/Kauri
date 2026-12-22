// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package volume

import (
	"bufio"
	"io"
	"path"
	"strconv"
	"strings"
)

// mount is a file system in use: folder root of device is visible at point.
type mount struct {
	device, root, point string
	kind                string // ext4, btrfs and so on
	name                string // the device as the system names it, which can be a link
}

type mounts []mount

// parseMounts reads Linux's /proc/self/mountinfo, described in proc(5):
//
//	36 35 98:0 /root /point rw,noatime master:1 - ext3 /dev/sda1 rw
func parseMounts(r io.Reader) (mounts, error) {
	var list mounts
	lines := bufio.NewScanner(r)
	for lines.Scan() {
		before, after, _ := strings.Cut(lines.Text(), " - ")
		b, a := strings.Fields(before), strings.Fields(after)
		if len(b) < 5 || len(a) < 2 {
			continue
		}
		name := unescape(a[1])
		list = append(list, mount{device: name, root: unescape(b[3]), point: unescape(b[4]), kind: a[0], name: name})
	}
	return list, lines.Err()
}

// unescape turns \040 into a space, and so on.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// at returns the index of the mount that name is on, or -1.
func (m mounts) at(name string) int {
	best := -1
	for i := range m {
		// A later mount at the same point covers the earlier one.
		if _, ok := below(m[i].point, name); ok && (best < 0 || len(m[i].point) >= len(m[best].point)) {
			best = i
		}
	}
	return best
}

// locate returns the device that a full path without links is on, and its folder
// there.
func (m mounts) locate(name string) (device, folder string) {
	i := m.at(name)
	if i < 0 {
		return "", ""
	}
	rest, _ := below(m[i].point, name)
	return m[i].device, path.Join(m[i].root, rest)
}

// find returns the path that a device's folder has now, or "".
func (m mounts) find(device, folder string) string {
	for i := range m {
		if m[i].device != device {
			continue
		}
		if rest, ok := below(m[i].root, folder); ok {
			if name := path.Join(m[i].point, rest); m.at(name) == i {
				return name
			}
		}
	}
	return ""
}

// below returns the part of name that comes after folder, if it's inside.
func below(folder, name string) (rest string, ok bool) {
	if folder == "/" || folder == name {
		return strings.TrimPrefix(name, folder), true
	}
	return strings.CutPrefix(name, folder+"/")
}
