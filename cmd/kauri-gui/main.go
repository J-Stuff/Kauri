// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build qt

// Command kauri-gui is a prototype of Kauri's window, to find out whether Qt 6
// Widgets through miqt is good enough. It isn't part of a release: it needs CGO
// and Qt, so it's only built with -tags qt.
//
// It talks to the service as the kauri command does, and so needs the same rights.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/api"
	"github.com/j-stuff/kauri/internal/repo"
	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"
)

// table is a read-only list with a heading for each column. Qt only asks for the
// rows it shows, so its length doesn't matter.
type table struct {
	view    *qt.QTableView
	model   *qt.QAbstractTableModel
	columns []string
	rows    int
	cell    func(row, column int) string
}

func newTable(name string, columns ...string) *table {
	t := &table{view: qt.NewQTableView2(), model: qt.NewQAbstractTableModel(), columns: columns}
	t.model.OnRowCount(func(parent *qt.QModelIndex) int {
		if parent.IsValid() {
			return 0
		}
		return t.rows
	})
	t.model.OnColumnCount(func(parent *qt.QModelIndex) int {
		if parent.IsValid() {
			return 0
		}
		return len(t.columns)
	})
	t.model.OnData(func(index *qt.QModelIndex, role int) *qt.QVariant {
		if role != int(qt.DisplayRole) || !index.IsValid() || index.Row() >= t.rows {
			return qt.NewQVariant()
		}
		return qt.NewQVariant14(t.cell(index.Row(), index.Column()))
	})
	t.model.OnHeaderData(func(super func(int, qt.Orientation, int) *qt.QVariant, section int, o qt.Orientation, role int) *qt.QVariant {
		if role != int(qt.DisplayRole) || o != qt.Horizontal || section >= len(t.columns) {
			return qt.NewQVariant()
		}
		return qt.NewQVariant14(t.columns[section])
	})
	t.view.SetModel(t.model.QAbstractItemModel)
	t.view.SetAccessibleName(name)
	t.view.SetSelectionBehavior(qt.QAbstractItemView__SelectRows)
	t.view.SetSelectionMode(qt.QAbstractItemView__SingleSelection)
	t.view.SetAlternatingRowColors(true)
	t.view.SetShowGrid(false)
	t.view.SetTabKeyNavigation(false)
	t.view.VerticalHeader().SetVisible(false)
	t.view.HorizontalHeader().SetStretchLastSection(true)
	return t
}

func (t *table) set(rows int, cell func(row, column int) string) {
	t.model.BeginResetModel()
	t.rows, t.cell = rows, cell
	t.model.EndResetModel()
	// Measures only the rows on screen.
	t.view.ResizeColumnsToContents()
}

func (t *table) selected() int {
	if i := t.view.CurrentIndex(); i.IsValid() {
		return i.Row()
	}
	return -1
}

type window struct {
	*qt.QMainWindow
	client  *api.Client
	jobs    *table
	backups *table
	run     *qt.QPushButton
	restore *qt.QPushButton

	// Only the main thread uses these.
	status     agent.Status
	repository string // whose backups are listed
	list       []repo.Backup
}

func newWindow(client *api.Client) *window {
	w := &window{QMainWindow: qt.NewQMainWindow2(), client: client}
	w.SetWindowTitle("Kauri")
	w.Resize(900, 600)

	w.jobs = newTable("Jobs", "Job", "Repository", "Schedule", "Last run", "Last good backup")
	w.backups = newTable("Backups", "Date", "Folder", "Files", "Left out", "Size")
	w.run = qt.NewQPushButton3("&Back up now")
	w.restore = qt.NewQPushButton3("&Restore…")
	refresh := qt.NewQPushButton3("Re&fresh")
	w.run.SetEnabled(false)
	w.restore.SetEnabled(false)

	panel := qt.NewQWidget2()
	box := qt.NewQVBoxLayout(panel)
	box.AddWidget(label("Jobs", w.jobs))
	box.AddWidget2(w.jobs.view.QWidget, 1)
	box.AddWidget(label("Backups in the selected job's repository", w.backups))
	box.AddWidget2(w.backups.view.QWidget, 2)
	buttons := qt.NewQHBoxLayout2()
	buttons.AddWidget(w.run.QWidget)
	buttons.AddWidget(w.restore.QWidget)
	buttons.AddStretch()
	buttons.AddWidget(refresh.QWidget)
	box.AddLayout(buttons.QLayout)
	w.SetCentralWidget(panel)
	w.StatusBar()

	w.jobs.view.SelectionModel().OnSelectionChanged(func(_, _ *qt.QItemSelection) { w.jobChanged() })
	w.backups.view.SelectionModel().OnSelectionChanged(func(_, _ *qt.QItemSelection) {
		w.restore.SetEnabled(w.backups.selected() >= 0)
	})
	w.run.OnClicked(w.backUpNow)
	w.restore.OnClicked(w.restoreSelected)
	refresh.OnClicked(w.refresh)
	return w
}

func label(text string, t *table) *qt.QWidget {
	l := qt.NewQLabel3(text)
	l.SetBuddy(t.view.QWidget) // so that screen readers connect the two
	return l.QWidget
}

// do runs work outside the main thread, and then done on it.
func do[T any](w *window, what string, work func(context.Context) (T, error), done func(T)) {
	w.StatusBar().ShowMessage(what + "…")
	go func() {
		result, err := work(context.Background())
		mainthread.Start(func() {
			w.StatusBar().ClearMessage()
			if err != nil {
				qt.QMessageBox_Warning(w.QWidget, "Kauri", what+" failed:\n\n"+err.Error())
			}
			done(result)
		})
	}()
}

