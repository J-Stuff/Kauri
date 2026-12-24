// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"golang.org/x/net/netutil"

	"github.com/j-stuff/kauri/internal/agent"
)

// Members of a group on this computer can see how the jobs are doing and ask for
// a backup, without being administrators. They have an address of their own,
// where nothing else is on offer. The operating system keeps everyone else out,
// as it does at the main address.
var (
	GetOverview = endpoint[None, agent.Overview]{"members/overview"}
	AskToRun    = endpoint[Name, None]{"members/run"}
)

// ErrNoGroup means that this computer doesn't have the group. Then there is no
// address for its members either.
var ErrNoGroup = errors.New("there is no group named " + MembersGroup)

// CheckGroup returns ErrNoGroup if this computer doesn't have the group.
func CheckGroup() error {
	_, err := findGroup(MembersGroup)
	return err
}

// maxMembers is how many connections members can have at once, all together.
const maxMembers = 32

// ListenMembers opens the address for members that goes with the service's own
// address.
func ListenMembers(address string) (net.Listener, error) {
	group, err := findGroup(MembersGroup)
	if err != nil {
		return nil, err
	}
	return listenMembers(address, group)
}

// NewMembersClient returns a client for the members' address that goes with the
// service's own address.
func NewMembersClient(address string) *Client { return NewClient(membersAddress(address)) }

// ServeMembers is Serve for the members' address.
func ServeMembers(ctx context.Context, l net.Listener, a *agent.Agent) error {
	mux := http.NewServeMux()
	handle(mux, GetOverview, func(context.Context, None) (agent.Overview, error) { return a.Overview(), nil })
	handle(mux, AskToRun, func(_ context.Context, r Name) (None, error) { return None{}, a.AskToRun(r.Name) })
	s := &http.Server{Handler: mux, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 10 * time.Second}
	return serveHTTP(ctx, netutil.LimitListener(l, maxMembers), s)
}
