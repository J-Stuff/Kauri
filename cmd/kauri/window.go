// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"unicode"

	"github.com/j-stuff/kauri/internal/elevate"
)

// window is Kauri's window if that started this command, and nil in a terminal.
var window *elevate.Window

// runForWindow runs a command for the window at channel, which gets everything
// that a terminal would.
func runForWindow(channel string, args []string) error {
	// A command whose window is gone still has to clean up.
	signal.Ignore(syscall.SIGPIPE)
	var err error
	if window, err = elevate.Connect(channel); err != nil {
		return err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return window.Finish("", err)
	}
	os.Stdout, os.Stderr = w, w
	printed := make(chan []byte)
	go func() {
		text, _ := io.ReadAll(r) // as much as there is
		printed <- text
	}()
	err = run(args)
	w.Close()
	return window.Finish(string(<-printed), err)
}

// say picks the words that make sense to someone who can't see the command.
func say(inTerminal, inWindow string) string {
	if window != nil {
		return inWindow
	}
	return inTerminal
}

// forSomeoneElse tells whether an administrator may only have approved this
// command, and not have typed it. The window and pkexec can be started by anyone.
func forSomeoneElse() bool {
	return window != nil || os.Getenv("PKEXEC_UID") != ""
}

// misleads tells whether an argument could look like something else in the
// question that an administrator approves.
func misleads(arg string) bool {
	return strings.ContainsFunc(arg, func(r rune) bool {
		return unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control, unicode.Zl, unicode.Zp)
	})
}
