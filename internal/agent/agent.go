// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

// Package agent runs backup jobs. It is the part of the background service that
// knows which repositories and jobs exist, holds their keys and starts jobs
// when they are due.
package agent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/j-stuff/kauri/internal/recoverykey"
	"github.com/j-stuff/kauri/internal/repo"
	"github.com/j-stuff/kauri/internal/volume"
)

// Errors callers can test for with errors.Is.
var (
	ErrNotFound     = errors.New("not found")
	ErrNotConfirmed = errors.New("the recovery key has not been confirmed yet")
)

// Target says where a repository is: a folder or S3 storage.
type Target struct {
	Path string    `json:"path,omitempty"`
	S3   *S3Target `json:"s3,omitempty"`
}

// S3Target is S3-compatible storage. See repo.S3 for the fields.
type S3Target struct {
	Endpoint string `json:"endpoint"`
	Bucket   string `json:"bucket"`
	Prefix   string `json:"prefix,omitempty"`
	Region   string `json:"region,omitempty"`
	RootCA   string `json:"rootCA,omitempty"` // PEM
}

// Credentials log in to a target.
type Credentials struct {
	S3AccessKey string `json:"s3AccessKey,omitempty"`
	S3SecretKey string `json:"s3SecretKey,omitempty"`

	// For a target on a Windows file share.
	SMBUser     string `json:"smbUser,omitempty"`
	SMBPassword string `json:"smbPassword,omitempty"`
}

// Repository is a place backups go.
type Repository struct {
	Name   string `json:"name"`
	ID     string `json:"id"`
	Target Target `json:"target"`

	// Place is where Target.Path is on its disk. Target.Path changes when the
	// disk comes back somewhere else.
	Place volume.Place `json:"place,omitzero"`

	// ConfirmGroup is which group of the recovery key someone must type before
	// the repository can be used, or 0 once they have.
	ConfirmGroup int       `json:"confirmGroup,omitempty"`
	Created      time.Time `json:"created"`

	Checks Checks `json:"checks,omitzero"`
}

// Job backs up some folders to a repository.
type Job struct {
	Name       string   `json:"name"`
	Repository string   `json:"repository"`
	Sources    []string `json:"sources"`
	Exclude    []string `json:"exclude,omitempty"` // see repo.BackupOptions
	Schedule   Schedule `json:"schedule"`

	// Backups read from a filesystem snapshot where the system can make one.
	// RequireSnapshot fails without one, and NoSnapshot never makes one.
	RequireSnapshot bool `json:"requireSnapshot,omitempty"`
	NoSnapshot      bool `json:"noSnapshot,omitempty"`

	// Keep says which backups of each folder to keep. The rest are deleted after
	// a good backup. If it's all zero, every backup is kept.
	Keep repo.Retention `json:"keep,omitzero"`

	// The agent sets these.
	Created     time.Time `json:"created"`
	Last        *Run      `json:"last,omitempty"`
	LastSuccess time.Time `json:"lastSuccess,omitzero"`
}

// Run is one run of a job.
type Run struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Error   string    `json:"error,omitempty"`
	Results []Result  `json:"results"`

	// Offline means that the job was skipped, because the repository's disk isn't
	// connected. It runs when the disk is back.
	Offline bool `json:"offline,omitempty"`

	// Warning says what went wrong after the backups were made, such as deleting
	// old ones.
	Warning string `json:"warning,omitempty"`
}

// Result is what happened to one of a job's folders.
type Result struct {
	Source       string         `json:"source"`
	Start        time.Time      `json:"start"` // of the run that made it, which may be an earlier one
	BackupID     string         `json:"backupID,omitempty"`
	Files        int            `json:"files"`
	Bytes        int64          `json:"bytes"`
	ProblemCount int            `json:"problemCount,omitempty"`
	Problems     []repo.Problem `json:"problems,omitempty"`
	Error        string         `json:"error,omitempty"`

	// See repo.Backup.
	FilesBefore int       `json:"filesBefore,omitempty"`
	Before      time.Time `json:"before,omitzero"`
	// See repo.Backup. OnlineOnly counts towards ProblemCount, Changed doesn't.
	OnlineOnly repo.Paths `json:"onlineOnly,omitzero"`
	Changed    repo.Paths `json:"changed,omitzero"`

	// Snapshot is the kind of snapshot the files came from: btrfs, lvm, zfs or
	// vss. If it's empty, they were read while programs could change them.
	Snapshot string `json:"snapshot,omitempty"`
	// Live lists folders that weren't in the snapshot and were read as they are.
	Live []string `json:"live,omitempty"`
	// NoSnapshot says why this computer can't make one of the folder.
	NoSnapshot string `json:"noSnapshot,omitempty"`
	// Warning says what went wrong with a snapshot.
	Warning string `json:"warning,omitempty"`
}

