// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build qt

package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"testing"
	"time"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/j-stuff/kauri/internal/repo"
)

const (
	testMemory = "KAURI_TEST_MEMORY"
	manyCount  = 10_000
)

// manyBackups is what the fake kauri command lists in TestMemory.
func manyBackups() []repo.Backup {
	list := make([]repo.Backup, manyCount)
	for i := range list {
		list[i] = repo.Backup{
			ID: fmt.Sprintf("many%d", i), Source: fmt.Sprintf("/srv/%s/%d", longName, i%50),
			Start: day.Add(time.Duration(-i) * time.Hour), Files: 1000 + i, Bytes: int64(i) * 1_000_000,
		}
	}
	return list
}

// TestMemory measures its own process, so it only counts when it runs alone.
func TestMemory(t *testing.T) {
	if os.Getenv(testMemory) != "1" {
		t.Skip("set " + testMemory + "=1, and run only this test")
	}
	g := open(t, &fakeService{overview: status.Overview()})
	g.says("attention")
	check := func(when string, most float64) {
		time.Sleep(10 * time.Second) // until nothing happens
		used := memory(t)
		t.Logf("%s, with Qt's platform %s: %.1f MB", when, mainthread.Wait2(qt.QGuiApplication_PlatformName), used)
		if used > most {
			t.Errorf("%s: the window uses %.1f MB, more than %.0f MB", when, used, most)
		}
	}
	check("idle", 50)

	g.press("Restore files")
	g.says("Restore files from usb-disk")
	rows := 0
	for row := 0; row < manyCount; row += 10 {
		mainthread.Wait(func() {
			each(front(g).QObject, func(o *qt.QObject) {
				if !o.Inherits("QTableWidget") {
					return
				}
				list := qt.UnsafeNewQTableWidget(o.UnsafePointer())
				rows = list.RowCount()
				list.SelectRow(row)
			})
		})
	}
	if rows != manyCount {
		t.Fatalf("the list has %d backups, want %d", rows, manyCount)
	}
	check(fmt.Sprintf("after going through %d backups", manyCount), 100)
	g.press("Close")
	g.idle()
}

// memory is what this process adds to the memory in use, in MB: its private
// memory, and on Linux also its share of what it has in common with others.
func memory(t *testing.T) float64 {
	t.Helper()
	pid := os.Getpid()
	var out []byte
	var err error
	number := regexp.MustCompile(`(\d+)`)
	unit := 1.0 / (1 << 20)
	switch runtime.GOOS {
	case "linux":
		out, err = os.ReadFile("/proc/self/smaps_rollup")
		number, unit = regexp.MustCompile(`(?m)^Pss:\s+(\d+) kB`), 1.0/(1<<10)
	case "windows":
		out, err = exec.Command("powershell", "-NoProfile", "-Command", fmt.Sprintf(
			"(Get-CimInstance Win32_PerfFormattedData_PerfProc_Process -Filter 'IDProcess=%d').WorkingSetPrivate", pid)).Output()
	case "darwin":
		out, err = exec.Command("footprint", "--format", "bytes", "--pid", strconv.Itoa(pid)).Output()
		number = regexp.MustCompile(`Footprint: (\d+) B`)
	default:
		t.Fatalf("can't measure memory on %s", runtime.GOOS)
	}
	if err != nil {
		t.Fatal(err)
	}
	found := number.FindSubmatch(out)
	if found == nil {
		t.Fatalf("no number in %q", out)
	}
	return must(strconv.ParseFloat(string(found[1]), 64)) * unit
}
