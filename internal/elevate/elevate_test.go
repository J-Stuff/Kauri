// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package elevate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"testing"
	"time"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/repo"
)

// fake runs a command in this process.
type fake struct {
	io.Reader
	io.WriteCloser
	done      chan error
	abandoned chan struct{}
}

func (f *fake) Abandon()    { close(f.abandoned) }
func (f *fake) Wait() error { f.Close(); return <-f.done }

// start runs command with a window that is connected to the returned process.
func start(t *testing.T, command func(w *Window) error) *fake {
	t.Helper()
	in, toCommand := io.Pipe()
	fromCommand, out := io.Pipe()
	f := &fake{fromCommand, toCommand, make(chan error, 1), make(chan struct{})}
	go func() {
		w, err := newWindow(in, out)
		if err == nil {
			err = command(w)
		}
		out.Close()
		// A pipe in memory has no buffer, so keep taking what the window says.
		go io.Copy(io.Discard, in)
		f.done <- err
	}()
	return f
}

func TestResult(t *testing.T) {
	want := []repo.Backup{{ID: "a", Source: "/docs", Files: 2}}
	started := false
	got, err := follow(context.Background(), Hooks{Started: func() { started = true }}, start(t, func(w *Window) error {
		w.SetResult(Result{Backups: want})
		return w.Finish("printed", nil)
	}))
	if err != nil || !started || got.Text != "printed" || !reflect.DeepEqual(got.Backups, want) {
		t.Errorf("got %+v, %v, started: %v", got, err, started)
	}
}

func TestFailureKeepsWhatWasPrinted(t *testing.T) {
	got, err := follow(context.Background(), Hooks{}, start(t, func(w *Window) error {
		return w.Finish("one folder worked", errors.New("the other didn't"))
	}))
	if err == nil || err.Error() != "the other didn't" || got.Text != "one folder worked" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestQuestions(t *testing.T) {
	var asked []string
	var saved string
	_, err := follow(context.Background(), Hooks{
		Kit: func(k agent.Kit) error { saved = k.Text; return nil },
		Answer: func(_ context.Context, q Asked) (string, error) {
			asked = append(asked, fmt.Sprint(q))
			return fmt.Sprint("answer ", len(asked)), nil
		},
	}, start(t, func(w *Window) error {
		first, err := w.Ask(SMBPassword)
		if err != nil {
			return err
		}
		if err := w.SendKit(agent.Kit{Text: "kit"}); err != nil {
			return err
		}
		second, err := w.AskKitGroup(3, "wrong")
		if err != nil {
			return err
		}
		if first != "answer 1" || second != "answer 2" {
			err = fmt.Errorf("got %q and %q", first, second)
		}
		return w.Finish("", err)
	}))
	if want := []string{"{smb-password 0 }", "{kit-group 3 wrong}"}; err != nil || !reflect.DeepEqual(asked, want) || saved != "kit" {
		t.Errorf("asked %q, saved %q, %v", asked, saved, err)
	}
}

// A kit that couldn't be saved must not look like success, whatever the command
// says afterwards.
func TestKitThatCannotBeSaved(t *testing.T) {
	full := errors.New("disk full")
	_, err := follow(context.Background(), Hooks{Kit: func(agent.Kit) error { return full }}, start(t, func(w *Window) error {
		if err := w.SendKit(agent.Kit{Text: "kit"}); err != nil {
			return err
		}
		<-w.Context().Done()
		return w.Finish("", nil)
	}))
	if !errors.Is(err, full) {
		t.Errorf("got %v", err)
	}
}

func TestStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cleaned := false
	p := start(t, func(w *Window) error {
		<-w.Context().Done()
		time.Sleep(20 * time.Millisecond)
		cleaned = true
		return w.Finish("", fmt.Errorf("restoring: %w", ErrStopped))
	})
	_, err := follow(ctx, Hooks{Started: cancel}, p)
	if err != ErrStopped || !cleaned {
		t.Errorf("got %v, cleaned up: %v", err, cleaned)
	}
	select {
	case <-p.abandoned:
		t.Error("the command was killed while it could still clean up")
	default:
	}
}

// Someone can stop just too late.
func TestStopAfterTheEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	_, err := follow(ctx, Hooks{Started: cancel}, start(t, func(w *Window) error {
		<-w.Context().Done()
		return w.Finish("", nil)
	}))
	if err != nil {
		t.Errorf("a command that finished gave %v", err)
	}
}

// Nobody could stop or watch the command any more.
func TestWindowThatDisappears(t *testing.T) {
	p := start(t, func(w *Window) error {
		select {
		case <-w.Context().Done():
			return nil
		case <-time.After(10 * time.Second):
			return errors.New("the command didn't notice")
		}
	})
	go io.Copy(io.Discard, p)
	if err := p.Wait(); err != nil {
		t.Error(err)
	}
}

func TestSilentCommand(t *testing.T) {
	for _, why := range []error{nil, ErrDeclined} {
		in, out := io.Pipe()
		out.Close()
		_, w := io.Pipe()
		p := &fake{in, w, make(chan error, 1), make(chan struct{})}
		p.done <- why
		if _, err := follow(context.Background(), Hooks{}, p); err == nil || why != nil && err != why {
			t.Errorf("a command that ended with %v gave %v", why, err)
		}
	}
}

func TestChannelMustBeOurs(t *testing.T) {
	for _, channel := range []string{"", "x", `\\server\pipe\x`, "1-../../x", "0-00000000000000000000000000000000"} {
		if _, err := Connect(channel); err == nil {
			t.Errorf("connected to %q", channel)
		}
	}
}