// Status is everything the agent knows, without secrets.
type Status struct {
	Repositories []Repository `json:"repositories"`
	Jobs         []Job        `json:"jobs"`
	Running      string       `json:"running,omitempty"` // the job running now
	RunningSince time.Time    `json:"runningSince,omitzero"`
}

// Agent runs backup jobs. Its methods can be called from several goroutines.
type Agent struct {
	dir string
	now func() time.Time

	// One backup at a time. Restores have their own turn, so that nobody waits
	// hours for a backup to finish before getting a file back. So do checks.
	backing, restoring, checking turn

	logins       logins
	volumes      volumes
	checkOverlap func(sources []string, t Target) error

	takeSnapshot   func(ctx context.Context, folder string) (*volume.Snapshot, error)
	cleanSnapshots func(context.Context) error

	mu      sync.Mutex // guards what follows, and state.json
	state   state
	running string
	since   time.Time // when running started
	asked   []string  // jobs from AskToRun that haven't finished

	tried map[string]time.Time // when checkDue last checked each repository ID; only it uses this

	wake chan struct{} // tells Run that asked has something new
}

// New loads an agent from its state folder, which must exist.
func New(dir string) (*Agent, error) {
	s, err := loadState(dir)
	if err != nil {
		return nil, err
	}
	a := &Agent{
		dir: dir,
		// Rounding drops the monotonic clock, which stops while a computer
		// sleeps and would delay jobs by that long.
		now:       func() time.Time { return time.Now().Round(0) },
		backing:   make(turn, 1),
		restoring: make(turn, 1),
		checking:  make(turn, 1),
		wake:      make(chan struct{}, 1),
		logins:    newLogins(),
		volumes:   volumes{volume.Identify, volume.Place.Find, volume.OnSystemVolume},

		checkOverlap: checkOverlap,
		state:        s,
		tried:        map[string]time.Time{},
	}
	snapshots := filepath.Join(dir, "snapshots")
	a.cleanSnapshots = func(ctx context.Context) error { return volume.CleanSnapshots(ctx, snapshots) }
	a.takeSnapshot = func(ctx context.Context, folder string) (*volume.Snapshot, error) {
		return volume.TakeSnapshot(ctx, snapshots, folder)
	}
	if s.Computer == "" && len(s.Repositories) > 0 { // from v0.1.0-beta.1
		if err := a.update(func(*state) error { return nil }); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// Status returns a copy of the current state.
func (a *Agent) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return Status{
		Repositories: slices.Clone(a.state.Repositories),
		Jobs:         slices.Clone(a.state.Jobs),
		Running:      a.running,
		RunningSince: a.since,
	}
}

// CreateRepository makes a new repository in an empty target. It can't be used
// until ConfirmRepository shows that someone has saved the recovery kit.
func (a *Agent) CreateRepository(ctx context.Context, name string, target Target, cred Credentials) (Kit, error) {
	target, err := a.checkNewRepository(name, target, cred)
	if err != nil {
		return Kit{}, err
	}
	if err := a.backing.take(ctx); err != nil {
		return Kit{}, err
	}
	defer a.backing.release()

	key, err := recoverykey.Generate()
	if err != nil {
		return Kit{}, err
	}
	r := Repository{
		Name: name, Target: target, Created: a.now(),
		ConfirmGroup: 1 + rand.IntN(recoverykey.Groups),
	}
	sec := secrets{RecoveryKey: key.Reveal(), Credentials: cred}
	// The key is saved first, so there is never a repository without one.
	err = a.addRepository(r, sec, func() (string, error) {
		return repo.Create(ctx, a.config(r, sec, "backup"), key)
	})
	if err != nil {
		return Kit{}, err
	}
	kit, err := a.RecoveryKit(name)
	if target.Path != "" && a.volumes.onSystem(target.Path) {
		kit.Warning = fmt.Sprintf("%s is on the same disk as the system. If you meant another disk, it isn't mounted there. Backups on the system's own disk are lost along with it.", target.Path)
	}
	return kit, err
}

// ConfirmRepository checks one typed group of the recovery key, the one that
// ConfirmGroup asks for, and makes the repository usable.
func (a *Agent) ConfirmRepository(name, typed string) error {
	r, sec, err := a.repository(name)
	if err != nil {
		return err
	}
	if r.ConfirmGroup == 0 {
		return nil
	}
	key, err := recoverykey.Parse(sec.RecoveryKey)
	if err != nil {
		return err
	}
	if !key.MatchesGroup(r.ConfirmGroup, typed) {
		return fmt.Errorf("that is not group %d of the recovery key", r.ConfirmGroup)
	}
	return a.update(func(s *state) error {
		r := s.repository(name)
		if r == nil {
			return fmt.Errorf("repository %q: %w", name, ErrNotFound)
		}
		r.ConfirmGroup = 0
		return nil
	})
}

// ConnectRepository adds a repository that already exists. Typing its whole
// recovery key also shows that the key is saved.
func (a *Agent) ConnectRepository(ctx context.Context, name string, target Target, cred Credentials, typedKey string) error {
	target, err := a.checkNewRepository(name, target, cred)
	if err != nil {
		return err
	}
	key, err := recoverykey.Parse(typedKey)
	if err != nil {
		return err
	}
	if err := a.backing.take(ctx); err != nil {
		return err
	}
	defer a.backing.release()

	r := Repository{Name: name, Target: target, Created: a.now()}
	sec := secrets{RecoveryKey: key.Reveal(), Credentials: cred}
	return a.addRepository(r, sec, func() (string, error) {
		cfg := a.config(r, sec, "backup")
		id, err := repo.Identify(ctx, cfg)
		if err != nil {
			return "", err
		}
		opened, err := repo.Open(ctx, cfg, id, key)
		if err != nil {
			return "", err
		}
		return id, opened.Close(ctx)
	})
}

// addRepository saves a repository's secrets, runs prepare to get its ID and
// then saves the repository. If anything fails it removes the secrets again.
// The caller must hold the backing turn.
func (a *Agent) addRepository(r Repository, sec secrets, prepare func() (id string, err error)) (err error) {
	// Checked again now that nothing else can add one.
	if a.Status().repository(r.Name) != nil {
		return fmt.Errorf("there is already a repository named %q", r.Name)
	}
	// It may be the only copy of the key, left when the settings were lost.
	if _, err := os.Lstat(secretsPath(a.dir, r.Name)); !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(err, fmt.Errorf("%s holds the key of an earlier repository with this name. "+
			"Use another name, or move the file away", secretsPath(a.dir, r.Name)))
	}
	if err := saveSecrets(a.dir, r.Name, sec); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, deleteSecrets(a.dir, r.Name))
		}
	}()
	logout, err := a.logins.login(r.Target, sec.Credentials)
	if err != nil {
		return err
	}
	defer logout()
	if r.ID, err = prepare(); err != nil {
		return err
	}
	r.Place = a.identify(r)
	return a.update(func(s *state) error {
		for _, other := range s.Repositories {
			if other.ID == r.ID {
				return fmt.Errorf("this repository is already here, named %q", other.Name)
			}
		}
		s.Repositories = append(s.Repositories, r)
		return nil
	})
}

