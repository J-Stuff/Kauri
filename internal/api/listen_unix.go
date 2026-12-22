// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"

	"github.com/j-stuff/kauri/internal/privatedir"
)

// DefaultAddress is the service's socket. Its folder is what keeps others out:
// not every Unix checks the permissions of the socket itself.
const DefaultAddress = "/run/kauri/kauri.sock"

// Listen opens the service's address. It fails if a service already has it.
func Listen(address string) (net.Listener, error) {
	if err := privatedir.Make(filepath.Dir(address)); err != nil {
		return nil, err
	}
	return listenSocket(address)
}

// listenSocket opens a socket in a folder that only the service can change.
func listenSocket(address string) (net.Listener, error) {
	conn, err := net.Dial("unix", address)
	switch {
	case err == nil:
		conn.Close()
		return nil, fmt.Errorf("another Kauri service is already running at %s", address)
	case errors.Is(err, syscall.ECONNREFUSED):
		// A socket that nobody listens to any more, left behind by a crash.
		if info, err := os.Lstat(address); err == nil && info.Mode().Type() == fs.ModeSocket {
			if err := os.Remove(address); err != nil {
				return nil, err
			}
		}
	}
	return net.Listen("unix", address)
}

func dial(ctx context.Context, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", address)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return nil, ErrNoService
	}
	return conn, err
}
