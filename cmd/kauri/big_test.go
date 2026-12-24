// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestBigBackup backs up many small files and a very large one, changes a
// little, backs up again, and restores with Kauri and with only the kit and the
// official kopia tool. Set KAURI_TEST_BIG to the number of small files. The
// large one is 44 KB for each of them: over 4 GB, which 32 bits can't count,
// for 100000. Set KAURI_STOCK_KOPIA too. It needs room for the files twice.
//
// The lines that start with RESULT are for people to compare.
func TestBigBackup(t *testing.T) {
	setting, tool := os.Getenv("KAURI_TEST_BIG"), os.Getenv("KAURI_STOCK_KOPIA")
	if setting == "" || tool == "" {
		t.Skip("KAURI_TEST_BIG and KAURI_STOCK_KOPIA are not both set")
	}
	count, err := strconv.Atoi(setting)
	if err != nil || count < 1000 {
		t.Fatalf("KAURI_TEST_BIG=%s: want a number of files, at least 1000", setting)
	}
	c := startService(t)
	c.repository("disk")
	timed := func(what string, f func()) {
		t.Helper()
		start := time.Now()
		f()
		t.Logf("RESULT %s: %v", what, time.Since(start).Round(time.Second))
	}

	files := map[string]content{"large.bin": {size: int64(count) * 44_000, changed: -1}}
	for i := range count {
		name := filepath.Join(fmt.Sprint("a", i%20), fmt.Sprint("b", i/200), fmt.Sprint(i, ".txt"))
		files[name] = content{size: []int64{0, 200, 2_000, 20_000}[i%4], seed: uint64(i + 1), changed: -1}
	}
	docs := filepath.Join(c.dir, "docs")
	timed("making the files", func() { writeAll(t, docs, files) })
	t.Logf("RESULT files: %d, %s", len(files), size(folderSize(docs)))

	peak := watchMemory(c.pid)
	c.must("", "job", "set", "docs", "--repo", "disk", "--source", "docs", "--keep-latest", "1")
	backUp := func(what string) {
		t.Helper()
		timed(what, func() {
			out := c.must("", "backup", "docs")
			if !strings.Contains(out, fmt.Sprintf(": %d files", len(files))) || strings.Contains(out, "kauri:") {
				t.Errorf("want %d files and no problems:\n%s", len(files), out)
			}
			t.Log(out)
		})
	}
	target := filepath.Join(c.dir, "disk")
	backUp("first backup")
	first := folderSize(target)
	backUp("backup with nothing changed")

	// One new, one deleted and some changed files, and 1 MB inside the large one.
	some := map[string]content{"new.txt": {size: 5, seed: 1, changed: -1}}
	for name, f := range files {
		if f.seed > 0 && f.seed <= uint64(count/500) {
			f.seed += uint64(count)
			some[name] = f
		}
	}
	large := files["large.bin"]
	large.changed = large.size >> 21 // in the middle
	some["large.bin"] = large
	writeAll(t, docs, some)
	maps.Copy(files, some)
	gone := filepath.Join("a19", "b4", "999.txt")
	if _, ok := files[gone]; !ok {
		t.Fatalf("there is no %s to delete", gone)
	}
	delete(files, gone)
	if err := os.Remove(filepath.Join(docs, gone)); err != nil {
		t.Fatal(err)
	}
	backUp("backup with a little changed, and pruning")
	t.Logf("RESULT backups on the disk: %s, and %s after the change", size(first), size(folderSize(target)))
	if folderSize(target) > first+first/10 {
		t.Error("a small change made the backups much bigger")
	}

	ids := idPattern.FindAllString(c.must("", "backups", "disk"), -1)
	if len(ids) != 1 {
		t.Fatalf("%d backups are left, want 1", len(ids))
	}
	removeAll(t, docs) // to make room, and so that nothing can be read from it
	timed("restore", func() { c.must("", "restore", "disk", ids[0], "restored") })
	t.Logf("RESULT peak memory of the service: %s", size(peak()))
	compareAll(t, filepath.Join(c.dir, "restored"), files)
	removeAll(t, filepath.Join(c.dir, "restored"))

	timed("restore with only the kit and kopia", func() { restoreLikeTheKit(t, c, tool, "from-kit") })
	compareAll(t, filepath.Join(c.dir, "from-kit"), files)
}