// ForgetRepository removes a repository and its key from this computer. It
// doesn't touch the backups, but without the recovery kit nobody can read them
// any more.
func (a *Agent) ForgetRepository(ctx context.Context, name string) error {
	// A new repository with this name has to wait, or it would lose its key.
	if err := a.backing.take(ctx); err != nil {
		return err
	}
	defer a.backing.release()

	id := ""
	err := a.update(func(s *state) error {
		r := s.repository(name)
		if r == nil {
			return fmt.Errorf("repository %q: %w", name, ErrNotFound)
		}
		id = r.ID
		for _, j := range s.Jobs {
			if j.Repository == name {
				return fmt.Errorf("job %q still uses repository %q", j.Name, name)
			}
		}
		s.Repositories = slices.DeleteFunc(s.Repositories, func(r Repository) bool { return r.Name == name })
		delete(s.Made, id)
		return nil
	})
	if err != nil {
		return err
	}
	err = deleteSecrets(a.dir, name)
	for _, use := range []string{"backup", "restore", "check"} {
		for _, kind := range []string{".config", ".config.mlock", ".cache"} {
			err = errors.Join(err, os.RemoveAll(filepath.Join(a.dir, "cache", use, id+kind)))
		}
	}
	return err
}

// checkExclude also refuses a full path to something in a source. Patterns start
// from the source, so it would leave nothing out.
func checkExclude(patterns, sources []string) error {
	if err := repo.CheckExclude(patterns); err != nil {
		return err
	}
	for _, p := range patterns {
		for _, s := range sources {
			full := strings.TrimSuffix(filepath.ToSlash(s), "/") + "/"
			if strings.HasPrefix(strings.TrimPrefix(p, "!")+"/", full) {
				return fmt.Errorf("can't exclude %q: write it from %s on, such as /cache", p, s)
			}
		}
	}
	return nil
}

