// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build qt

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/elevate"
	"github.com/j-stuff/kauri/internal/window"
)

// setup makes a backup job, and first a repository if needed. Each of them is a
// page, and a command that an administrator approves.
type setup struct {
	*qt.QDialog
	app   *app
	pages *qt.QStackedWidget

	// Where the backups go.
	known    *qt.QRadioButton // a repository that Kauri already uses
	existing *qt.QComboBox
	place    *placeForm
	name     *qt.QLineEdit
	kit      *qt.QLineEdit

	// What to back up.
	repository string // chosen on the first page
	heading    *qt.QLabel
	folders    *qt.QListWidget
	job        *qt.QLineEdit
	when       *qt.QComboBox
	at         *qt.QTimeEdit
	hours      *qt.QSpinBox
	keep       *qt.QComboBox
}

func (a *app) newSetup() { newSetupDialog(a).Open() }

func newSetupDialog(a *app) *setup {
	s := &setup{QDialog: qt.NewQDialog(a.QWidget), app: a}
	s.SetAttribute(qt.WA_DeleteOnClose)
	s.SetWindowTitle("Set up a backup")
	s.SetMinimumWidth(600)
	s.pages = qt.NewQStackedWidget2()
	s.pages.AddWidget(s.newWhere())
	s.pages.AddWidget(s.newWhat())
	qt.NewQVBoxLayout(s.QWidget).AddWidget(s.pages.QWidget)
	return s
}

func (s *setup) newWhere() *qt.QWidget {
	page := qt.NewQWidget2()
	box := qt.NewQVBoxLayout(page)
	box.SetContentsMargins(0, 0, 0, 0)
	box.AddWidget(newHeading("Where should the backups go?").QWidget)

	s.known = qt.NewQRadioButton3("A place that &Kauri already uses")
	fresh := qt.NewQRadioButton3("A &new place")
	s.existing = qt.NewQComboBox2()
	s.existing.SetAccessibleName("Name of the place that Kauri already uses")
	// Someone who isn't shown the jobs may still know a name.
	s.existing.SetEditable(true)
	var names []string
	for _, r := range s.app.rows {
		if !slices.Contains(names, r.Repository) {
			names = append(names, r.Repository)
			s.existing.AddItem(r.Repository)
		}
	}
	box.AddWidget(s.known.QWidget)
	box.AddWidget(indent(s.existing.QWidget))
	box.AddWidget(fresh.QWidget)

	s.place = newPlaceForm(func() { s.suggest() })
	s.name = newField("Name of the place")
	s.place.form.AddRow3("Na&me:", s.name.QWidget)
	var row *qt.QWidget
	s.kit, row = newPathField("Where to save the recovery kit", func(current string) string {
		return qt.QFileDialog_GetSaveFileName4(s.QWidget, "Save the recovery kit", current, "Text files (*.txt)")
	})
	label := qt.NewQLabel3("Sa&ve recovery kit to:")
	label.SetBuddy(s.kit.QWidget)
	s.place.form.AddRow(label.QWidget, row)
	s.name.OnTextChanged(func(string) { s.suggestKit() })
	s.place.form.AddRowWithWidget(newLabel("Kauri encrypts the backups. The recovery kit has the key, and is the only way to read them " +
		"if this computer is lost. You'll be asked to print it or copy it to another place, and to confirm that you can read it.").QWidget)
	newPlace := indent(s.place.QWidget)
	box.AddWidget(newPlace)
	box.AddStretch()

	s.known.OnToggled(func(on bool) {
		s.existing.SetEnabled(on)
		newPlace.SetEnabled(!on)
	})
	s.known.SetChecked(true) // so that the next lines are a change
	s.known.SetChecked(len(names) > 0)
	fresh.SetChecked(len(names) == 0)
	s.suggest()

	next := newButton("&Next…", s.next)
	next.SetDefault(true)
	box.AddLayout(newButtons(nil, []*qt.QPushButton{next, newButton("Cancel", s.Reject)}).QLayout)
	return page
}

// indent shows that a widget belongs to the choice above it.
func indent(w *qt.QWidget) *qt.QWidget {
	outer := qt.NewQWidget2()
	box := qt.NewQVBoxLayout(outer)
	box.SetContentsMargins(24, 0, 0, 0)
	box.AddWidget(w)
	return outer
}

// suggest fills in a name until someone types their own.
func (s *setup) suggest() {
	if s.name == nil || s.name.IsModified() {
		return
	}
	place := s.place.place()
	name := window.SuggestName(place.Path, "backups")
	if place.S3 != nil {
		name = window.SuggestName(place.S3.Bucket, "backups")
	}
	s.name.SetText(name)
	s.suggestKit()
}

