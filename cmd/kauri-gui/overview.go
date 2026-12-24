// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build qt

package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/elevate"
	"github.com/j-stuff/kauri/internal/window"
)

// app is the main window. Only the main thread uses it.
type app struct {
	*qt.QMainWindow
	runner  elevate.Runner
	address string
	service service

	icon    *qt.QLabel
	summary *qt.QLabel
	asOf    *qt.QLabel // when an administrator looked

	jobs                     table
	jobButtons               *qt.QWidget
	backUp, restore, details *qt.QPushButton

	trouble              *qt.QWidget
	why, commands, after *qt.QLabel

	timer   *qt.QTimer
	loading bool
	rows    []window.Row
	filled  bool // whether rows are from the service, however few
	lookup  bool // whether an administrator looked instead
}

func newApp(runner elevate.Runner, address string, s service) *app {
	a := &app{QMainWindow: qt.NewQMainWindow2(), runner: runner, address: address, service: s}
	a.SetWindowTitle("Kauri")
	a.Resize(860, 480)

	a.icon, a.summary, a.asOf = qt.NewQLabel2(), newHeading("Looking for your backups…"), newLabel("")
	top := qt.NewQHBoxLayout2()
	top.AddWidget(a.icon.QWidget)
	top.AddWidget2(a.summary.QWidget, 1)

	a.jobs = newTable("Backup jobs", 0, "Job", "State", "Last good backup", "Runs", "Backed up to")
	a.jobs.OnItemSelectionChanged(a.selectionChanged)
	a.jobs.OnCellDoubleClicked(func(int, int) { a.showDetails() })
	a.backUp = newButton("&Back up now", func() { a.backUpNow(a.selected().Name) })
	a.restore = newButton("&Restore files…", func() { a.newRestore(window.Source{Repository: a.selected().Repository}) })
	a.details = newButton("&Details…", a.showDetails)
	a.jobButtons = qt.NewQWidget2()
	buttons := newButtons([]*qt.QPushButton{a.backUp, a.restore, a.details}, nil)
	buttons.SetContentsMargins(0, 0, 0, 0)
	a.jobButtons.SetLayout(buttons.QLayout)

	a.newTrouble()

	line := qt.NewQFrame2()
	line.SetFrameShape(qt.QFrame__HLine)
	line.SetFrameShadow(qt.QFrame__Sunken)
	bottom := newButtons([]*qt.QPushButton{
		newButton("&Set up a backup…", a.newSetup),
		newButton("Restore with a recovery &kit…", func() { a.newRestore(window.Source{}) }),
	}, []*qt.QPushButton{newButton("Re&fresh", a.refreshNow)})
	qt.NewQShortcut3(qt.QKeySequence__Refresh, a.QObject).OnActivated(a.refreshNow)

	panel := qt.NewQWidget2()
	box := qt.NewQVBoxLayout(panel)
	box.AddLayout(top.QLayout)
	box.AddWidget(a.asOf.QWidget)
	box.AddWidget2(a.trouble, 1)
	box.AddWidget2(a.jobs.QWidget, 1)
	box.AddWidget(a.jobButtons)
	box.AddWidget(line.QWidget)
	box.AddLayout(bottom.QLayout)
	a.SetCentralWidget(panel)

	a.timer = qt.NewQTimer2(a.QObject)
	a.timer.SetSingleShot(true)
	a.timer.OnTimeout(a.refresh)
	a.show(nil, false)
	return a
}

// newTrouble is what takes the place of the jobs if the service won't show them.
func (a *app) newTrouble() {
	a.trouble = qt.NewQWidget2()
	a.why, a.commands, a.after = newLabel(""), newLabel(""), newLabel("")
	for _, l := range []*qt.QLabel{a.why, a.commands, a.after} {
		l.SetTextInteractionFlags(qt.TextSelectableByMouse | qt.TextSelectableByKeyboard)
	}
	a.commands.SetFont(qt.QFontDatabase_SystemFont(qt.QFontDatabase__FixedFont))
	a.commands.SetFrameStyle(int(qt.QFrame__StyledPanel) | int(qt.QFrame__Sunken))
	a.commands.SetMargin(8)
	a.commands.SetAccessibleName("Commands to type")
	copyThem := newButton("&Copy the commands", func() { qt.QGuiApplication_Clipboard().SetText(a.commands.Text()) })
	look := newButton("Show the jobs as &administrator…", a.lookAsAdministrator)
	box := qt.NewQVBoxLayout(a.trouble)
	box.SetContentsMargins(0, 0, 0, 0)
	for _, l := range []*qt.QLabel{a.why, a.commands, a.after} {
		box.AddWidget(l.QWidget)
	}
	box.AddLayout(newButtons([]*qt.QPushButton{copyThem, look}, nil).QLayout)
	box.AddStretch()
}

// refresh asks the service how the jobs are doing.
func (a *app) refresh() {
	if a.loading {
		return
	}
	a.loading = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		o, err := a.service.Overview(ctx)
		var trouble window.Trouble
		if err != nil {
			trouble = window.Explain(ctx, a.address, err)
		}
		mainthread.Start(func() {
			a.loading = false
			if err != nil {
				a.showTrouble(trouble)
			} else {
				a.asOf.SetVisible(false)
				a.lookup = false
				a.show(window.Rows(o, time.Now()), true)
			}
			next := 30 * time.Second
			if slices.ContainsFunc(a.rows, func(r window.Row) bool { return r.Level == window.Busy }) {
				next = 2 * time.Second
			}
			a.timer.Start(int(next.Milliseconds()))
		})
	}()
}

// refreshNow is for someone who asks for it.
func (a *app) refreshNow() {
	if a.lookup {
		a.lookAsAdministrator()
		return
	}
	a.refresh()
}

