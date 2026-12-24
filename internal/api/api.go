// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

// Package api lets the command line and the background service talk to each
// other on one computer. Only administrators (root on Linux) can connect: that
// is enforced by the permissions on a Unix socket's folder or on a Windows named
// pipe, so there are no passwords, and nothing listens on the network. Members of
// a group can connect at an address of their own, which can do much less: see
// ServeMembers.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/repo"
)

// ErrNoService means that nothing answers at the service's address.
var ErrNoService = errors.New("the Kauri service is not running")

// None is an empty request or response.
type None struct{}

// Name is a request about one repository or job.
type Name struct {
	Name string `json:"name"`
}

// NewRepository creates or connects a repository.
type NewRepository struct {
	Name        string            `json:"name"`
	Target      agent.Target      `json:"target"`
	Credentials agent.Credentials `json:"credentials"`
	RecoveryKey string            `json:"recoveryKey,omitempty"` // only to connect
}

// Confirmation shows that a recovery kit has been saved.
type Confirmation struct {
	Name  string `json:"name"`
	Typed string `json:"typed"`
}

// RestoreRequest restores a backup into a folder.
type RestoreRequest struct {
	Repository string `json:"repository"`
	BackupID   string `json:"backupID"`
	Folder     string `json:"folder"`
	Overwrite  bool   `json:"overwrite,omitempty"`

	ForSomeoneElse bool `json:"forSomeoneElse,omitempty"` // see repo.RestoreOptions
}

// CheckRequest checks the backups in a repository. See repo.Repo.Check for Full.
type CheckRequest struct {
	Repository string `json:"repository"`
	Full       bool   `json:"full,omitempty"`

	// AcceptMissing first calls Agent.AcceptMissing.
	AcceptMissing bool `json:"acceptMissing,omitempty"`
}

// What the service can be asked to do.
var (
	GetStatus         = endpoint[None, agent.Status]{"status"}
	CreateRepository  = endpoint[NewRepository, agent.Kit]{"repository/create"}
	ConfirmRepository = endpoint[Confirmation, None]{"repository/confirm"}
	ConnectRepository = endpoint[NewRepository, None]{"repository/connect"}
	ForgetRepository  = endpoint[Name, None]{"repository/forget"}
	RecoveryKit       = endpoint[Name, agent.Kit]{"repository/kit"}
	ListBackups       = endpoint[Name, []repo.Backup]{"repository/backups"}
	Restore           = endpoint[RestoreRequest, None]{"repository/restore"}
	Check             = endpoint[CheckRequest, repo.CheckResult]{"repository/check"}
	SetJob            = endpoint[agent.Job, None]{"job/set"}
	RemoveJob         = endpoint[Name, None]{"job/remove"}
	RunJob            = endpoint[Name, agent.Run]{"job/run"}
)

func newMux(a *agent.Agent) *http.ServeMux {
	mux := http.NewServeMux()
	handle(mux, GetStatus, func(context.Context, None) (agent.Status, error) { return a.Status(), nil })
	handle(mux, CreateRepository, func(ctx context.Context, r NewRepository) (agent.Kit, error) {
		return a.CreateRepository(ctx, r.Name, r.Target, r.Credentials)
	})
	handle(mux, ConfirmRepository, func(_ context.Context, r Confirmation) (None, error) {
		return None{}, a.ConfirmRepository(r.Name, r.Typed)
	})
	handle(mux, ConnectRepository, func(ctx context.Context, r NewRepository) (None, error) {
		return None{}, a.ConnectRepository(ctx, r.Name, r.Target, r.Credentials, r.RecoveryKey)
	})
	handle(mux, ForgetRepository, func(ctx context.Context, r Name) (None, error) { return None{}, a.ForgetRepository(ctx, r.Name) })
	handle(mux, RecoveryKit, func(_ context.Context, r Name) (agent.Kit, error) { return a.RecoveryKit(r.Name) })
	handle(mux, ListBackups, func(ctx context.Context, r Name) ([]repo.Backup, error) { return a.Backups(ctx, r.Name) })
	handle(mux, Restore, func(ctx context.Context, r RestoreRequest) (None, error) {
		return None{}, a.Restore(ctx, r.Repository, r.BackupID, r.Folder,
			repo.RestoreOptions{Overwrite: r.Overwrite, ForSomeoneElse: r.ForSomeoneElse})
	})
	handle(mux, Check, func(ctx context.Context, r CheckRequest) (repo.CheckResult, error) {
		if r.AcceptMissing {
			if err := a.AcceptMissing(r.Repository); err != nil {
				return repo.CheckResult{}, err
			}
		}
		return a.Check(ctx, r.Repository, r.Full)
	})
	handle(mux, SetJob, func(_ context.Context, j agent.Job) (None, error) { return None{}, a.SetJob(j) })
	handle(mux, RemoveJob, func(_ context.Context, r Name) (None, error) { return None{}, a.RemoveJob(r.Name) })
	handle(mux, RunJob, func(ctx context.Context, r Name) (agent.Run, error) {
		run, err := a.RunJob(ctx, r.Name)
		if run.Error != "" {
			err = nil // the run itself says what failed
		}
		return run, err
	})
	return mux
}

