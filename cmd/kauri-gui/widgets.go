// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build qt

package main

import (
	"html"

	qt "github.com/mappu/miqt/qt6"

	"github.com/j-stuff/kauri/internal/window"
)

// newLabel shows plain text. Qt would otherwise look for HTML in it, and file
// names and errors can have anything in them.
func newLabel(text string) *qt.QLabel {
	l := qt.NewQLabel2()
	l.SetTextFormat(qt.PlainText)
	l.SetWordWrap(true)
	l.SetText(text)
	// Qt doesn't make a window higher for text that needs more lines than it
	// expected, and would cut it off.
	l.OnResizeEvent(func(super func(*qt.QResizeEvent), event *qt.QResizeEvent) {
		super(event)
		l.SetMinimumHeight(max(0, l.HeightForWidth(l.Width())))
	})
	return l
}

func newHeading(text string) *qt.QLabel {
	l := newLabel(text)
	font := l.Font()
	font.SetBold(true)
	font.SetPointSizeF(font.PointSizeF() * 1.25)
	l.SetFont(font)
	return l
}

func newButton(text string, do func()) *qt.QPushButton {
	b := qt.NewQPushButton3(text)
	b.SetAutoDefault(false) // Return presses only the button that says what it does
	b.OnClicked(do)
	return b
}

// newRow puts widgets next to each other. The first gets the space that is left,
// unless it's a button.
func newRow(widgets ...*qt.QWidget) *qt.QWidget {
	row := qt.NewQWidget2()
	box := qt.NewQHBoxLayout(row)
	box.SetContentsMargins(0, 0, 0, 0)
	for i, w := range widgets {
		stretch := 0
		if i == 0 {
			stretch = 1
		}
		box.AddWidget2(w, stretch)
	}
	return row
}

// newButtons is a row of buttons. Those in right are at the other end.
func newButtons(left, right []*qt.QPushButton) *qt.QHBoxLayout {
	box := qt.NewQHBoxLayout2()
	for _, b := range left {
		box.AddWidget(b.QWidget)
	}
	box.AddStretch()
	for _, b := range right {
		box.AddWidget(b.QWidget)
	}
	return box
}

// newField is a line to type in. name is for screen readers.
func newField(name string) *qt.QLineEdit {
	f := qt.NewQLineEdit2()
	f.SetAccessibleName(name)
	return f
}

func newSecretField(name string) *qt.QLineEdit {
	f := newField(name)
	f.SetEchoMode(qt.QLineEdit__Password)
	return f
}

// newPathField is a line for a path with a button that chooses one. choose
// returns nothing if the person thinks better of it.
func newPathField(name string, choose func(current string) string) (field *qt.QLineEdit, row *qt.QWidget) {
	field = newField(name)
	b := newButton("Choose…", func() {
		if path := choose(field.Text()); path != "" {
			field.SetText(nativePath(path))
		}
	})
	b.SetAccessibleName("Choose: " + name)
	return field, newRow(field.QWidget, b.QWidget)
}

// nativePath has backslashes on Windows, where Qt uses slashes.
func nativePath(path string) string { return qt.QDir_ToNativeSeparators(path) }

func chooseFolder(parent *qt.QWidget, title string) func(string) string {
	return func(current string) string { return qt.QFileDialog_GetExistingDirectory3(parent, title, current) }
}

func chooseFile(parent *qt.QWidget, title string) func(string) string {
	return func(current string) string { return qt.QFileDialog_GetOpenFileName3(parent, title, current) }
}

// newMessage is a box with an OK button.
func newMessage(parent *qt.QWidget, icon qt.QMessageBox__Icon, text string) *qt.QMessageBox {
	box := qt.NewQMessageBox6(icon, "Kauri", "", qt.QMessageBox__Ok, parent)
	box.SetTextFormat(qt.PlainText)
	box.SetText(text)
	return box
}