// suggestKit names the kit after the place until someone chooses another file.
func (s *setup) suggestKit() {
	folder := qt.QStandardPaths_WritableLocation(qt.QStandardPaths__DocumentsLocation)
	if current := s.kit.Text(); current != "" {
		if s.kit.IsModified() || !strings.HasPrefix(filepath.Base(current), "Kauri recovery kit ") {
			return
		}
		folder = filepath.Dir(current)
	}
	s.kit.SetText(nativePath(filepath.Join(folder, "Kauri recovery kit "+s.name.Text()+".txt")))
}

func (s *setup) next() {
	if s.known.IsChecked() {
		name := strings.TrimSpace(s.existing.CurrentText())
		if err := agent.CheckName(name); err != nil {
			tell(s.QWidget, qt.QMessageBox__Information, window.Sentence(err))
			return
		}
		s.askWhat(name)
		return
	}
	s.createRepository(s.name.Text(), s.place.place(), s.kit.Text())
}

func (s *setup) createRepository(name string, place window.Place, kitPath string) {
	args, err := window.CreateRepository(name, place)
	var file *window.KitFile
	if err == nil {
		file, err = window.NewKitFile(kitPath, place)
	}
	if err != nil {
		tell(s.QWidget, qt.QMessageBox__Information, window.Sentence(err))
		return
	}
	made, warning := false, ""
	hooks := s.kitHooks(file, place, func(kit agent.Kit) { made, warning = true, kit.Warning })
	s.app.run(s.QWidget, "Preparing the place for the backups…", hooks, args, func(_ elevate.Result, err error) {
		closed := file.Close()
		if made {
			// It can't be made again, whatever went wrong after that.
			s.existing.SetEditText(name)
			s.known.SetChecked(true)
		}
		switch {
		case !made:
			if err == nil {
				err = errors.New("the kauri command didn't send a recovery kit")
			}
			fail(s.QWidget, "The place for the backups wasn't made.", err)
		case !file.Saved() || closed != nil:
			if err == nil || errors.Is(err, elevate.ErrStopped) {
				err = errors.Join(errors.New("the recovery kit wasn't saved"), closed)
			}
			s.confirmLater(name, window.Sentence(err)+"\n\n")
		case err != nil:
			problem := ""
			if !errors.Is(err, elevate.ErrStopped) {
				problem = window.Sentence(err) + "\n\n"
			}
			s.confirmLater(name, problem)
		default:
			s.askWhat(name)
			if warning != "" {
				tell(s.QWidget, qt.QMessageBox__Warning, window.Show(warning))
			}
		}
	})
}

// kitHooks saves a recovery kit in file, and has it confirmed.
func (s *setup) kitHooks(file *window.KitFile, place window.Place, got func(agent.Kit)) elevate.Hooks {
	return elevate.Hooks{
		Kit: func(kit agent.Kit) error {
			got(kit)
			return file.Save(kit)
		},
		Answer: func(ctx context.Context, q elevate.Asked) (string, error) {
			if q.Question == elevate.KitGroup {
				return askKitGroup(ctx, file.Path(), q)
			}
			return place.Answer(q.Question)
		},
	}
}

// confirmLater is for a repository that can't be used until someone has shown
// that they can read its recovery kit.
func (s *setup) confirmLater(name, problem string) {
	ask(s.QWidget, qt.QMessageBox__Warning, problem+"Kauri won't make backups in "+name+" until you have confirmed its recovery kit. "+
		"Without the kit, nobody could read them if this computer were lost.",
		choice{"&Confirm the kit…", func() { s.confirmKit(name, "") }},
		choice{"&Save the kit again…", func() { s.saveKit(name) }},
		choice{"Later", nil})
}

func (s *setup) confirmKit(name, path string) {
	hooks := elevate.Hooks{Answer: func(ctx context.Context, q elevate.Asked) (string, error) {
		if q.Question != elevate.KitGroup {
			return "", fmt.Errorf("the kauri command asked something unexpected: %s", q.Question)
		}
		return askKitGroup(ctx, path, q)
	}}
	s.app.run(s.QWidget, "Confirming the recovery kit…", hooks, []string{"repo", "confirm", name}, func(_ elevate.Result, err error) {
		if err != nil {
			fail(s.QWidget, "The recovery kit isn't confirmed.", err)
			return
		}
		s.askWhat(name)
	})
}

