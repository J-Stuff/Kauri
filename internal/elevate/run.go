// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package elevate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sync"

	"github.com/j-stuff/kauri/internal/agent"
)

// Runner runs kauri commands for the window.
type Runner struct {
	Program string // the full path of the kauri command
	// Plain runs it without administrator rights. Only for tests.
	Plain bool
}

// Hooks is what the window does while a command runs. They are called one at a
// time, and not on the caller's goroutine of any other run.
type Hooks struct {
	// Started is called once the command was approved.
	Started func()
	// Kit saves a new recovery kit.
	Kit func(agent.Kit) error
	// Answer answers a question. It returns early if ctx is done.
	Answer func(ctx context.Context, q Asked) (string, error)
}

// Asked is a question from a command.
type Asked struct {
	Question Question
	Group    int    // for KitGroup
	Problem  string // what was wrong with the last answer, if anything
}

// process is a command that is running.
type process interface {
	io.ReadWriter
	// Abandon ends a command that hasn't been approved yet, if it can.
	Abandon()
	// Wait waits for the end, and says why there was no message if there wasn't.
	Wait() error
}

// Run runs a command and waits for its result. If ctx is done it asks the
// command to stop, and still waits until it has.
func (r Runner) Run(ctx context.Context, hooks Hooks, args ...string) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, ErrStopped
	}
	p, err := r.start(ctx, slices.Clone(args))
	if err != nil {
		if ctx.Err() != nil {
			err = ErrStopped
		}
		return Result{}, err
	}
	return follow(ctx, hooks, p)
}

func follow(ctx context.Context, hooks Hooks, p process) (Result, error) {
	var mu sync.Mutex // guards what follows
	out, started := json.NewEncoder(p), false
	tell := func(a answer) {
		mu.Lock()
		defer mu.Unlock()
		// If this fails the command is gone, and reading from it says so.
		_ = out.Encode(a)
	}
	defer context.AfterFunc(ctx, func() {
		mu.Lock()
		wasStarted := started
		mu.Unlock()
		if !wasStarted {
			p.Abandon()
		}
		tell(answer{Stop: true})
	})()

	var last message
	var failed error // here, not in the command
	fail := func(err error) {
		if failed == nil {
			failed = err
		}
		tell(answer{Stop: true})
	}
	for in := json.NewDecoder(p); !last.Done; {
		var m message
		if err := in.Decode(&m); err != nil {
			break
		}
		switch {
		case m.Started:
			mu.Lock()
			started = true
			mu.Unlock()
			if hooks.Started != nil {
				hooks.Started()
			}
		case m.Kit != nil:
			if hooks.Kit == nil {
				fail(errors.New("got a recovery kit without a place to save it"))
			} else if err := hooks.Kit(*m.Kit); err != nil {
				fail(err)
			}
		case m.Question != "":
			if hooks.Answer == nil {
				fail(errors.New("the kauri command asked something unexpected"))
				continue
			}
			text, err := hooks.Answer(ctx, Asked{m.Question, m.Group, m.Problem})
			if err != nil {
				fail(err)
				continue
			}
			tell(answer{Text: text})
		}
		last = m
	}
	ended := p.Wait()
	switch {
	case failed != nil && !errors.Is(failed, context.Canceled):
		return Result{}, failed
	case last.Done && last.Error == "":
		return last.Result, nil
	case last.Cancelled || ctx.Err() != nil && !last.Done:
		return Result{}, ErrStopped
	case last.Done:
		// Such as a backup of which only a part failed.
		return last.Result, errors.New(last.Error)
	case ended != nil:
		return Result{}, ended
	}
	return Result{}, errors.New("the kauri command stopped without saying why; is it the same version as this window?")
}