// endpoint is one thing the service can do, with its request and response.
type endpoint[Req, Resp any] struct{ path string }

type failure struct {
	Error string `json:"error"`
}

func handle[Req, Resp any](mux *http.ServeMux, e endpoint[Req, Resp], do func(context.Context, Req) (Resp, error)) {
	mux.HandleFunc("POST /v1/"+e.path, func(w http.ResponseWriter, r *http.Request) {
		var req Req
		body := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		body.DisallowUnknownFields() // rather than ignore what a newer client asks for
		var resp any
		err := body.Decode(&req)
		if err == nil {
			resp, err = do(r.Context(), req)
		}
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			resp = failure{err.Error()}
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			slog.Warn("could not answer a request", "request", e.path, "error", err)
		}
	})
}

// Serve answers requests until ctx is done. It then cancels the ones still
// running and gives them a moment to clean up.
func Serve(ctx context.Context, l net.Listener, a *agent.Agent) error {
	return serveMux(ctx, l, newMux(a))
}

func serveMux(ctx context.Context, l net.Listener, mux *http.ServeMux) error {
	return serveHTTP(ctx, l, &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second})
}

func serveHTTP(ctx context.Context, l net.Listener, s *http.Server) error {
	s.BaseContext = func(net.Listener) context.Context { return ctx }
	s.ErrorLog = slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn)
	stopped := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() {
		wait, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		stopped <- s.Shutdown(wait)
	})
	err := s.Serve(l)
	if stop() {
		return err // it failed before ctx was done
	}
	return <-stopped
}

// Client sends requests to the service on this computer.
type Client struct{ http http.Client }

// NewClient returns a client for the service at an address.
func NewClient(address string) *Client {
	return &Client{http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx, address) },
	}}}
}

// Call sends a request and waits for its answer, however long that takes.
// Cancelling ctx also stops the work in the service.
func (e endpoint[Req, Resp]) Call(ctx context.Context, c *Client, req Req) (Resp, error) {
	var resp Resp
	body, err := json.Marshal(req)
	if err != nil {
		return resp, err
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://kauri/v1/"+e.path, bytes.NewReader(body))
	if err != nil {
		return resp, err
	}
	answer, err := c.http.Do(hr)
	if err != nil {
		return resp, errors.Unwrap(err) // without the made-up URL
	}
	defer answer.Body.Close()
	if answer.StatusCode == http.StatusOK {
		if err := json.NewDecoder(answer.Body).Decode(&resp); err != nil {
			return resp, fmt.Errorf("the service's answer was cut short: %w", err)
		}
		return resp, nil
	}
	data, err := io.ReadAll(io.LimitReader(answer.Body, 1<<20))
	if err != nil {
		return resp, err
	}
	var f failure
	if json.Unmarshal(data, &f) != nil || f.Error == "" {
		return resp, fmt.Errorf("the service answered %s; is it a different version of Kauri?", answer.Status)
	}
	return resp, errors.New(f.Error)
}
