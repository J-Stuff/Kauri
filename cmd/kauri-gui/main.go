// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build qt

// Command kauri-gui is Kauri's window. It shows how the backup jobs are doing,
// restores files and sets up backups.
//
// It never runs with administrator rights itself. What needs those is done by the
// kauri command: see the elevate package. This package only has what needs Qt;
// the rest is in the window package. It needs CGO and Qt 6.4 or later, so it's
// only built with -tags qt.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	qt "github.com/mappu/miqt/qt6"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/api"
	"github.com/j-stuff/kauri/internal/elevate"
)

// Qt only works on the thread that the program started on.
func init() { runtime.LockOSThread() }

func main() {
	address := flag.String("address", api.DefaultAddress, "the service's address")
	test := flag.String("test-kauri", "", "for tests: run this kauri command, without administrator rights")
	flag.Parse()

	newApplication()
	if runtime.GOOS != "windows" && os.Geteuid() == 0 {
		// Windows has administrators whose programs all have these rights.
		const why = "Kauri's window doesn't run as root. Start it as yourself: it asks for administrator rights when it needs them."
		fmt.Fprintln(os.Stderr, "kauri-gui:", why)
		box := newMessage(nil, qt.QMessageBox__Critical, why)
		box.Exec()
		os.Exit(1)
	}
	runner := elevate.Runner{Program: *test, Plain: true}
	if *test == "" {
		runner = elevate.Runner{Program: kauriCommand()}
	}
	a := newApp(runner, *address, members{api.NewMembersClient(*address)})
	a.refresh()
	a.Show()
	os.Exit(qt.QApplication_Exec())
}

func newApplication() {
	qt.NewQApplication(os.Args[:1])
	qt.QApplication_SetStyleWithStyle("Fusion") // the same on every system
	qt.QCoreApplication_SetApplicationName("Kauri")
	qt.QGuiApplication_SetDesktopFileName("kauri-gui")
}

// kauriCommand is the kauri command that belongs to this window. It isn't looked
// up in PATH, where another program could put its own.
func kauriCommand() string {
	if runtime.GOOS != "windows" {
		return "/usr/bin/kauri"
	}
	self, err := os.Executable()
	if err != nil {
		return `C:\Program Files\Kauri\kauri.exe`
	}
	// The window has a folder of its own inside Kauri's: see kauri.wxs.
	return filepath.Join(filepath.Dir(filepath.Dir(self)), "kauri.exe")
}

// service is what anyone in the group may ask the service.
type service interface {
	Overview(context.Context) (agent.Overview, error)
	AskToRun(ctx context.Context, job string) error
}

type members struct{ client *api.Client }

func (m members) Overview(ctx context.Context) (agent.Overview, error) {
	return api.GetOverview.Call(ctx, m.client, api.None{})
}

func (m members) AskToRun(ctx context.Context, job string) error {
	_, err := api.AskToRun.Call(ctx, m.client, api.Name{Name: job})
	return err
}
