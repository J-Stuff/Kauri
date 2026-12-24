// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package api

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/j-stuff/kauri/internal/privatedir"
)

// DefaultAddress is the service's named pipe. Only administrators can make a
// pipe under this prefix, so nobody else can take the name while the service is
// stopped and keep it from starting.
const DefaultAddress = `\\.\pipe\ProtectedPrefix\Administrators\kauri`

// Owned by Administrators; only SYSTEM and Administrators can connect. Windows
// doesn't count a program as an administrator until it is elevated, so this asks
// for the UAC prompt too.
const permissions = "O:BAD:P(A;;GA;;;SY)(A;;GA;;;BA)"

// Listen opens the service's address. It fails if a service already has it.
// go-winio refuses connections from other computers.
func Listen(address string) (net.Listener, error) {
	return winio.ListenPipe(address, &winio.PipeConfig{SecurityDescriptor: permissions})
}

func dial(ctx context.Context, address string) (net.Conn, error) {
	conn, err := winio.DialPipeAccess(ctx, address, connectAccess)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoService
	}
	if err != nil {
		return nil, err
	}
	// Any program can create a pipe with another name, such as one from
	// --address, so check who made it before sending it any secrets.
	pipe, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		conn.Close()
		return nil, errors.New("can't tell who the service's pipe belongs to")
	}
	if err := privatedir.CheckOwner(windows.Handle(pipe.Fd()), windows.SE_KERNEL_OBJECT); err != nil {
		conn.Close()
		return nil, fmt.Errorf("something else is using the service's pipe: it %w", err)
	}
	return conn, nil
}