// SetJob adds a job, or replaces the one with the same name.
func (a *Agent) SetJob(j Job) error {
	if err := CheckName(j.Name); err != nil {
		return err
	}
	if len(j.Sources) == 0 {
		return errors.New("a job needs at least one folder to back up")
	}
	sources := make([]string, len(j.Sources))
	for i, s := range j.Sources {
		if !filepath.IsAbs(s) {
			return fmt.Errorf("%s is not a full path", s)
		}
		sources[i] = filepath.Clean(s)
		if slices.Contains(sources[:i], sources[i]) {
			return fmt.Errorf("%s is listed twice", s)
		}
	}
	j.Sources = sources
	for _, s := range sources {
		if err := repo.CheckSource(s); err != nil {
			return err
		}
	}
	if err := checkExclude(j.Exclude, sources); err != nil {
		return err
	}
	if j.RequireSnapshot && j.NoSnapshot {
		return errors.New("a job can't both require snapshots and go without them")
	}
	if err := j.Keep.Check(); err != nil {
		return err
	}
	// This can take for ever if a server doesn't answer, so not while the state is
	// locked. A file share has to wait until the job runs and has logged in.
	if r := a.Status().repository(j.Repository); r != nil && a.logins.share(r.Target.Path) == "" {
		if err := a.checkOverlap(j.Sources, r.Target); err != nil {
			return err
		}
	}
	return a.update(func(s *state) error {
		r := s.repository(j.Repository)
		if r == nil {
			return fmt.Errorf("repository %q: %w", j.Repository, ErrNotFound)
		}
		if r.ConfirmGroup != 0 {
			return fmt.Errorf("repository %q: %w", r.Name, ErrNotConfirmed)
		}
		// Backups are deleted by folder, not by job, so one job's rules would
		// delete the other's backups. With the same rules but other excludes,
		// the backups that leave files out would replace the full ones.
		for _, other := range s.Jobs {
			if other.Name == j.Name || other.Repository != j.Repository {
				continue
			}
			clash := ""
			if other.Keep != j.Keep {
				clash = fmt.Sprintf("keeps different backups (%s)", other.Keep)
			} else if j.Keep != (repo.Retention{}) && !slices.Equal(other.Exclude, j.Exclude) {
				clash = "leaves out different files, and each job would delete the other's backups"
			}
			if clash == "" {
				continue
			}
			for _, source := range j.Sources {
				if slices.Contains(other.Sources, source) {
					return fmt.Errorf("job %q also backs up %s to %q, but %s", other.Name, source, j.Repository, clash)
				}
			}
		}
		j.Created, j.Last, j.LastSuccess = a.now(), nil, time.Time{}
		if old := s.job(j.Name); old != nil {
			if old.Repository == j.Repository {
				j.Created, j.Last, j.LastSuccess = old.Created, old.Last, old.LastSuccess
			}
			*old = j
			return nil
		}
		s.Jobs = append(s.Jobs, j)
		return nil
	})
}

