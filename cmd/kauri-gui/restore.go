// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build qt

package main

import (
	"context"
	"os"
	"slices"
	"strings"
	"time"

	qt "github.com/mappu/miqt/qt6"

	"github.com/j-stuff/kauri/internal/elevate"
	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/window"
)

// restoreDialog restores a backup from a repository or with a recovery kit.
type restoreDialog struct {
	*qt.QDialog
	app    *app
	source window.Source // of list

	// Only with a kit.
	kit   *qt.QLineEdit
	place *placeForm
	find  *qt.QPushButton

	list      []repo.Backup // the newest first
	backups   table
	folder    *qt.QLineEdit
	overwrite *qt.QCheckBox
	start     *qt.QPushButton
}

// newRestore starts restoring from a repository, or with a kit if the source
// has none.
func (a *app) newRestore(source window.Source) {
	if source.Repository == "" {
		newRestoreDialog(a, source).Open()
		return
	}
	a.listBackups(a.QWidget, source, func(list []repo.Backup) {
		d := newRestoreDialog(a, source)
		d.show(source, list)
		d.Open()
		d.backups.SetFocus()
	})
}

func (a *app) listBackups(parent *qt.QWidget, source window.Source, then func([]repo.Backup)) {
	args, err := window.ListBackups(source)
	if err != nil {
		tell(parent, qt.QMessageBox__Information, window.Sentence(err))
		return
	}
	a.run(parent, "Looking for backups…", answers(source.Place), args, func(r elevate.Result, err error) {
		if err != nil {
			fail(parent, "Kauri couldn't look at the backups.", err)
			return
		}
		slices.SortStableFunc(r.Backups, func(x, y repo.Backup) int { return y.Start.Compare(x.Start) })
		then(r.Backups)
	})
}

// answers gives a command only what is needed to log in to a place.
func answers(p window.Place) elevate.Hooks {
	return elevate.Hooks{Answer: func(_ context.Context, q elevate.Asked) (string, error) { return p.Answer(q.Question) }}
}

func newRestoreDialog(a *app, source window.Source) *restoreDialog {
	d := &restoreDialog{QDialog: qt.NewQDialog(a.QWidget), app: a, source: source}
	d.SetAttribute(qt.WA_DeleteOnClose)
	d.SetWindowTitle("Restore files")
	d.Resize(720, 480)
	box := qt.NewQVBoxLayout(d.QWidget)

	if source.Repository != "" {
		box.AddWidget(newHeading("Restore files from " + source.Repository).QWidget)
	} else {
		box.AddWidget(newHeading("Restore with a recovery kit").QWidget)
		box.AddWidget(newLabel("This works on any computer, as long as it can reach the backups. Choose the recovery kit, and check where the backups are now.").QWidget)
		d.addKit(box)
	}

	d.backups = newTable("Backups", 1, "Date", "Folder that was backed up", "Files", "Size")
	d.backups.OnItemSelectionChanged(d.selectionChanged)
	box.AddWidget2(d.backups.QWidget, 1)

	form := qt.NewQFormLayout2()
	form.SetFieldGrowthPolicy(qt.QFormLayout__AllNonFixedFieldsGrow)
	var row *qt.QWidget
	d.folder, row = newPathField("Folder to restore to", chooseFolder(d.QWidget, "Choose where to put the restored files"))
	if home, err := os.UserHomeDir(); err == nil {
		d.folder.SetText(window.RestoreFolder(home, time.Now()))
	}
	label := qt.NewQLabel3("Restore &to:")
	label.SetBuddy(d.folder.QWidget)
	form.AddRow(label.QWidget, row)
	d.overwrite = qt.NewQCheckBox3("Re&place files that are already in that folder")
	form.AddRow3("", d.overwrite.QWidget)
	box.AddLayout(form.QLayout)

	d.start = newButton("&Restore", d.restore)
	d.start.SetDefault(true)
	box.AddLayout(newButtons(nil, []*qt.QPushButton{d.start, newButton("Close", d.Reject)}).QLayout)
	d.selectionChanged()
	return d
}

// addKit adds what is needed to find the backups of a kit.
func (d *restoreDialog) addKit(box *qt.QVBoxLayout) {
	// A list that belongs to something else than what is filled in would be
	// misleading.
	changed := func() {
		if len(d.list) > 0 {
			d.show(window.Source{}, nil)
		}
	}
	d.place = newPlaceForm(changed)
	var row *qt.QWidget
	d.kit, row = newPathField("Recovery kit", chooseFile(d.QWidget, "Choose the recovery kit"))
	label := qt.NewQLabel3("Reco&very kit:")
	label.SetBuddy(d.kit.QWidget)
	d.place.form.InsertRow(0, label.QWidget, row)
	d.kit.OnTextChanged(func(path string) {
		changed()
		if place, err := window.OpenKit(path); err == nil {
			d.place.set(place)
		}
	})
	d.find = newButton("&Show the backups…", func() {
		kit := strings.TrimSpace(d.kit.Text())
		if kit != "" {
			if _, err := window.OpenKit(kit); err != nil {
				tell(d.QWidget, qt.QMessageBox__Warning, "This recovery kit can't be used.\n\n"+window.Sentence(err))
				return
			}
		}
		source := window.Source{KitFile: kit, Place: d.place.place()}
		d.app.listBackups(d.QWidget, source, func(list []repo.Backup) {
			d.show(source, list)
			d.backups.SetFocus()
			if len(list) == 0 {
				tell(d.QWidget, qt.QMessageBox__Information, "The recovery kit works, but there are no backups yet.")
			}
		})
	})
	box.AddWidget(d.place.QWidget)
	box.AddLayout(newButtons(nil, []*qt.QPushButton{d.find}).QLayout)
}

func (d *restoreDialog) show(source window.Source, list []repo.Backup) {
	d.source, d.list = source, list
	var rows [][]string
	locale := qt.NewQLocale()
	for _, b := range list {
		size := locale.FormattedDataSize3(b.Bytes, 1, qt.QLocale__DataSizeSIFormat)
		rows = append(rows, []string{window.Date(b.Start), window.Show(b.Source), window.Files(b), size})
	}
	d.backups.fill(rows, nil, 0)
	if len(list) > 0 {
		d.backups.SelectRow(0)
	}
	d.selectionChanged()
}

func (d *restoreDialog) selectionChanged() { d.start.SetEnabled(d.backups.selected() >= 0) }

func (d *restoreDialog) restore() {
	i := d.backups.selected()
	if i < 0 {
		return
	}
	folder := d.folder.Text()
	args, err := window.Restore(d.source, d.list[i].ID, folder, d.overwrite.IsChecked())
	if err != nil {
		tell(d.QWidget, qt.QMessageBox__Information, window.Sentence(err))
		return
	}
	d.app.run(d.QWidget, "Restoring the files…", answers(d.source.Place), args, func(r elevate.Result, err error) {
		if err != nil {
			fail(d.QWidget, strings.TrimSpace("Not everything was restored.\n\n"+r.Text), err)
			return
		}
		ask(d.QWidget, qt.QMessageBox__Information, "The files are in "+window.Show(folder)+".",
			choice{"&Open the folder", func() { openPath(folder) }}, choice{"Close", nil})
	})
}

// openPath opens a file or folder in the program that the system has for it.
func openPath(path string) { qt.QDesktopServices_OpenUrl(qt.QUrl_FromLocalFile(path)) }
