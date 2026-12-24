// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package volume

import (
	"strings"
	"testing"
)

const mountinfo = `22 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw
23 22 0:21 / /proc rw - proc proc rw
30 22 8:17 / /media/me/My\040Disk rw shared:5 - ext4 /dev/sdb1 rw
31 22 8:17 /kauri /srv/bound rw - ext4 /dev/sdb1 rw
32 22 0:40 /@home /home rw - btrfs /dev/sdc1 rw,subvol=/@home
33 22 0:41 / /mnt/nas rw - cifs //nas/backup rw
34 22 0:42 / /mnt/auto rw - autofs systemd-1 rw
35 34 8:33 / /mnt/auto rw master:3 - ext4 /dev/sdd1 rw
36 22 8:49 / /mnt/hidden rw - ext4 /dev/sde1 rw
37 22 0:43 / /mnt/hidden rw - tmpfs tmpfs rw
broken line
`

func TestMounts(t *testing.T) {
	t.Parallel()
	m, err := parseMounts(strings.NewReader(mountinfo))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ path, device, folder string }{
		{"/", "/dev/sda2", "/"},
		{"/srv/x", "/dev/sda2", "/srv/x"},
		{"/media/me/My Disk", "/dev/sdb1", "/"},
		{"/media/me/My Disk/kauri", "/dev/sdb1", "/kauri"},
		{"/media/me/My Disk 2", "/dev/sda2", "/media/me/My Disk 2"}, // only looks the same
		{"/srv/bound/a", "/dev/sdb1", "/kauri/a"},
		{"/home/me/b", "/dev/sdc1", "/@home/me/b"},
		{"/mnt/nas/b", "//nas/backup", "/b"},
		{"/mnt/auto/b", "/dev/sdd1", "/b"},
		{"/mnt/hidden/b", "tmpfs", "/b"},
	} {
		if device, folder := m.locate(c.path); device != c.device || folder != c.folder {
			t.Errorf("locate(%q) = %q, %q; want %q, %q", c.path, device, folder, c.device, c.folder)
		}
	}
	for _, c := range []struct{ device, folder, path string }{
		{"/dev/sdb1", "/kauri", "/media/me/My Disk/kauri"},
		{"/dev/sdb1", "/", "/media/me/My Disk"},
		{"/dev/sdc1", "/@home/me", "/home/me"},
		{"/dev/sdc1", "/@", ""},      // that part isn't mounted
		{"/dev/sdc1", "/@home2", ""}, // only looks the same
		{"/dev/sdd1", "/b", "/mnt/auto/b"},
		{"/dev/sde1", "/b", ""}, // another disk is mounted over it
		{"/dev/sdz1", "/b", ""},
	} {
		if path := m.find(c.device, c.folder); path != c.path {
			t.Errorf("find(%q, %q) = %q, want %q", c.device, c.folder, path, c.path)
		}
	}
}