// RemoveJob removes a job. Its backups stay.
func (a *Agent) RemoveJob(name string) error {
	return a.update(func(s *state) error {
		if s.job(name) == nil {
			return fmt.Errorf("job %q: %w", name, ErrNotFound)
		}
		s.Jobs = slices.DeleteFunc(s.Jobs, func(j Job) bool { return j.Name == name })
		return nil
	})
}

// RunJob runs a job now, after any backup that is already running. The error
// says whether any part of it failed; Run has the details.
func (a *Agent) RunJob(ctx context.Context, name string) (Run, error) {
	return a.runJob(ctx, name, false)
}

// runJob runs a job. With onlyDue it leaves out folders whose last backup is
// good and recent enough. Otherwise one folder that keeps failing would give
// the others a backup every hour, which pushes out their older ones.
func (a *Agent) runJob(ctx context.Context, name string, onlyDue bool) (Run, error) {
	if err := a.backing.take(ctx); err != nil {
		return Run{}, err
	}
	defer a.backing.release()

	job := a.Status().job(name)
	if job == nil {
		return Run{}, fmt.Errorf("job %q: %w", name, ErrNotFound)
	}
	a.setRunning(name)
	defer a.setRunning("")
	a.removeLeftovers(ctx)

	run := Run{Start: a.now()}
	sources := job.Sources
	if onlyDue && job.Last != nil {
		sources = nil
		for _, source := range job.Sources {
			i := slices.IndexFunc(job.Last.Results, func(r Result) bool {
				return r.Source == source && r.Error == "" && !job.Schedule.due(job.Created, r.Start, false, run.Start)
			})
			if i < 0 {
				sources = append(sources, source)
			} else {
				run.Results = append(run.Results, job.Last.Results[i])
			}
		}
	}
	err := a.backUp(ctx, *job, sources, &run)
	run.End = a.now()
	if ctx.Err() != nil {
		// Not recorded, so a job cut short by a shutdown is still due.
		return run, ctx.Err()
	}
	if err != nil {
		run.Error, run.Offline = err.Error(), errors.Is(err, volume.ErrOffline)
	}
	saveErr := a.update(func(s *state) error {
		if j := s.job(name); j != nil {
			j.Last = &run
			if err == nil {
				// Some folders may have their backup from an earlier run.
				j.LastSuccess = run.Start
				for _, r := range run.Results {
					if r.Start.Before(j.LastSuccess) {
						j.LastSuccess = r.Start
					}
				}
			}
		}
		return nil
	})
	return run, errors.Join(err, saveErr)
}

// backUp backs up some of a job's folders.
func (a *Agent) backUp(ctx context.Context, job Job, sources []string, run *Run) error {
	r, sec, err := a.repository(job.Repository)
	if err != nil {
		return err
	}
	if r.ConfirmGroup != 0 {
		return ErrNotConfirmed
	}
	logout, err := a.logins.login(r.Target, sec.Credentials)
	if err != nil {
		return err
	}
	defer logout()
	if r, err = a.locate(ctx, r); err != nil {
		return err
	}
	// Links and mounts may have changed since the job was saved.
	if err := a.checkOverlap(sources, r.Target); err != nil {
		return err
	}
	opened, err := a.open(ctx, r, sec, "backup")
	if err != nil {
		return err
	}
	var errs, warnings []error
	for _, source := range sources {
		res, err := a.backUpFolder(ctx, opened, job, source)
		res.Source, res.Start = source, run.Start
		if err != nil {
			res.Error = err.Error()
			errs = append(errs, err)
		}
		run.Results = append(run.Results, res)
		// An empty folder may be a disk that isn't mounted. Its old backups could
		// be the only copy left.
		if err == nil && res.Files > 0 && job.Keep != (repo.Retention{}) {
			// Saved before they are deleted. After a crash between the two they
			// are still there, and the next run finds them.
			forget := func(old []repo.Backup) error { return a.forget(r.ID, madeBackups(old)) }
			if _, err := opened.Prune(ctx, source, job.Keep, forget); err != nil {
				warnings = append(warnings, err)
			}
		}
		if ctx.Err() != nil {
			break
		}
	}
	if ctx.Err() == nil {
		if err := a.rememberBackups(ctx, opened, r); err != nil {
			warnings = append(warnings, err)
		}
		if err := opened.Maintain(ctx); err != nil {
			warnings = append(warnings, err)
		}
	}
	if err := errors.Join(warnings...); err != nil {
		run.Warning = err.Error()
	}
	return errors.Join(append(errs, opened.Close(ctx))...)
}

