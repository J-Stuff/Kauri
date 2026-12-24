// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package elevate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"

	"github.com/j-stuff/kauri/internal/agent"
)

// Window is the window that started this command, as the command sees it.
type Window struct {
	ctx     context.Context
	answers chan string

	mu     sync.Mutex // guards what follows
	out    *json.Encoder
	result Result
}

// Connect reaches the window. channel is what comes after Flag.
func Connect(channel string) (*Window, error) {
	if channel == stdio {
		return newWindow(os.Stdin, os.Stdout)
	}
	conn, err := acceptWindow(channel)
	if err != nil {
		return nil, err
	}
	return newWindow(conn, conn)
}

func newWindow(in io.Reader, out io.Writer) (*Window, error) {
	ctx, cancel := context.WithCancel(context.Background())
	w := &Window{ctx: ctx, answers: make(chan string), out: json.NewEncoder(out)}
	go func() {
		defer cancel() // also when the window is gone, because nobody could stop the command then
		for d := json.NewDecoder(in); ; {
			var a answer
			if err := d.Decode(&a); err != nil || a.Stop {
				return
			}
			select {
			case w.answers <- a.Text:
			case <-ctx.Done():
			}
		}
	}()
	return w, w.send(message{Started: true})
}

// Context is done when the window wants the command to stop, or is gone.
func (w *Window) Context() context.Context { return w.ctx }

func (w *Window) send(m message) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.out.Encode(m)
}

// Ask waits for the answer to a question.
func (w *Window) Ask(q Question) (string, error) { return w.ask(message{Question: q}) }

// AskKitGroup asks for one group of the recovery key. problem is what was wrong
// with the last answer, if there was one.
func (w *Window) AskKitGroup(group int, problem string) (string, error) {
	return w.ask(message{Question: KitGroup, Group: group, Problem: problem})
}

func (w *Window) ask(m message) (string, error) {
	if err := w.send(m); err != nil {
		return "", err
	}
	select {
	case s := <-w.answers:
		return s, nil
	case <-w.ctx.Done():
		return "", ErrStopped
	}
}

// SendKit gives the window a recovery kit to save. The window does that with the
// person's own rights, so that the file is theirs.
func (w *Window) SendKit(kit agent.Kit) error { return w.send(message{Kit: &kit}) }

// SetResult keeps what the command found out for Finish.
func (w *Window) SetResult(r Result) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.result = r
}

// Finish tells the window how the command ended, and what it printed.
func (w *Window) Finish(printed string, err error) error {
	w.mu.Lock()
	m := message{Done: true, Result: w.result}
	w.mu.Unlock()
	m.Text = printed
	if err != nil {
		m.Error, m.Cancelled = err.Error(), errors.Is(err, ErrStopped)
	}
	return w.send(m)
}
