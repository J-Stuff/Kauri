// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build qt

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/api"
	"github.com/j-stuff/kauri/internal/elevate"
	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/window"
)

var pictures = flag.String("pictures", "", "a folder to save pictures of each screen in")

// The tests don't need a screen. Qt needs the main thread, so they run on another.
func TestMain(m *testing.M) {
	if last := os.Args[len(os.Args)-1]; strings.HasPrefix(last, elevate.Flag) {
		os.Exit(fakeKauri(os.Args[1:len(os.Args)-1], strings.TrimPrefix(last, elevate.Flag)))
	}
	if os.Getenv("QT_QPA_PLATFORM") == "" {
		os.Setenv("QT_QPA_PLATFORM", "offscreen")
	}
	newApplication()
	qt.QGuiApplication_SetQuitOnLastWindowClosed(false)
	go func() {
		code := m.Run()
		mainthread.Start(func() { qt.QCoreApplication_ExitWithRetcode(code) })
	}()
	os.Exit(qt.QApplication_Exec())
}

var (
	longName = "accounts-and-invoices-of-the-last-ten-years-with-all-the-scans"
	day      = time.Date(2026, 3, 14, 2, 0, 0, 0, time.Local)
	jobs     = []agent.Job{
		{Name: "documents", Repository: "usb-disk", Sources: []string{"/home/kim/Documents", "/home/kim/Pictures"},
			Schedule: must(agent.ParseSchedule("daily 02:00")), Keep: repo.Retention{Daily: 7, Weekly: 4, Monthly: 12}, LastSuccess: day,
			Last: &agent.Run{Start: day, End: day.Add(4 * time.Minute)}},
		{Name: longName, Repository: "nas", Sources: []string{"/srv/" + longName}, Exclude: []string{"*.tmp"},
			Schedule: must(agent.ParseSchedule("every 6h")), LastSuccess: day.AddDate(0, 0, -1),
			Last: &agent.Run{Start: day, End: day.Add(time.Minute), Results: []agent.Result{{
				Source: "/srv/" + longName, ProblemCount: 12,
				Problems: []repo.Problem{{Path: "locked <b>file</b>.db", Message: "permission denied"}},
			}}}},
		{Name: "website", Repository: "nas", Sources: []string{"/var/www"},
			Schedule: must(agent.ParseSchedule("manual")), Last: &agent.Run{Start: day, End: day, Error: "the backup target could not be reached"}},
	}
	status = agent.Status{Jobs: jobs, Repositories: []agent.Repository{
		{Name: "usb-disk", Target: agent.Target{Path: "/media/usb/backups"}}, {Name: "nas", Target: agent.Target{Path: "/mnt/nas"}},
	}}
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// fakeKauri takes the place of the kauri command. It writes down how it was
// called in the file that KAURI_TEST_CALLS names.
func fakeKauri(args []string, channel string) int {
	w := must(elevate.Connect(channel))
	calls := must(os.OpenFile(os.Getenv("KAURI_TEST_CALLS"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600))
	must(fmt.Fprintf(calls, "%q\n", args))
	finish := func(text string, err error) int {
		if w.Finish(text, err) != nil {
			return 1
		}
		return 0
	}
	switch strings.Join(args[:min(2, len(args))], " ") {
	case "status":
		w.SetResult(elevate.Result{Status: &status})
	case "backup documents":
		return finish("Backed up /home/kim/Documents: 1200 files, 3.4 GB, backup k1\n", nil)
	case "backup website":
		<-w.Context().Done()
		time.Sleep(200 * time.Millisecond) // to clean up
		must(fmt.Fprintln(calls, "cleaned up"))
		return finish("", elevate.ErrStopped)
	case "repo create":
		if err := w.SendKit(agent.Kit{Text: "the kit"}); err != nil {
			return 1
		}
		fallthrough
	case "repo confirm":
		for problem := ""; ; problem = "that isn't group 3 of the recovery key" {
			text, err := w.AskKitGroup(3, problem)
			if err != nil {
				return finish("", err)
			}
			if text == "K4UR" {
				return finish("Repository is ready to use.\n", nil)
			}
		}
	case "job set":
		if slices.Contains(args, "--repo=unconfirmed") {
			return finish("", agent.ErrNotConfirmed)
		}
	default: // the backups of a repository or kit, or a restore
		if slices.Contains(args, "k2") {
			return finish("Restored.\n", nil)
		}
		if os.Getenv(testMemory) == "1" {
			w.SetResult(elevate.Result{Backups: manyBackups()})
			break
		}
		w.SetResult(elevate.Result{Backups: []repo.Backup{
			{ID: "k1", Source: "/home/kim/Documents", Start: day, Files: 1190, Bytes: 3_300_000_000},
			{ID: "k2", Source: "/home/kim/Documents", Start: day.AddDate(0, 0, 1), Files: 1200, Bytes: 3_400_000_000, ProblemCount: 2},
			{ID: "k0", Source: "/srv/" + longName + "/" + longName, Start: day.AddDate(0, 0, -1), Files: 7, Bytes: 512},
		}})
	}
	return finish("", nil)
}

// fakeService is the service, for someone in the group.
type fakeService struct {
	mu       sync.Mutex // guards what follows
	overview agent.Overview
	err      error
	refuse   error
	asked    []string
}

func (f *fakeService) Overview(context.Context) (agent.Overview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.overview, f.err
}

func (f *fakeService) AskToRun(_ context.Context, job string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, job)
	return f.refuse
}

// gui is a window under test.
type gui struct {
	t     *testing.T
	app   *app
	calls string
}

func open(t *testing.T, s service) *gui {
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("KAURI_TEST_CALLS", calls)
	g := openWith(t, must(os.Executable()), api.DefaultAddress, s)
	g.calls = calls
	return g
}

func openWith(t *testing.T, kauri, address string, s service) *gui {
	g := &gui{t: t}
	mainthread.Wait(func() {
		g.app = newApp(elevate.Runner{Program: kauri, Plain: true}, address, s)
		g.app.refresh()
		g.app.Show()
	})
	t.Cleanup(func() {
		mainthread.Wait(func() {
			g.app.timer.Stop()
			g.app.Hide()
		})
	})
	return g
}

// await waits until ok, which runs on the main thread.
func (g *gui) await(what string, ok func() bool) {
	g.t.Helper()
	for range 1000 {
		if mainthread.Wait2(ok) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	mainthread.Wait(func() { g.t.Errorf("the screen says:\n%s", strings.Join(texts(front(g)), "\n")) })
	g.t.Fatalf("waited too long for %s", what)
}

// front is the window that someone can use now.
func front(g *gui) *qt.QWidget {
	if w := qt.QApplication_ActiveModalWidget(); w != nil {
		return w
	}
	return g.app.QWidget
}

func each(w *qt.QObject, do func(*qt.QObject)) {
	for _, child := range w.Children() {
		if child.Inherits("QWidget") && !qt.UnsafeNewQWidget(child.UnsafePointer()).IsVisible() {
			continue
		}
		do(child)
		if !child.Inherits("QDialog") { // that's another window
			each(child, do)
		}
	}
}

func texts(w *qt.QWidget) (list []string) {
	each(w.QObject, func(o *qt.QObject) {
		if o.Inherits("QLabel") {
			list = append(list, qt.UnsafeNewQLabel(o.UnsafePointer()).Text())
		}
	})
	return list
}

// says waits until the front window says something.
func (g *gui) says(text string) {
	g.t.Helper()
	g.await(fmt.Sprintf("%q", text), func() bool { return strings.Contains(strings.Join(texts(front(g)), "\n"), text) })
}

// press waits for a button in the front window that can be used, and clicks it.
func (g *gui) press(text string) {
	g.t.Helper()
	g.await("the button "+text, func() bool {
		var found *qt.QAbstractButton
		each(front(g).QObject, func(o *qt.QObject) {
			if !o.Inherits("QAbstractButton") {
				return
			}
			b := qt.UnsafeNewQAbstractButton(o.UnsafePointer())
			if b.IsEnabled() && strings.TrimSuffix(strings.ReplaceAll(b.Text(), "&", ""), "…") == text {
				found = b
			}
		})
		if found != nil {
			found.Click()
		}
		return found != nil
	})
}

// fill types into the field with this name for screen readers.
func (g *gui) fill(name, text string) {
	g.t.Helper()
	g.await("the field "+name, func() bool {
		var found *qt.QLineEdit
		each(front(g).QObject, func(o *qt.QObject) {
			if o.Inherits("QLineEdit") {
				if f := qt.UnsafeNewQLineEdit(o.UnsafePointer()); f.AccessibleName() == name && f.IsEnabled() {
					found = f
				}
			}
		})
		if found != nil {
			found.SetText(text)
		}
		return found != nil
	})
}

// picture checks that all text in the front window can be read, and saves what it
// looks like for people to look at.
func (g *gui) picture(name string) {
	g.t.Helper()
	time.Sleep(50 * time.Millisecond) // for the layout
	mainthread.Wait(func() {
		each(front(g).QObject, func(o *qt.QObject) {
			if !o.Inherits("QLabel") {
				return
			}
			if l := qt.UnsafeNewQLabel(o.UnsafePointer()); l.WordWrap() && l.Height() < l.HeightForWidth(l.Width()) {
				g.t.Errorf("%s: this text is cut off: %s", name, l.Text())
			}
		})
	})
	if *pictures == "" {
		return
	}
	light := mainthread.Wait2(func() *qt.QPalette { return qt.QGuiApplication_Palette() })
	for mode, palette := range map[string]*qt.QPalette{"": light, "-dark": darkPalette()} {
		mainthread.Wait(func() { qt.QApplication_SetPalette(palette) })
		time.Sleep(100 * time.Millisecond) // for Qt to paint it
		mainthread.Wait(func() {
			if !front(g).Grab().Save(filepath.Join(*pictures, name+mode+".png")) {
				g.t.Errorf("couldn't save the picture %s", name)
			}
		})
	}
	mainthread.Wait(func() { qt.QApplication_SetPalette(light) })
}

func darkPalette() *qt.QPalette {
	dark := qt.NewQColor3(45, 45, 45)
	return qt.NewQPalette4(dark, dark)
}

// called waits until the kauri command was called n times, and returns how.
func (g *gui) called(n int) []string {
	g.t.Helper()
	var lines []string
	g.await(fmt.Sprintf("%d commands", n), func() bool {
		text, _ := os.ReadFile(g.calls)
		lines = strings.Split(strings.TrimSpace(string(text)), "\n")
		return len(text) > 0 && len(lines) >= n
	})
	return lines
}

func (g *gui) idle() {
	g.t.Helper()
	g.await("the end of the command", func() bool { return qt.QApplication_ActiveModalWidget() == nil })
}

func TestOverview(t *testing.T) {
	s := &fakeService{overview: status.Overview()}
	g := open(t, s)
	g.says("2 jobs need attention.")
	mainthread.Wait(func() {
		if a := g.app; a.jobs.RowCount() != 3 || a.jobs.Item(0, 0).Text() != "documents" || a.jobs.Item(0, 1).Text() != "Good" ||
			!strings.HasPrefix(a.jobs.Item(2, 1).Text(), "Failed") || a.jobs.Item(1, 0).Text() != longName {
			t.Error("the list of jobs is wrong")
		}
	})
	g.picture("overview")

	g.press("Back up now")
	g.await("the request", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return slices.Equal(s.asked, []string{"documents"})
	})
	s.mu.Lock()
	s.overview.Jobs[0].Running = time.Now()
	s.mu.Unlock()
	mainthread.Wait(g.app.refresh)
	g.await("the backup to run", func() bool { return strings.HasPrefix(g.app.jobs.Item(0, 1).Text(), "Running") })
	mainthread.Wait(func() {
		if g.app.backUp.IsEnabled() {
			t.Error("a job that is running can be started again")
		}
		g.app.jobs.SelectRow(1)
	})
	g.picture("overview-running")
	g.press("Details")
	g.says("locked <b>file</b>.db: permission denied")
	g.picture("details")
	g.press("Close")
	g.idle()
}

func TestRefusedBackup(t *testing.T) {
	g := open(t, &fakeService{overview: status.Overview(), refuse: agent.ErrKeepsTooFew})
	g.says("attention")
	g.press("Back up now")
	g.says("Only an administrator can run this job by hand")
	g.picture("refused")
	g.press("Back up as administrator")
	g.says("1200 files")
	g.picture("backed-up")
	g.press("OK")
	g.idle()
	if got := g.called(1); got[0] != `["backup" "documents"]` {
		t.Errorf("ran %s", got)
	}
}

func TestStop(t *testing.T) {
	g := open(t, &fakeService{overview: status.Overview(), refuse: errors.New("no")})
	g.says("attention")
	mainthread.Wait(func() { g.app.jobs.SelectRow(2) })
	g.press("Back up now")
	g.press("Back up as administrator")
	g.says("Backing up website")
	g.picture("busy")
	g.press("Stop")
	g.says("Stopping…") // and not gone, because the command isn't either
	g.idle()
	if got := g.called(2); got[1] != "cleaned up" {
		t.Errorf("ran %s", got)
	}
}

func TestTrouble(t *testing.T) {
	g := open(t, &fakeService{err: api.ErrNoService})
	g.says("Kauri can't show your backups yet.")
	g.picture("trouble")
	mainthread.Wait(func() {
		g.app.showTrouble(window.Trouble{
			Why:      "Only administrators can see the jobs, because this computer has no group named kauri yet. To make it and become a member:",
			Commands: "sudo groupadd --system kauri\nsudo usermod --append --groups kauri kim\nsudo systemctl restart kauri",
			After:    "Then log out and in again. Members can see the jobs and start backups, but not restore or change anything.",
		})
	})
	g.picture("trouble-no-group")
	g.press("Show the jobs as administrator")
	g.says("2 jobs need attention.")
	g.idle()
	g.picture("as-administrator")
	mainthread.Wait(g.app.refresh)
	time.Sleep(100 * time.Millisecond)
	g.says("This is how it was at") // and not the trouble again
	g.press("Refresh")
	g.called(2)
	g.idle()
}

func TestRestore(t *testing.T) {
	g := open(t, &fakeService{overview: status.Overview()})
	g.says("attention")
	g.press("Restore files")
	g.says("Restore files from usb-disk")
	g.picture("restore")
	folder := filepath.Join(must(filepath.EvalSymlinks(t.TempDir())), "restored") // as the command names it
	g.fill("Folder to restore to", folder)
	g.press("Restore")
	g.says("The files are in " + folder)
	g.picture("restored")
	g.press("Close")
	g.press("Close")
	g.idle()
	// The newest is chosen, and nothing is replaced.
	want := []string{`["backups" "usb-disk"]`, fmt.Sprintf(`["restore" "usb-disk" "k2" %q]`, folder)}
	if got := g.called(2); !slices.Equal(got, want) {
		t.Errorf("ran %s, want %s", got, want)
	}
}

func TestRestoreWithKit(t *testing.T) {
	a := must(agent.New(t.TempDir()))
	disk, moved := t.TempDir(), t.TempDir()
	kit := must(a.CreateRepository(t.Context(), "disk", agent.Target{Path: disk}, agent.Credentials{}))
	file := filepath.Join(t.TempDir(), "kit.txt")
	if err := os.WriteFile(file, []byte(kit.Text), 0o600); err != nil {
		t.Fatal(err)
	}
	g := open(t, &fakeService{overview: status.Overview()})
	g.press("Restore with a recovery kit")
	g.says("This works on any computer")
	g.press("Show the backups")
	g.says("Choose the recovery kit first")
	g.press("OK")
	g.fill("Recovery kit", file)
	g.press("Show the backups")
	g.called(1)
	g.says("This works on any computer")
	g.picture("restore-kit")
	g.fill("Folder", moved)
	g.press("Show the backups")
	g.called(2)
	g.says("This works on any computer")
	folder := filepath.Join(must(filepath.EvalSymlinks(t.TempDir())), "restored") // as the command names it
	g.fill("Folder to restore to", folder)
	g.press("Restore")
	g.says("The files are in")
	g.press("Close")
	g.press("Close")
	g.idle()
	want := []string{
		fmt.Sprintf(`["restore" %q %q]`, "--kit="+file, "--path="+disk),
		fmt.Sprintf(`["restore" %q %q]`, "--kit="+file, "--path="+moved),
		fmt.Sprintf(`["restore" %q %q "k2" %q]`, "--kit="+file, "--path="+moved, folder),
	}
	if got := g.called(3); !slices.Equal(got, want) {
		t.Errorf("ran %s, want %s", got, want)
	}
}

func TestSetup(t *testing.T) {
	g := open(t, &fakeService{})
	g.says("Nothing is being backed up yet.")
	g.picture("empty")
	var s *setup
	mainthread.Wait(func() {
		s = newSetupDialog(g.app)
		s.Open()
	})
	disk, docs, file := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "kit.txt")
	mainthread.Wait(func() { s.place.kind.SetCurrentIndex(1) })
	g.fill("Bucket", "Our.Backups")
	g.picture("setup-s3")
	mainthread.Wait(func() { s.place.kind.SetCurrentIndex(0) })
	g.fill("Folder", disk)
	g.fill("Name of the place", "usb-disk")
	g.picture("setup-where")
	g.fill("Where to save the recovery kit", file)
	g.press("Next")
	g.says("type group 3 of its recovery key")
	if got, err := os.ReadFile(file); err != nil || string(got) != "the kit" {
		t.Errorf("the kit isn't saved before it has to be confirmed: %q, %v", got, err)
	}
	g.picture("kit")
	g.fill("Group 3 of the recovery key", "nope")
	g.press("Confirm")
	g.says("That isn't group 3")
	g.picture("kit-wrong")
	g.fill("Group 3 of the recovery key", "K4UR")
	g.press("Confirm")
	g.says("What should be backed up to usb-disk?")
	g.press("Set up")
	g.says("can't be a name")
	g.press("OK")
	mainthread.Wait(func() { s.addFolder(docs) })
	g.fill("Name of the job", "documents")
	g.picture("setup-what")
	g.press("Set up")
	g.says("The backup documents is ready.")
	g.press("Later")
	g.idle()
	want := []string{
		fmt.Sprintf(`["repo" "create" %q "usb-disk"]`, "--path="+disk),
		fmt.Sprintf(`["job" "set" "--new" "--repo=usb-disk" "--schedule=daily 12:00" %q "--keep-daily=7" "--keep-weekly=4" "--keep-monthly=12" "documents"]`, "--source="+docs),
	}
	if got := g.called(2); !slices.Equal(got, want) {
		t.Errorf("ran %s, want %s", got, want)
	}
}

