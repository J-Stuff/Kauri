// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build qt

package main

import (
	"context"
	"errors"

	qt "github.com/mappu/miqt/qt6"
	"github.com/mappu/miqt/qt6/mainthread"

	"github.com/j-stuff/kauri/internal/api"
	"github.com/j-stuff/kauri/internal/elevate"
	"github.com/j-stuff/kauri/internal/window"
)

// run runs a kauri command with administrator rights. A dialog in front of parent
// says how it's going and can stop it. done is called when the command has ended
// and the dialog is gone. The hooks aren't called on the main thread, but done is.
func (a *app) run(parent *qt.QWidget, doing string, hooks elevate.Hooks, args []string, done func(elevate.Result, error)) {
	if a.address != api.DefaultAddress {
		args = append(args, "--address="+a.address)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d := qt.NewQDialog(parent)
	d.SetWindowTitle("Kauri")
	d.SetMinimumWidth(380)
	d.SetModal(true)
	box := qt.NewQVBoxLayout(d.QWidget)
	what := newLabel("Waiting for an administrator to approve this…")
	busy := qt.NewQProgressBar2()
	busy.SetRange(0, 0) // it isn't known how long it takes
	busy.SetTextVisible(false)
	busy.SetAccessibleName("Busy")
	box.AddWidget(what.QWidget)
	box.AddWidget(busy.QWidget)
	stop := newButton("&Stop", d.Reject)
	box.AddLayout(newButtons(nil, []*qt.QPushButton{stop}).QLayout)

	over := false
	d.OnReject(func(super func()) {
		if over {
			super()
			return
		}
		// It stays until the command has cleaned up.
		what.SetText("Stopping…")
		stop.SetEnabled(false)
		cancel()
	})
	hooks.Started = func() {
		mainthread.Start(func() {
			if ctx.Err() == nil {
				what.SetText(doing)
			}
		})
	}
	d.Open()
	go func() {
		result, err := a.runner.Run(ctx, hooks, args...)
		mainthread.Start(func() {
			over = true
			cancel()
			d.Reject()
			d.DeleteLater()
			done(result, err)
		})
	}()
}

// fail says what went wrong. Someone who stopped a command knows that already.
func fail(parent *qt.QWidget, what string, err error) {
	switch {
	case errors.Is(err, elevate.ErrStopped):
	case errors.Is(err, elevate.ErrDeclined):
		tell(parent, qt.QMessageBox__Information, window.Sentence(err))
	default:
		tell(parent, qt.QMessageBox__Warning, what+"\n\n"+window.Sentence(err))
	}
}