// restoreLikeTheKit types what the kit says for the official kopia tool.
func restoreLikeTheKit(t *testing.T, c cli, tool, dest string) {
	t.Helper()
	kit, err := os.ReadFile(filepath.Join(c.dir, "disk.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var commands []string
	for line := range strings.Lines(string(kit)) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "kopia ") {
			commands = append(commands, line)
		}
	}
	if len(commands) != 3 {
		t.Fatalf("the kit has %d commands for kopia, want connect, list and restore", len(commands))
	}
	state := t.TempDir()
	shell := func(line string) string {
		t.Helper()
		cmd := exec.Command("sh", "-c", line)
		if runtime.GOOS == "windows" {
			cmd = exec.Command("powershell", "-NoProfile", "-Command", line)
		}
		cmd.Dir = c.dir
		cmd.Env = append(os.Environ(),
			"PATH="+filepath.Dir(tool)+string(os.PathListSeparator)+os.Getenv("PATH"),
			"KOPIA_PASSWORD="+keyPattern.FindString(string(kit)), // typed at a prompt in real life
			"KOPIA_CHECK_FOR_UPDATES=false",
			"KOPIA_CONFIG_PATH="+filepath.Join(state, "kopia.config"),
			"KOPIA_LOG_DIR="+filepath.Join(state, "logs"),
			"KOPIA_CACHE_DIRECTORY="+filepath.Join(state, "cache"))
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", line, err, out[max(0, len(out)-4000):])
		}
		return string(out)
	}
	// kopia's cache could otherwise take as much room again as the backups.
	shell(commands[0] + " --content-cache-size-limit-mb=500")
	id := regexp.MustCompile(`\bk[0-9a-f]{32}\b`).FindString(shell(commands[1]))
	if id == "" {
		t.Fatal("no backup ID in the list")
	}
	shell(strings.NewReplacer("BACKUP-ID", id, "FOLDER", dest).Replace(commands[2]))
}

// content is a file that needn't be kept to know what is in it. Each MB is
// random, but always the same for the same seed.
type content struct {
	size    int64
	seed    uint64
	changed int64 // the number of a MB that is different, or -1
}

func (c content) chunks() iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		buf := make([]byte, min(c.size, 1<<20))
		for i := int64(0); i<<20 < c.size; i++ {
			var seed [32]byte
			copy(seed[:], fmt.Sprint(c.seed, i, i == c.changed))
			chunk := buf[:min(c.size-i<<20, 1<<20)]
			rand.NewChaCha8(seed).Read(chunk) //nolint:errcheck // never fails
			if !yield(chunk) {
				return
			}
		}
	}
}

func writeAll(t *testing.T, root string, files map[string]content) {
	t.Helper()
	for name, c := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		for chunk := range c.chunks() {
			if _, err := f.Write(chunk); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// compareAll checks that root has these files and no others.
func compareAll(t *testing.T, root string, files map[string]content) {
	t.Helper()
	found, wrong := 0, 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		found++
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if c, ok := files[name]; !ok || !c.isIn(path) {
			if wrong++; wrong <= 10 {
				t.Errorf("%s is different, or shouldn't be there", path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found != len(files) || wrong > 0 {
		t.Errorf("%d files were restored, %d of them wrong; want %d", found, wrong, len(files))
	}
}

func (c content) isIn(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	got := make([]byte, 1<<20)
	for chunk := range c.chunks() {
		if _, err := io.ReadFull(f, got[:len(chunk)]); err != nil || !bytes.Equal(got[:len(chunk)], chunk) {
			return false
		}
	}
	_, err = f.Read(got[:1])
	return errors.Is(err, io.EOF)
}

func removeAll(t *testing.T, dir string) {
	t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
}

// watchMemory returns a function that says how much memory a program has used at
// most, as far as the system tells.
func watchMemory(pid int) (peak func() int64) {
	stop, result := make(chan struct{}), make(chan int64)
	go func() {
		var most int64
		for {
			most = max(most, memoryOf(pid))
			select {
			case <-stop:
				result <- most
				return
			case <-time.After(5 * time.Second):
			}
		}
	}()
	return func() int64 { close(stop); return <-result }
}

// memoryOf returns the most memory that a running program has used, in bytes, or
// on macOS what it uses now. It returns 0 if it can't tell.
func memoryOf(pid int) int64 {
	var out []byte
	unit := int64(1 << 10)
	switch id := strconv.Itoa(pid); runtime.GOOS {
	case "linux":
		status, _ := os.ReadFile("/proc/" + id + "/status")
		_, after, _ := bytes.Cut(status, []byte("VmHWM:"))
		out, _, _ = bytes.Cut(after, []byte("kB"))
	case "windows":
		out, _ = exec.Command("powershell", "-NoProfile", "-Command", "(Get-Process -Id "+id+").PeakWorkingSet64").Output()
		unit = 1
	default:
		out, _ = exec.Command("ps", "-o", "rss=", "-p", id).Output()
	}
	n, _ := strconv.ParseInt(string(bytes.TrimSpace(out)), 10, 64)
	return n * unit
}