// Backups lists the completed backups in a repository, oldest first.
func (a *Agent) Backups(ctx context.Context, repository string) (list []repo.Backup, err error) {
	if err := a.restoring.take(ctx); err != nil {
		return nil, err
	}
	defer a.restoring.release()
	err = a.read(ctx, repository, "restore", func(r *repo.Repo) error {
		list, err = r.Backups(ctx)
		return err
	})
	return list, err
}

// Restore writes a backup into the folder dest. Unless overwrite is set, dest
// must be empty or missing.
func (a *Agent) Restore(ctx context.Context, repository, backupID, dest string, overwrite bool) error {
	if !filepath.IsAbs(dest) {
		return fmt.Errorf("%s is not a full path", dest)
	}
	if err := a.restoring.take(ctx); err != nil {
		return err
	}
	defer a.restoring.release()
	return a.read(ctx, repository, "restore", func(r *repo.Repo) error {
		return r.Restore(ctx, backupID, dest, repo.RestoreOptions{Overwrite: overwrite})
	})
}

// read opens a repository for "restore" or "check". The caller must hold the
// turn for it.
func (a *Agent) read(ctx context.Context, repository, use string, do func(*repo.Repo) error) error {
	r, sec, err := a.repository(repository)
	if err != nil {
		return err
	}
	logout, err := a.logins.login(r.Target, sec.Credentials)
	if err != nil {
		return err
	}
	defer logout()
	if r, err = a.locate(ctx, r); err != nil {
		return err
	}
	opened, err := a.open(ctx, r, sec, use)
	if err != nil {
		return err
	}
	err = do(opened)
	if err := opened.Close(ctx); err != nil { // nothing was written, so nothing is lost
		slog.Warn("closing a repository failed", "repository", repository, "error", err)
	}
	return err
}

// Run starts jobs and checks when they are due, until ctx is done.
func (a *Agent) Run(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	if a.backing.take(ctx) == nil {
		a.removeLeftovers(ctx)
		a.backing.release()
	}
	var checks sync.WaitGroup
	defer checks.Wait()
	checks.Go(func() { a.checkByItself(ctx) })
	for ctx.Err() == nil {
		// One at a time, so that people who keep asking can't hold up the schedule.
		more := a.runAsked(ctx)
		a.runDue(ctx)
		if more {
			continue
		}
		select {
		case <-tick.C:
		case <-a.wake:
		case <-ctx.Done():
		}
	}
}

// removeLeftovers removes the snapshots of earlier backups. Take the turn for
// backups first, or it removes the one that a backup is using.
func (a *Agent) removeLeftovers(ctx context.Context) {
	if err := a.cleanSnapshots(ctx); err != nil {
		slog.Warn("a snapshot from an earlier backup is still there", "error", err)
	}
}

func (a *Agent) runDue(ctx context.Context) {
	for _, j := range a.Status().Jobs {
		var last time.Time
		failed := false
		if j.Last != nil {
			// The last run may have left some folders out because their backup
			// was recent. The oldest one says when the job is due.
			last, failed = j.LastSuccess, j.Last.Error != ""
			if j.Last.Offline {
				failed = false // it's as due as it was
			}
			if failed {
				last = j.Last.Start
			}
		}
		if ctx.Err() != nil || !j.Schedule.due(j.Created, last, failed, a.now()) {
			continue
		}
		if j.Last != nil && j.Last.Offline && !a.online(ctx, j.Repository) {
			continue // the last run already says so
		}
		a.runAndLog(ctx, j.Name, true)
	}
}

