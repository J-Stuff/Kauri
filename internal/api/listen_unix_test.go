// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

package api

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func testAddress(t *testing.T) string {
	t.Helper()
	// t.TempDir is too long for a socket's address on macOS.
	dir, err := os.MkdirTemp("/tmp", "kauri")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "run", "s")
}

func TestSocketIsPrivate(t *testing.T) {
	address := testAddress(t)
	serve(t, address)
	info, err := os.Stat(filepath.Dir(address))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the socket's folder: %v, %v, want mode 0700", info, err)
	}

	open := filepath.Dir(filepath.Dir(address))
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if l, err := Listen(filepath.Join(open, "s")); err == nil {
		l.Close()
		t.Error("Listen used a folder that other users can get into")
	}
}

// A crash or a power cut leaves the socket file behind.
func TestListenReplacesADeadSocket(t *testing.T) {
	address := testAddress(t)
	if err := os.Mkdir(filepath.Dir(address), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", address)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	if _, err := os.Lstat(address); err != nil {
		t.Fatal(err)
	}
	serve(t, address)
	if _, err := GetStatus.Call(context.Background(), NewClient(address), None{}); err != nil {
		t.Error(err)
	}
}

func TestListenKeepsOtherFiles(t *testing.T) {
	address := testAddress(t)
	if err := os.Mkdir(filepath.Dir(address), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(address, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, err := Listen(address); err == nil {
		l.Close()
		t.Error("Listen replaced a file that isn't a socket")
	}
	if got, err := os.ReadFile(address); err != nil || string(got) != "mine" {
		t.Errorf("the file has %q, %v", got, err)
	}
}