// TestSetupConfirmLater checks that putting off the recovery key doesn't get
// around it.
func TestSetupConfirmLater(t *testing.T) {
	g := open(t, &fakeService{})
	g.says("Nothing is being backed up yet.")
	g.press("Set up a backup")
	g.fill("Folder", t.TempDir())
	g.fill("Name of the place", "disk")
	g.fill("Where to save the recovery kit", filepath.Join(t.TempDir(), "kit.txt"))
	g.press("Next")
	g.says("type group 3")
	g.press("Later")
	g.says("Kauri won't make backups in disk until")
	g.picture("kit-later")
	g.press("Confirm the kit")
	g.fill("Group 3 of the recovery key", "K4UR")
	g.press("Confirm")
	g.says("What should be backed up to disk?")
	g.press("Cancel")
	g.idle()
	if got := g.called(2); got[1] != `["repo" "confirm" "disk"]` {
		t.Errorf("ran %s", got)
	}
}

// TestRealCommand uses the real kauri command and service, from the first
// repository to a restored file.
func TestRealCommand(t *testing.T) {
	base, kauri, address := t.TempDir(), filepath.Join(t.TempDir(), "kauri.exe"), fmt.Sprintf(`\\.\pipe\kauri-test-%d`, os.Getpid())
	if runtime.GOOS != "windows" {
		// t.TempDir is too long for a socket's address on macOS.
		base = must(os.MkdirTemp("/tmp", "kauri"))
		t.Cleanup(func() { os.RemoveAll(base) })
		address = filepath.Join(base, "run", "kauri.sock")
	}
	build := exec.Command("go", "build", "-o", kauri, "../kauri")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	service := exec.Command(kauri, "service", "run", "--state="+filepath.Join(base, "state"), "--address="+address)
	if err := service.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = service.Process.Kill()
		_ = service.Wait()
	})
	for range 500 {
		if _, err := api.GetStatus.Call(t.Context(), api.NewClient(address), api.None{}); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	disk, docs, kit := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "kit.txt")
	if err := os.WriteFile(filepath.Join(docs, "f.txt"), []byte("version 1"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := openWith(t, kauri, address, members{api.NewMembersClient(address)})
	g.says("Kauri can't show your backups yet.") // without a group
	var s *setup
	mainthread.Wait(func() {
		s = newSetupDialog(g.app)
		s.Open()
	})
	g.fill("Folder", disk)
	g.fill("Name of the place", "disk")
	g.fill("Where to save the recovery kit", kit)
	g.press("Next")
	g.says("of its recovery key")
	question := mainthread.Wait2(func() string { return strings.Join(texts(front(g)), "\n") })
	group := must(strconv.Atoi(regexp.MustCompile(`group (\d)`).FindStringSubmatch(question)[1]))
	key := regexp.MustCompile(`\b([0-9A-Z]{4}-){7}[0-9A-Z]{4}\b`).FindString(string(must(os.ReadFile(kit))))
	g.fill(fmt.Sprintf("Group %d of the recovery key", group), strings.Split(key, "-")[group-1])
	g.press("Confirm")
	// Where the folder is on the system's own disk, a warning about that comes first.
	const heading, warning = "What should be backed up to disk?", "is on the same disk as the system"
	says := func(text string) bool { return strings.Contains(strings.Join(texts(front(g)), "\n"), text) }
	g.await("the second page", func() bool { return says(heading) || says(warning) })
	if mainthread.Wait2(func() bool { return says(warning) }) {
		g.press("OK")
	}
	g.says(heading)
	mainthread.Wait(func() { s.addFolder(docs) })
	g.fill("Name of the job", "docs")
	g.press("Set up")
	g.says("The backup docs is ready.")
	g.press("Back up now")
	g.says("1 files")
	g.press("OK")
	g.press("Show the jobs as administrator")
	g.says("All backups are good.")
	g.press("Restore files")
	folder := filepath.Join(t.TempDir(), "restored")
	g.says("Restore files from disk")
	g.fill("Folder to restore to", folder)
	g.press("Restore")
	g.says("The files are in")
	if got, err := os.ReadFile(filepath.Join(folder, "f.txt")); err != nil || string(got) != "version 1" {
		t.Errorf("restored %q, %v", got, err)
	}
	g.press("Close")
	g.press("Close")
	g.idle()
}