func (w *window) refresh() {
	do(w, "Loading", func(ctx context.Context) (agent.Status, error) {
		return api.GetStatus.Call(ctx, w.client, api.None{})
	}, w.showStatus)
}

func (w *window) showStatus(s agent.Status) {
	w.status = s
	w.repository = ""
	w.jobs.set(len(s.Jobs), func(row, column int) string {
		j := s.Jobs[row]
		switch column {
		case 0:
			return j.Name
		case 1:
			return j.Repository
		case 2:
			return j.Schedule.String()
		case 3:
			switch {
			case j.Name == s.Running:
				return "running"
			case j.Last == nil:
				return "never"
			case j.Last.Offline:
				return "skipped: disk not connected"
			case j.Last.Error != "":
				return "failed: " + j.Last.Error
			}
			return date(j.Last.Start)
		default:
			if j.LastSuccess.IsZero() {
				return "never"
			}
			return date(j.LastSuccess)
		}
	})
	if len(s.Jobs) > 0 {
		w.jobs.view.SelectRow(0)
	}
	w.jobChanged()
}

func (w *window) jobChanged() {
	row := w.jobs.selected()
	w.run.SetEnabled(row >= 0 && w.status.Running == "")
	if row < 0 {
		return
	}
	name := w.status.Jobs[row].Repository
	if name == w.repository {
		return
	}
	w.repository = name
	w.showBackups(nil)
	do(w, "Listing the backups", func(ctx context.Context) ([]repo.Backup, error) {
		return api.ListBackups.Call(ctx, w.client, api.Name{Name: name})
	}, func(list []repo.Backup) {
		if w.repository == name { // else someone chose another job meanwhile
			w.showBackups(list)
		}
	})
}

func (w *window) showBackups(list []repo.Backup) {
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(a, b repo.Backup) int { return b.Start.Compare(a.Start) })
	w.list = list
	w.backups.set(len(list), func(row, column int) string {
		b := list[row]
		switch column {
		case 0:
			return date(b.Start)
		case 1:
			return b.Source
		case 2:
			return strconv.Itoa(b.Files)
		case 3:
			return strconv.Itoa(b.ProblemCount)
		default:
			return fmt.Sprintf("%.1f MB", float64(b.Bytes)/1e6)
		}
	})
	w.restore.SetEnabled(false)
}

func (w *window) backUpNow() {
	name := w.status.Jobs[w.jobs.selected()].Name
	w.run.SetEnabled(false)
	do(w, "Backing up "+name, func(ctx context.Context) (agent.Run, error) {
		run, err := api.RunJob.Call(ctx, w.client, api.Name{Name: name})
		if err == nil && run.Error != "" {
			err = fmt.Errorf("%s", run.Error)
		}
		return run, err
	}, func(agent.Run) { w.refresh() })
}

func (w *window) restoreSelected() {
	b, repository := w.list[w.backups.selected()], w.repository
	folder := qt.QFileDialog_GetExistingDirectory2(w.QWidget, "Restore to an empty folder")
	if folder == "" {
		return
	}
	question := fmt.Sprintf("Restore the backup of %s from %s to this folder?\n\n%s", b.Source, date(b.Start), folder)
	if qt.QMessageBox_Question(w.QWidget, "Restore", question) != qt.QMessageBox__Yes {
		return
	}
	do(w, "Restoring", func(ctx context.Context) (bool, error) {
		_, err := api.Restore.Call(ctx, w.client, api.RestoreRequest{Repository: repository, BackupID: b.ID, Folder: folder})
		return err == nil, err
	}, func(ok bool) {
		if ok {
			w.StatusBar().ShowMessage("Restored to " + folder)
		}
	})
}

func date(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }

func main() {
	address := flag.String("address", api.DefaultAddress, "the service's address")
	fake := flag.Int("fake", 0, "show this many made-up backups instead of asking the service")
	picture := flag.String("picture", "", "save a picture of the window to this file, and quit")
	scroll := flag.Bool("scroll", false, "go through the whole list of backups once")
	press := flag.Bool("press", false, "press \"Back up now\" once, a second after starting")
	flag.Parse()
	log.SetFlags(0)

	qt.NewQApplication(os.Args[:1])
	qt.QApplication_SetStyleWithStyle("Fusion")
	w := newWindow(api.NewClient(*address))
	if *fake > 0 {
		w.showFake(*fake)
	} else {
		w.refresh()
	}
	w.Show()
	if *scroll {
		row, timer := 0, qt.NewQTimer()
		timer.OnTimeout(func() {
			if row += 20; row >= w.backups.rows {
				timer.Stop()
				log.Print("scrolled")
				return
			}
			w.backups.view.SelectRow(row)
			w.backups.view.ScrollTo(w.backups.model.Index(row, 0, qt.NewQModelIndex()), qt.QAbstractItemView__EnsureVisible)
		})
		timer.Start(5)
	}
	if *press {
		time.AfterFunc(time.Second, func() { mainthread.Start(w.run.Click) })
	}
	if *picture != "" {
		time.AfterFunc(4*time.Second, func() {
			mainthread.Start(func() {
				if !w.Grab().Save(*picture) {
					log.Print("couldn't save the picture")
				}
				qt.QCoreApplication_Quit()
			})
		})
	}
	os.Exit(qt.QApplication_Exec())
}

func (w *window) showFake(n int) {
	now := time.Now()
	list := make([]repo.Backup, n)
	for i := range list {
		list[i] = repo.Backup{
			ID: fmt.Sprintf("%032x", i), Source: "/home/me/documents", Start: now.Add(-time.Duration(i) * time.Hour),
			Files: 1000 + i, Bytes: int64(i) * 12345,
		}
	}
	w.showBackups(list)
}
