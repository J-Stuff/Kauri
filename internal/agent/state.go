// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

const stateVersion = 1

// state is what state.json holds. It has no secrets in it.
type state struct {
	Version int `json:"version"`

	// Computer is this computer's name when it got its first repository. Backups
	// are filed under it, also after the computer is renamed.
	Computer string `json:"computer,omitempty"`

	Repositories []Repository `json:"repositories"`
	Jobs         []Job        `json:"jobs"`

	// Made lists the backups that this computer has made and not deleted again,
	// by repository ID. A repository that has lost part of its index doesn't know
	// that there were more. Without an entry, an earlier version saved the state.
	Made map[string][]madeBackup `json:"made,omitempty"`

	// gone has the IDs of backups that were taken out of Made. A check that is
	// already running may still find them missing or damaged. It isn't saved,
	// because no check outlasts the service.
	gone map[string]bool
}

func (s *state) repository(name string) *Repository {
	i := slices.IndexFunc(s.Repositories, func(r Repository) bool { return r.Name == name })
	if i < 0 {
		return nil
	}
	return &s.Repositories[i]
}

func (s *state) job(name string) *Job {
	i := slices.IndexFunc(s.Jobs, func(j Job) bool { return j.Name == name })
	if i < 0 {
		return nil
	}
	return &s.Jobs[i]
}

func (s Status) repository(name string) *Repository {
	return (&state{Repositories: s.Repositories}).repository(name)
}

func (s Status) job(name string) *Job { return (&state{Jobs: s.Jobs}).job(name) }

func loadState(dir string) (state, error) {
	path := filepath.Join(dir, "state.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Stat(dir); err != nil {
			return state{}, err
		}
		return state{Version: stateVersion}, nil
	}
	if err != nil {
		return state{}, err
	}
	var s state
	if err := json.Unmarshal(data, &s); err != nil {
		return state{}, fmt.Errorf("%s is damaged: %w", path, err)
	}
	if s.Version != stateVersion {
		return state{}, fmt.Errorf("%s has version %d, but this version of Kauri reads version %d", path, s.Version, stateVersion)
	}
	return s, nil
}

// update changes the state and saves it. If either fails, nothing changes.
func (a *Agent) update(change func(*state) error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := state{
		Version:      stateVersion,
		Computer:     a.state.Computer,
		Repositories: slices.Clone(a.state.Repositories),
		Jobs:         slices.Clone(a.state.Jobs),
		Made:         maps.Clone(a.state.Made),
		gone:         maps.Clone(a.state.gone),
	}
	if next.Made == nil {
		next.Made = map[string][]madeBackup{}
	}
	if next.gone == nil {
		next.gone = map[string]bool{}
	}
	if err := change(&next); err != nil {
		return err
	}
	if next.Computer == "" && len(next.Repositories) > 0 {
		var err error
		if next.Computer, err = os.Hostname(); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(a.dir, "state.json"), data); err != nil {
		return fmt.Errorf("saving settings: %w", err)
	}
	a.state = next
	return nil
}

// secrets is what a repository's .secret file holds.
type secrets struct {
	RecoveryKey string `json:"recoveryKey"`
	Credentials
}

func secretsPath(dir, name string) string { return filepath.Join(dir, name+".secret") }

func saveSecrets(dir, name string, s secrets) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if data, err = protect(data); err != nil {
		return fmt.Errorf("protecting the recovery key: %w", err)
	}
	return writeFileAtomic(secretsPath(dir, name), data)
}

func loadSecrets(dir, name string) (secrets, error) {
	var s secrets
	data, err := os.ReadFile(secretsPath(dir, name))
	if err == nil {
		data, err = unprotect(data)
	}
	if err == nil && json.Unmarshal(data, &s) != nil {
		err = errors.New("the file is damaged") // the JSON error could quote it
	}
	if err != nil {
		return secrets{}, fmt.Errorf("reading the stored key of repository %q: %w", name, err)
	}
	return s, nil
}

func deleteSecrets(dir, name string) error { return os.Remove(secretsPath(dir, name)) }

// writeFileAtomic replaces a file so that a crash or a full disk leaves either
// the old contents or the new, never part of them. Only the owner can read it.
func writeFileAtomic(path string, data []byte) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*") // mode 0600
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.Remove(f.Name())
		}
	}()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