func (a *Agent) setRunning(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.running, a.since = name, time.Time{}
	if name != "" {
		a.since = a.now()
	}
}

// repository returns a repository and its secrets.
func (a *Agent) repository(name string) (Repository, secrets, error) {
	r := a.Status().repository(name)
	if r == nil {
		return Repository{}, secrets{}, fmt.Errorf("repository %q: %w", name, ErrNotFound)
	}
	sec, err := loadSecrets(a.dir, name)
	return *r, sec, err
}

func (a *Agent) open(ctx context.Context, r Repository, sec secrets, use string) (*repo.Repo, error) {
	key, err := recoverykey.Parse(sec.RecoveryKey)
	if err != nil {
		return nil, fmt.Errorf("the stored key of repository %q: %w", r.Name, err)
	}
	opened, err := repo.Open(ctx, a.config(r, sec, use), r.ID, key)
	if err != nil {
		return nil, err
	}
	a.remember(r)
	return opened, nil
}

// config gives backups, restores and checks their own folder, because all of them
// can have the repository open at the same time.
func (a *Agent) config(r Repository, sec secrets, use string) repo.Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	cfg := repoConfig(r.Target, sec.Credentials, filepath.Join(a.dir, "cache", use))
	cfg.Computer = a.state.Computer
	cfg.ReadOnly = use != "backup"
	return cfg
}

func repoConfig(target Target, cred Credentials, stateDir string) repo.Config {
	cfg := repo.Config{Path: target.Path, StateDir: stateDir}
	if t := target.S3; t != nil {
		cfg.S3 = &repo.S3{
			Endpoint: t.Endpoint, Bucket: t.Bucket, Prefix: t.Prefix, Region: t.Region,
			RootCA:    []byte(t.RootCA),
			AccessKey: repo.NewSecret(cred.S3AccessKey),
			SecretKey: repo.NewSecret(cred.S3SecretKey),
		}
	}
	return cfg
}

// Names become file names, so they are kept simple on purpose.
var validName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// CheckName returns an error unless a repository or job can have this name.
func CheckName(name string) error {
	if !validName.MatchString(name) {
		return fmt.Errorf("%q can't be a name: use up to 63 lower-case letters, digits, dashes and underscores", name)
	}
	return nil
}

func (a *Agent) checkNewRepository(name string, t Target, c Credentials) (Target, error) {
	if err := CheckName(name); err != nil {
		return t, err
	}
	if a.Status().repository(name) != nil {
		return t, fmt.Errorf("there is already a repository named %q", name)
	}
	if t.Path != "" {
		if !filepath.IsAbs(t.Path) {
			return t, fmt.Errorf("%s is not a full path", t.Path)
		}
		t.Path = filepath.Clean(t.Path)
	}
	if c.SMBUser != "" && a.logins.share(t.Path) == "" {
		return t, errNotAShare
	}
	for _, s := range []string{t.Path, c.SMBUser, t.s3().Endpoint, t.s3().Bucket, t.s3().Prefix, t.s3().Region} {
		if strings.ContainsFunc(s, func(r rune) bool { return r < ' ' }) {
			return t, errors.New("the target has a control character in it, which can't be printed in the recovery kit")
		}
	}
	return t, nil
}

func (t Target) s3() S3Target {
	if t.S3 == nil {
		return S3Target{}
	}
	return *t.S3
}

// checkOverlap refuses to back up a repository into itself, which would make
// every backup bigger than the last.
func checkOverlap(sources []string, t Target) error {
	if t.Path == "" {
		return nil
	}
	for _, s := range sources {
		if repo.Contains(s, t.Path) || repo.Contains(t.Path, s) {
			return fmt.Errorf("%s and the repository at %s are inside each other", s, t.Path)
		}
	}
	return nil
}

// turn lets one caller through at a time.
type turn chan struct{}

func (t turn) take(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case t <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t turn) release() { <-t }
