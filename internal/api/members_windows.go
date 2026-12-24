// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package api

import (
	"errors"
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// MembersGroup is the name of the group.
const MembersGroup = "Kauri Operators"

// connectAccess is what a client needs: to read, to write and to see who owns the
// pipe. GENERIC_WRITE would also let it create another end of the pipe, and
// answer other clients in the service's place.
const connectAccess = (windows.FILE_GENERIC_READ | windows.FILE_GENERIC_WRITE) &^ windows.FILE_APPEND_DATA

// findGroup returns the ID of one of this computer's own groups. The computer's
// name keeps Windows from looking for the group on the network.
func findGroup(name string) (*windows.SID, error) {
	computer, err := windows.ComputerName()
	if err != nil {
		return nil, err
	}
	sid, _, kind, err := windows.LookupSID("", computer+`\`+name)
	if errors.Is(err, windows.ERROR_NONE_MAPPED) || err == nil && kind != windows.SidTypeAlias {
		return nil, ErrNoGroup
	}
	return sid, err
}

func membersAddress(address string) string { return address + "-members" }

func listenMembers(address string, group *windows.SID) (net.Listener, error) {
	return winio.ListenPipe(membersAddress(address), &winio.PipeConfig{
		SecurityDescriptor: fmt.Sprintf("%s(A;;%#x;;;%s)", permissions, connectAccess, group),
	})
}