func (s *setup) saveKit(name string) {
	path := qt.QFileDialog_GetSaveFileName4(s.QWidget, "Save the recovery kit", s.kit.Text(), "Text files (*.txt)")
	if path == "" {
		return
	}
	// The place isn't known here, except when it was just made.
	file, err := window.NewKitFile(nativePath(path), window.Place{})
	if err != nil {
		tell(s.QWidget, qt.QMessageBox__Information, window.Sentence(err))
		return
	}
	hooks := s.kitHooks(file, window.Place{}, func(agent.Kit) {})
	s.app.run(s.QWidget, "Saving the recovery kit…", hooks, []string{"repo", "kit", name}, func(_ elevate.Result, err error) {
		if err = errors.Join(err, file.Close()); err == nil && !file.Saved() {
			err = errors.New("the kauri command didn't send a recovery kit")
		}
		if err != nil {
			fail(s.QWidget, "The recovery kit wasn't saved.", err)
			return
		}
		s.confirmKit(name, file.Path())
	})
}

func (s *setup) newWhat() *qt.QWidget {
	page := qt.NewQWidget2()
	box := qt.NewQVBoxLayout(page)
	box.SetContentsMargins(0, 0, 0, 0)
	s.heading = newHeading("")
	box.AddWidget(s.heading.QWidget)

	s.folders = qt.NewQListWidget2()
	s.folders.SetAccessibleName("Folders to back up")
	add := newButton("&Add a folder…", func() {
		home, _ := os.UserHomeDir()
		if folder := chooseFolder(s.QWidget, "Choose a folder to back up")(home); folder != "" {
			s.addFolder(nativePath(folder))
		}
	})
	remove := newButton("&Remove", func() {
		if i := s.folders.CurrentRow(); i >= 0 {
			s.folders.TakeItem(i).Delete()
		}
	})
	remove.SetEnabled(false)
	s.folders.OnCurrentRowChanged(func(row int) { remove.SetEnabled(row >= 0) })
	box.AddWidget2(s.folders.QWidget, 1)
	box.AddLayout(newButtons([]*qt.QPushButton{add, remove}, nil).QLayout)

	form := qt.NewQFormLayout2()
	form.SetFieldGrowthPolicy(qt.QFormLayout__AllNonFixedFieldsGrow)
	s.job = newField("Name of the job")
	form.AddRow3("Na&me:", s.job.QWidget)

	s.when = qt.NewQComboBox2()
	for _, text := range []string{"Every day at", "Every few hours", "Only when asked"} {
		s.when.AddItem(text)
	}
	s.at = qt.NewQTimeEdit3(*qt.NewQTime2(12, 0))
	s.at.SetDisplayFormat("HH:mm")
	s.at.SetAccessibleName("Time of the backup")
	s.hours = qt.NewQSpinBox2()
	s.hours.SetRange(1, 24)
	s.hours.SetValue(4)
	s.hours.SetPrefix("Every ")
	s.hours.SetSuffix(" h")
	s.hours.SetAccessibleName("Hours between backups")
	show := func(i int) {
		s.at.SetVisible(i == 0)
		s.hours.SetVisible(i == 1)
	}
	s.when.OnCurrentIndexChanged(show)
	when := newRow(s.when.QWidget, s.at.QWidget, s.hours.QWidget)
	show(0)
	label := qt.NewQLabel3("Back &up:")
	label.SetBuddy(s.when.QWidget)
	form.AddRow(label.QWidget, when)

	s.keep = qt.NewQComboBox2()
	s.keep.AddItem("The last of 7 days, 4 weeks and 12 months")
	s.keep.AddItem("Every backup")
	form.AddRow3("&Keep:", s.keep.QWidget)
	box.AddLayout(form.QLayout)

	create := newButton("&Set up…", s.createJob)
	create.SetDefault(true)
	box.AddLayout(newButtons(nil, []*qt.QPushButton{create, newButton("Cancel", s.Reject)}).QLayout)
	return page
}

func (s *setup) addFolder(folder string) {
	s.folders.AddItem(folder)
	s.folders.SetCurrentRow(s.folders.Count() - 1)
	if !s.job.IsModified() && s.folders.Count() == 1 {
		s.job.SetText(window.SuggestName(folder, "files"))
	}
}

// askWhat goes to the second page.
func (s *setup) askWhat(repository string) {
	s.repository = repository
	s.heading.SetText("What should be backed up to " + repository + "?")
	s.pages.SetCurrentIndex(1)
	s.folders.SetFocus()
}

