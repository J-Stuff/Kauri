// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import "testing"

func TestSystemMountIn(t *testing.T) {
	const mounts = `22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
23 22 0:21 / /proc rw,nosuid shared:2 - proc proc rw
24 22 0:22 / /sys rw,nosuid - sysfs sysfs rw
25 22 0:5 / /dev rw - devtmpfs udev rw
26 25 0:23 / /dev/shm rw - tmpfs tmpfs rw
27 22 8:2 / /home rw shared:3 master:4 - ext4 /dev/sda2 rw
28 27 0:24 / /home/my\040root/proc rw - proc proc rw
`
	for path, want := range map[string]string{
		"/":              "/proc",
		"/proc":          "/proc",
		"/proc/1":        "/proc",
		"/sys/kernel":    "/sys",
		"/dev":           "/dev",
		"/dev/shm":       "/dev",
		"/home":          "/home/my root/proc",
		"/home/my root":  "/home/my root/proc",
		"/home/me":       "",
		"/processes":     "",
		"/etc":           "",
		"/home/my":       "",
		"/developer/sys": "",
	} {
		if got := systemMountIn(mounts, path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
}
