// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package window

import (
	"context"
	"errors"
	"io/fs"
	"os/user"
	"runtime"
	"strings"

	"github.com/j-stuff/kauri/internal/api"
)

// Trouble is why the window can't show the jobs, and what to do about it.
type Trouble struct {
	Why      string
	Commands string // to type in a terminal, one on each line
	After    string // what is left to do then
}

// Explain finds out what is behind an error from the members' channel of the
// service at address.
func Explain(ctx context.Context, address string, err error) Trouble {
	s := situation{os: runtime.GOOS, err: err, noGroup: errors.Is(api.CheckGroup(), api.ErrNoGroup)}
	if u, err := user.Current(); err == nil {
		s.user = u.Username
	}
	// Being refused here is as expected, and shows that someone is there.
	_, err = api.GetStatus.Call(ctx, api.NewClient(address), api.None{})
	s.stopped = errors.Is(err, api.ErrNoService)
	return s.explain()
}

type situation struct {
	os, user         string
	err              error
	noGroup, stopped bool
}

func (s situation) explain() Trouble {
	windows := s.os == "windows"
	pick := func(onLinux, onWindows string) string {
		if windows {
			return onWindows
		}
		return onLinux
	}
	denied := errors.Is(s.err, fs.ErrPermission)
	restart := pick("sudo systemctl restart kauri", "net stop kauri\nnet start kauri")
	switch {
	case s.stopped && !denied:
		return Trouble{
			Why:      "The Kauri service isn't running, so no backups are being made. To start it:",
			Commands: pick("sudo systemctl start kauri", "net start kauri"),
			After: "If it stops again, this shows why: " +
				pick("sudo journalctl --unit kauri", "the Application log in Event Viewer"),
		}
	case !denied && !errors.Is(s.err, api.ErrNoService):
		return Trouble{Why: "The Kauri service doesn't answer as it should: " + Show(s.err.Error()) + "\nTo restart it:", Commands: restart}
	}

	// The service runs, but not for this user.
	group := api.MembersGroup
	me := s.user
	if strings.ContainsFunc(me, func(r rune) bool { return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789_-", r) }) {
		me = pick("'"+strings.ReplaceAll(me, "'", `'\''`)+"'", `"`+me+`"`)
	}
	join := pick("sudo usermod --append --groups "+group+" "+me, `net localgroup "`+group+`" `+me+" /add")
	t := Trouble{
		Why:   "Only administrators and members of the group " + group + " can see the jobs, and you aren't a member yet. To become one:",
		After: "Then log out and in again. If you have already done this, logging out and in may be all that is left.",
	}
	switch {
	case denied:
		t.Commands = join
	case s.noGroup:
		t.Why = "Only administrators can see the jobs, because this computer has no group named " + group + " yet. To make it and become a member:"
		t.Commands = strings.Join([]string{pick("sudo groupadd --system "+group, `net localgroup "`+group+`" /add`), join, restart}, "\n")
		t.After = "Then log out and in again. Members can see the jobs and start backups, but not restore or change anything."
	default:
		t.Why = "The Kauri service was started before this computer had a group named " + group + ". To let its members see the jobs:"
		t.Commands = strings.Join([]string{join, restart}, "\n")
	}
	if windows {
		t.After = "Type this in a prompt opened with \"Run as administrator\". " + t.After
	}
	return t
}