func (s *setup) createJob() {
	j := window.Job{
		Name: s.job.Text(), Repository: s.repository, KeepAll: s.keep.CurrentIndex() == 1,
		Schedule: []string{
			"daily " + s.at.Time().ToStringWithFormat("HH:mm"), fmt.Sprintf("every %dh", s.hours.Value()), "manual",
		}[s.when.CurrentIndex()],
	}
	for i := range s.folders.Count() {
		j.Folders = append(j.Folders, s.folders.Item(i).Text())
	}
	args, err := window.CreateJob(j)
	if err != nil {
		tell(s.QWidget, qt.QMessageBox__Information, window.Sentence(err))
		return
	}
	s.app.run(s.QWidget, "Setting up the backup…", elevate.Hooks{}, args, func(_ elevate.Result, err error) {
		switch {
		case err != nil && strings.Contains(err.Error(), agent.ErrNotConfirmed.Error()):
			s.confirmLater(s.repository, "")
			return
		case err != nil:
			fail(s.QWidget, "The backup wasn't set up.", err)
			return
		}
		a := s.app
		s.Accept()
		a.refresh()
		ask(a.QWidget, qt.QMessageBox__Question, "The backup "+j.Name+" is ready. Make the first one now?",
			choice{"&Back up now", func() { a.backUpNow(j.Name) }}, choice{"Later", nil})
	})
}

// askKitGroup asks for one group of the recovery key while a command waits for
// it. path is where the kit is, if that's known. The key isn't shown, because
// typing it over from the screen would prove nothing.
func askKitGroup(ctx context.Context, path string, q elevate.Asked) (string, error) {
	typed := make(chan string, 1)
	var d *qt.QDialog
	mainthread.Wait(func() {
		if ctx.Err() == nil {
			d = newKitDialog(qt.QApplication_ActiveModalWidget(), path, q, typed)
			d.Open()
		}
	})
	select {
	case text := <-typed:
		if text == "" {
			return "", elevate.ErrStopped
		}
		return text, nil
	case <-ctx.Done():
		mainthread.Wait(func() {
			if d != nil && len(typed) == 0 { // it's gone after an answer
				d.Reject()
			}
		})
		return "", elevate.ErrStopped
	}
}

// newKitDialog puts what was typed into typed, or nothing for later.
func newKitDialog(parent *qt.QWidget, path string, q elevate.Asked, typed chan<- string) *qt.QDialog {
	d := qt.NewQDialog(parent)
	d.SetAttribute(qt.WA_DeleteOnClose)
	d.SetWindowTitle("Confirm the recovery kit")
	d.SetMinimumWidth(520)
	box := qt.NewQVBoxLayout(d.QWidget)
	box.AddWidget(newHeading("Keep the recovery kit somewhere else").QWidget)
	box.AddWidget(newLabel("If this computer is lost, the recovery kit is the only way to read the backups. " +
		"Nobody can make a new one then, not even the makers of Kauri.").QWidget)
	if path != "" {
		where := newField("Where the recovery kit is saved")
		where.SetText(path)
		where.SetReadOnly(true)
		box.AddWidget(newLabel("It's saved here for now:").QWidget)
		box.AddWidget(newRow(where.QWidget, newButton("&Open", func() { openPath(path) }).QWidget))
	}
	box.AddWidget(newLabel(fmt.Sprintf("Print it, or copy it to something that you keep away from this computer. "+
		"Anyone who has it and can reach the backups can read them.\n\n"+
		"Then open that copy and type group %d of its recovery key, which shows that you can read it.", q.Group)).QWidget)
	form := qt.NewQFormLayout2()
	group := newField(fmt.Sprintf("Group %d of the recovery key", q.Group))
	form.AddRow3(fmt.Sprintf("&Group %d:", q.Group), group.QWidget)
	box.AddLayout(form.QLayout)
	problem := newLabel("")
	if q.Problem != "" {
		problem.SetText(window.Sentence(errors.New(q.Problem)))
		problem.SetAccessibleName("Problem: " + problem.Text())
	}
	problem.SetVisible(q.Problem != "")
	box.AddWidget(problem.QWidget)

	confirm := newButton("&Confirm", func() { d.Accept() })
	confirm.SetDefault(true)
	confirm.SetEnabled(false)
	group.OnTextChanged(func(text string) { confirm.SetEnabled(strings.TrimSpace(text) != "") })
	box.AddLayout(newButtons(nil, []*qt.QPushButton{confirm, newButton("Later", func() { d.Reject() })}).QLayout)
	d.OnFinished(func(result int) {
		text := ""
		if result == int(qt.QDialog__Accepted) {
			text = strings.TrimSpace(group.Text())
		}
		typed <- text
	})
	group.SetFocus()
	return d
}
