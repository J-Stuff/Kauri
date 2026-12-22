// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

// Command kauri backs up and restores files.
package main

import (
	"fmt"
	"os"
	"runtime/debug"

	_ "github.com/j-stuff/kauri/internal/repo" // becomes a real import with the backup commands
)

func main() {
	if len(os.Args) != 2 || os.Args[1] != "version" {
		fmt.Fprintln(os.Stderr, "usage: kauri version")
		os.Exit(2)
	}
	fmt.Println(version())
}

func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "kauri (unknown version)"
	}
	s := "kauri " + info.Main.Version
	for _, d := range info.Deps {
		if d.Path == "github.com/kopia/kopia" {
			s += ", kopia " + d.Version
		}
	}
	return s
}