func tell(parent *qt.QWidget, icon qt.QMessageBox__Icon, text string) {
	box := newMessage(parent, icon, text)
	box.SetAttribute(qt.WA_DeleteOnClose)
	box.Open()
}

// choice is one of the buttons of ask.
type choice struct {
	text string
	do   func()
}

// ask shows a question. The last choice is for doing nothing, which Escape also
// does.
func ask(parent *qt.QWidget, icon qt.QMessageBox__Icon, text string, choices ...choice) {
	box := newMessage(parent, icon, text)
	box.SetStandardButtons(qt.QMessageBox__NoButton)
	box.SetAttribute(qt.WA_DeleteOnClose)
	var buttons []*qt.QPushButton
	for i, c := range choices {
		role := qt.QMessageBox__ActionRole
		if i == len(choices)-1 {
			role = qt.QMessageBox__RejectRole
		}
		b := box.AddButton2(c.text, role)
		buttons = append(buttons, b)
		if i == 0 {
			box.SetDefaultButton(b)
		}
	}
	// By then the box is gone, so that what was chosen can show another.
	box.OnFinished(func(int) {
		clicked := box.ClickedButton()
		for i, b := range buttons {
			if clicked != nil && b.QAbstractButton.UnsafePointer() == clicked.UnsafePointer() && choices[i].do != nil {
				choices[i].do()
			}
		}
	})
	box.Open()
}

// table is a read-only list of which one row can be chosen.
type table struct{ *qt.QTableWidget }

// newTable makes a list. The column wide gets the space that the others leave.
func newTable(name string, wide int, headings ...string) table {
	t := table{qt.NewQTableWidget3(0, len(headings))}
	t.SetHorizontalHeaderLabels(headings)
	t.SetAccessibleName(name)
	t.SetEditTriggers(qt.QAbstractItemView__NoEditTriggers)
	t.SetSelectionBehavior(qt.QAbstractItemView__SelectRows)
	t.SetSelectionMode(qt.QAbstractItemView__SingleSelection)
	t.SetAlternatingRowColors(true)
	t.SetShowGrid(false)
	t.SetWordWrap(false)
	t.SetTabKeyNavigation(false) // Tab goes to the next widget
	t.VerticalHeader().SetVisible(false)
	header := t.HorizontalHeader()
	header.SetHighlightSections(false)
	header.SetDefaultAlignment(qt.AlignLeft | qt.AlignVCenter)
	header.SetMaximumSectionSize(360)
	header.SetSectionResizeMode(qt.QHeaderView__ResizeToContents)
	header.SetSectionResizeMode2(wide, qt.QHeaderView__Stretch)
	return t
}

// fill replaces the rows. icons go in the column iconAt.
func (t table) fill(rows [][]string, icons []*qt.QIcon, iconAt int) {
	t.SetRowCount(len(rows))
	for i, row := range rows {
		for j, text := range row {
			item := qt.NewQTableWidgetItem2(text)
			item.SetToolTip("<p>" + html.EscapeString(text) + "</p>") // for one that doesn't fit
			if icons != nil && icons[i] != nil && j == iconAt {
				item.SetIcon(icons[i])
			}
			t.SetItem(i, j, item)
		}
	}
}

// selected is the number of the chosen row, or -1.
func (t table) selected() int {
	if rows := t.SelectionModel().SelectedRows(); len(rows) == 1 {
		return rows[0].Row()
	}
	return -1
}

// levelIcon goes with words that say the same.
func levelIcon(style *qt.QStyle, level window.Level) *qt.QIcon {
	standard, ok := map[window.Level]qt.QStyle__StandardPixmap{
		window.Good:    qt.QStyle__SP_DialogApplyButton,
		window.Busy:    qt.QStyle__SP_BrowserReload,
		window.Warning: qt.QStyle__SP_MessageBoxWarning,
		window.Bad:     qt.QStyle__SP_MessageBoxCritical,
	}[level]
	if !ok {
		return nil
	}
	return style.StandardIcon(standard, nil, nil)
}
