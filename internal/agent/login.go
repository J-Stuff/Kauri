// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
)

var errNotAShare = errors.New(`a user name and password for a file share only work on Windows, with a path such as \\nas\backup\kauri; elsewhere, mount the share, use its folder and leave out the user name`)

// logins keeps track of the file shares this process is logged in to. The
// system has one login for each share, which a backup and a restore may both be
// using.
type logins struct {
	share      func(path string) string // the share a path is on, or ""
	connect    func(share, user, password string) error
	disconnect func(share string) error

	mu  sync.Mutex
	now map[string]*login // by share
}

type login struct {
	Credentials
	uses int
}

// login logs in to the share that a repository is on, if it needs that. Do it
// before looking at the target in any way: Windows would try the computer's own
// account, and may then refuse another. Call logout when done.
func (l *logins) login(t Target, c Credentials) (logout func(), err error) {
	if c.SMBUser == "" {
		return func() {}, nil
	}
	share := l.share(t.Path)
	if share == "" {
		return nil, errNotAShare
	}
	key := strings.ToLower(share)
	l.mu.Lock()
	defer l.mu.Unlock()
	current := l.now[key]
	switch {
	case current == nil:
		if err := l.connect(share, c.SMBUser, c.SMBPassword); err != nil {
			return nil, err
		}
		if l.now == nil {
			l.now = map[string]*login{}
		}
		current = &login{Credentials: c}
		l.now[key] = current
	case current.Credentials != c:
		return nil, fmt.Errorf("%s is in use with another user name or password: try again when that backup or restore is done", share)
	}
	current.uses++
	return func() { l.logout(share, key) }, nil
}

func (l *logins) logout(share, key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	current := l.now[key]
	if current.uses--; current.uses > 0 {
		return
	}
	delete(l.now, key)
	if err := l.disconnect(share); err != nil {
		slog.Warn("still logged in to a file share", "share", share, "error", err)
	}
}
