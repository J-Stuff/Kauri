// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

//go:build !windows

package elevate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"strings"
)

const pkexec = "/usr/bin/pkexec"

// acceptWindow isn't needed here: pkexec passes on standard input and output.
func acceptWindow(channel string) (net.Conn, error) {
	return nil, fmt.Errorf("can't reach the window at %q", channel)
}

type child struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	out    io.Reader
	stderr limited
}

func (r Runner) start(_ context.Context, args []string) (process, error) {
	args = append(args, Flag+stdio)
	c := &child{}
	if r.Plain {
		c.cmd = exec.Command(r.Program, args...)
	} else {
		// Without its own prompt, which would appear in the terminal that the
		// window was started from, if any.
		c.cmd = exec.Command(pkexec, append([]string{"--disable-internal-agent", r.Program}, args...)...)
		// pkexec refuses to run with some values, and kauri needs none.
		c.cmd.Env = []string{}
	}
	c.cmd.Stderr = &c.stderr
	var err error
	if c.in, err = c.cmd.StdinPipe(); err != nil {
		return nil, err
	}
	if c.out, err = c.cmd.StdoutPipe(); err != nil {
		return nil, err
	}
	err = c.cmd.Start()
	if errors.Is(err, fs.ErrNotExist) && !r.Plain {
		return nil, errors.New("this computer has no pkexec, which asks for administrator rights: install the package pkexec or polkit")
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (c *child) Read(p []byte) (int, error)  { return c.out.Read(p) }
func (c *child) Write(p []byte) (int, error) { return c.in.Write(p) }

// Abandon ends pkexec while it still runs as this user. Once it has become kauri
// the system doesn't allow that, and kauri is told to stop instead.
func (c *child) Abandon() { _ = c.cmd.Process.Signal(os.Interrupt) }

func (c *child) Wait() error {
	c.in.Close()
	err := c.cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	said := strings.TrimSpace(c.stderr.String())
	switch exit.ExitCode() {
	case 126: // the person closed the prompt
		return ErrDeclined
	case 127: // not allowed, or pkexec itself failed
		return fmt.Errorf("%w. The system says: %s", ErrDeclined, said)
	}
	return fmt.Errorf("the kauri command failed (%w): %s", err, said)
}

// limited keeps the first part of what is written to it.
type limited struct{ bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if room := 4096 - l.Len(); room > 0 {
		l.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