func (a *app) showTrouble(t window.Trouble) {
	if a.lookup {
		return // what the administrator saw is worth more
	}
	a.show(nil, false)
	a.setSummary("Kauri can't show your backups yet.", window.Warning)
	a.trouble.SetVisible(true)
	a.why.SetText(t.Why)
	a.commands.SetText(t.Commands)
	a.after.SetText(t.After)
}

func (a *app) setSummary(text string, level window.Level) {
	a.summary.SetText(text)
	icon := levelIcon(a.Style(), level)
	a.icon.SetVisible(icon != nil)
	if icon != nil {
		a.icon.SetPixmap(icon.Pixmap2(24, 24))
	}
}

// show fills the list of jobs. known is false as long as nobody knows them.
func (a *app) show(rows []window.Row, known bool) {
	a.trouble.SetVisible(false)
	a.jobs.SetVisible(known)
	a.jobButtons.SetVisible(known)
	if known {
		a.setSummary(window.Summary(rows))
	}
	if a.filled == known && slices.Equal(a.rows, rows) {
		return // so that a screen reader doesn't start again
	}
	name := a.selected().Name
	a.rows, a.filled = rows, known
	var cells [][]string
	var icons []*qt.QIcon
	for _, r := range rows {
		cells = append(cells, []string{r.Name, r.State, r.LastGood, r.Schedule, r.Repository})
		icons = append(icons, levelIcon(a.Style(), r.Level))
	}
	a.jobs.fill(cells, icons, 1)
	if len(rows) > 0 {
		a.jobs.SelectRow(max(0, slices.IndexFunc(rows, func(r window.Row) bool { return r.Name == name })))
	}
	a.selectionChanged()
}

// selected is the chosen job, or an empty Row.
func (a *app) selected() window.Row {
	if i := a.jobs.selected(); i >= 0 && i < len(a.rows) {
		return a.rows[i]
	}
	return window.Row{}
}

func (a *app) selectionChanged() {
	r := a.selected()
	a.backUp.SetEnabled(r.Name != "" && r.Level != window.Busy)
	a.restore.SetEnabled(r.Name != "")
	a.details.SetEnabled(r.Name != "")
}

func (a *app) lookAsAdministrator() {
	a.look(func(s agent.Status) {
		a.lookup = true
		a.show(window.Rows(s.Overview(), time.Now()), true)
		a.asOf.SetText("This is how it was at " + time.Now().Format("15:04") + ". Only administrators can see the jobs, so to see how it is now, choose Refresh.")
		a.asOf.SetVisible(true)
	})
}

// look asks an administrator for everything about the jobs.
func (a *app) look(then func(agent.Status)) {
	a.run(a.QWidget, "Asking the Kauri service…", elevate.Hooks{}, []string{"status"}, func(r elevate.Result, err error) {
		if err == nil && r.Status == nil {
			err = errors.New("the kauri command isn't the same version as this window")
		}
		if err != nil {
			fail(a.QWidget, "Kauri couldn't show the jobs.", err)
			return
		}
		then(*r.Status)
	})
}

func (a *app) showDetails() {
	name := a.selected().Name
	if name == "" {
		return
	}
	a.look(func(s agent.Status) {
		d := qt.NewQDialog(a.QWidget)
		d.SetAttribute(qt.WA_DeleteOnClose)
		d.SetWindowTitle("Details of " + name)
		d.Resize(620, 420)
		lines := qt.NewQWidget2()
		form := qt.NewQFormLayout(lines)
		form.SetContentsMargins(0, 0, 0, 0)
		for _, detail := range window.Details(s, name, time.Now()) {
			text := newLabel(detail.Text)
			text.SetTextInteractionFlags(qt.TextSelectableByMouse | qt.TextSelectableByKeyboard)
			text.SetAccessibleName(detail.Label)
			label := qt.NewQLabel3(detail.Label + ":")
			label.SetAlignment(qt.AlignLeft | qt.AlignTop)
			form.AddRow(label.QWidget, text.QWidget)
		}
		scroll := qt.NewQScrollArea2()
		scroll.SetWidgetResizable(true)
		scroll.SetFrameShape(qt.QFrame__NoFrame)
		scroll.SetWidget(lines)
		box := qt.NewQVBoxLayout(d.QWidget)
		box.AddWidget(newHeading(name).QWidget)
		box.AddWidget2(scroll.QWidget, 1)
		closeIt := newButton("&Close", func() { d.Accept() })
		closeIt.SetDefault(true)
		box.AddLayout(newButtons(nil, []*qt.QPushButton{closeIt}).QLayout)
		d.Open()
	})
}

// backUpNow leaves it to the service if it can, so that nobody has to approve
// it or wait for the end.
func (a *app) backUpNow(name string) {
	a.backUp.SetEnabled(false)
	if a.lookup || !a.filled {
		a.backUpAsAdministrator(name)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := a.service.AskToRun(ctx, name)
		mainthread.Start(func() {
			a.selectionChanged()
			if err != nil {
				ask(a.QWidget, qt.QMessageBox__Question, "The backup didn't start.\n\n"+window.Sentence(err),
					choice{"Back up as &administrator…", func() { a.backUpAsAdministrator(name) }}, choice{"Cancel", nil})
				return
			}
			a.refresh()
		})
	}()
}

func (a *app) backUpAsAdministrator(name string) {
	a.run(a.QWidget, "Backing up "+name+"…", elevate.Hooks{}, []string{"backup", name}, func(r elevate.Result, err error) {
		a.selectionChanged()
		if err != nil {
			fail(a.QWidget, strings.TrimSpace("The backup of "+name+" isn't complete.\n\n"+r.Text), err)
			return
		}
		tell(a.QWidget, qt.QMessageBox__Information, r.Text)
	})
}
