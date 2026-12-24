// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

// Package repo stores backups in Kopia-format repositories.
//
// It is the only package that imports Kopia. Everything it writes can be
// restored with the stock kopia tool and the recovery key alone.
package repo

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/j-stuff/kauri/internal/recoverykey"
	"github.com/j-stuff/kauri/internal/volume"
	kopia "github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/repo/blob"
	"github.com/kopia/kopia/repo/blob/filesystem"
	"github.com/kopia/kopia/repo/blob/sharded"
	"github.com/kopia/kopia/repo/content"
	"github.com/kopia/kopia/repo/format"
	"github.com/kopia/kopia/repo/manifest"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/policy"
	"github.com/kopia/kopia/snapshot/upload"
)

// Errors callers can test for with errors.Is.
var (
	ErrTargetMissing        = errors.New("backup target not found")
	ErrTargetNotEmpty       = errors.New("the backup target is not empty")
	ErrNotARepository       = errors.New("no backup repository at this location")
	ErrWrongRepository      = errors.New("a different backup repository is at this location")
	ErrWrongKey             = errors.New("wrong recovery key")
	ErrDestinationNotEmpty  = errors.New("restore destination already has files in it")
	ErrUntrustedCertificate = errors.New("the storage server's certificate is not trusted")
	ErrTargetNotResponding  = errors.New("the backup target stopped responding")
	ErrSnapshotUnsupported  = errors.New("filesystem snapshots are not available here")
	ErrSnapshotFailed       = errors.New("the filesystem snapshot failed")
)

// KopiaVersion is the version of Kopia that writes the backups.
const KopiaVersion = "v0.23.1"

// userName is recorded as the owner of every backup, so that listings don't
// depend on which account the service runs as.
const userName = "kauri"

// Config says where a repository is and where to keep local state for it. Set
// either Path or S3.
type Config struct {
	Path string // folder holding the repository
	S3   *S3    // S3-compatible storage holding the repository

	// StateDir holds a local connection file and cache. It is safe to delete.
	// With S3, the connection file has the storage credentials in it, readable
	// only by its owner. Windows has no such permission: there, the folder must
	// itself be closed to other users.
	StateDir string

	// Computer is the name backups are filed under. Prune only looks at backups
	// with the same name, so keep it when the computer is renamed. Empty means
	// the host name.
	Computer string

	// ReadOnly makes everything that would change the repository fail. It's also
	// what a restore needs to be fast: there is no cache then. The cache would
	// store all file contents a second time, and wait for the disk after each.
	ReadOnly bool
}

// Repo is an open repository. After ErrTargetNotResponding, or ErrTargetMissing
// while it was in use, it has to be closed and opened again.
type Repo struct {
	rep   kopia.Repository
	path  string // of its folder, or "" for S3
	host  string
	watch *watch
}

// Backup describes one completed backup.
type Backup struct {
	ID         string
	Host       string // the computer that made it: see Config.Computer
	Source     string
	Start, End time.Time
	Files      int
	Bytes      int64

	// ProblemCount is how many entries could not be backed up. Problems
	// describes the first few of them.
	ProblemCount int
	Problems     []Problem

	// FilesBefore and Before are the number of files and the start of the last
	// backup with more than twice as many files as this one, if there is one from
	// the last 30 days, or ever if this one is empty. Only Backup sets them.
	FilesBefore int
	Before      time.Time

	// OnlineOnly are those of the ProblemCount entries that a cloud service has,
	// but this computer doesn't. They aren't in Problems. Changed are files that
	// a program changed while they were read, so the copy may be half-changed.
	// Only Backup sets these two.
	OnlineOnly, Changed Paths

	// Live lists the full paths of the folders that were read without the snapshot, because it
	// doesn't have them. Only Backup sets it.
	Live []string
}

// Problem is a file or folder that could not be backed up.
type Problem struct{ Path, Message string }

// Paths names the first few of a number of files, from the source folder on.
type Paths struct {
	Count int      `json:"count"`
	First []string `json:"first"`
}

// BackupOptions changes how a backup is made.
type BackupOptions struct {
	// RequireSnapshot fails the backup unless everything in it comes from a
	// filesystem snapshot.
	RequireSnapshot bool

	// Snapshot is a snapshot of the source to read from. The caller releases it.
	Snapshot *volume.Snapshot

	// Exclude lists files and folders to leave out, as patterns in the format of
	// a .gitignore file. They start from the source folder, and upper and lower
	// case differ on every system. See CheckExclude.
	Exclude []string
}

// RestoreOptions changes how a restore works.
type RestoreOptions struct {
	// Overwrite allows restoring into a folder that has files in it. Files in
	// the backup replace existing ones; other files are left alone.
	Overwrite bool

	// ForSomeoneElse is for a restore that runs with more rights than whoever
	// asked for it. They may have made the backup themselves, and may own the
	// folder. So setuid and setgid are left out, and dest can't lead through a
	// link, which could have changed since an administrator approved it.
	ForSomeoneElse bool
}

// Create makes a new repository in an existing, empty folder or S3 prefix and
// returns its ID. It never creates the folder or bucket: a missing folder often
// means a disk or share isn't mounted.
func Create(ctx context.Context, cfg Config, key recoverykey.Key) (string, error) {
	if isZero(key) {
		return "", errors.New("a recovery key is required")
	}
	if err := cfg.check(); err != nil {
		return "", err
	}
	if err := checkEmpty(ctx, cfg); err != nil {
		return "", err
	}
	var w *watch
	if cfg.S3 != nil {
		w = newWatch()
		ctx = withWatch(ctx, w)
	}
	err := w.run(ctx, func(ctx context.Context) error {
		st, err := openStorage(ctx, cfg, true)
		if err != nil {
			return err
		}
		defer st.Close(ctx) //nolint:errcheck // nothing is buffered

		return kopia.Initialize(ctx, st, nil, key.Reveal())
	})
	if err != nil {
		return "", fmt.Errorf("creating repository: %w", err)
	}
	return repositoryID(ctx, cfg)
}

// Open opens the repository with the given ID. It writes nothing to the target
// unless the repository found there is that one.
func Open(ctx context.Context, cfg Config, id string, key recoverykey.Key) (*Repo, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	found, err := repositoryID(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if found != id {
		return nil, fmt.Errorf("%w: expected %q, found %q", ErrWrongRepository, id, found)
	}
	r := &Repo{path: cfg.Path, watch: newWatch()}
	r.watch.id = id
	ctx = withWatch(ctx, r.watch)
	err = r.watch.run(ctx, func(ctx context.Context) error {
		r.rep, r.host, err = connect(ctx, cfg, id, key)
		return err
	})
	if err != nil {
		return nil, err
	}
	return r, nil
}

func connect(ctx context.Context, cfg Config, id string, key recoverykey.Key) (kopia.Repository, string, error) {
	st, err := openStorage(ctx, cfg, false)
	if err != nil {
		return nil, "", err
	}
	defer st.Close(ctx) //nolint:errcheck // nothing is buffered

	if isZero(key) {
		return nil, "", ErrWrongKey
	}
	host := cfg.Computer
	if host == "" {
		if host, err = os.Hostname(); err != nil {
			return nil, "", err
		}
	}
	stateDir, err := filepath.Abs(cfg.StateDir)
	if err != nil {
		return nil, "", err
	}
	configFile := filepath.Join(stateDir, id+".config")
	// This file will hold the storage credentials. Kopia makes a new one that
	// only its owner can read, but would copy the permissions of an old one. It
	// only needs the file until the repository is open.
	remove := func() error {
		if err := os.Remove(configFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := remove(); err != nil {
		return nil, "", err
	}
	defer func() {
		if err := remove(); err != nil {
			slog.Warn("a file with the storage credentials couldn't be deleted", "error", err)
		}
	}()
	cache := content.CachingOptions{
		CacheDirectory:         filepath.Join(stateDir, id+".cache"),
		ContentCacheSizeBytes:  100 << 20,
		MetadataCacheSizeBytes: 500 << 20,
	}
	if cfg.ReadOnly {
		// An old cache only takes up space, so it's no reason not to restore.
		if err := os.RemoveAll(cache.CacheDirectory); err != nil {
			slog.Warn("an old cache couldn't be deleted", "error", err)
		}
		// A cache size of zero turns off all of Kopia's caches. It can't leave
		// out only the one with file contents.
		cache = content.CachingOptions{}
	}
	err = kopia.Connect(ctx, configFile, st, key.Reveal(), &kopia.ConnectOptions{
		ClientOptions:  kopia.ClientOptions{Hostname: host, Username: userName, ReadOnly: cfg.ReadOnly},
		CachingOptions: cache,
	})
	if err != nil {
		return nil, "", openError(err)
	}
	rep, err := kopia.Open(ctx, configFile, key.Reveal(), &kopia.Options{
		// Kopia's default is os.Exit, which would take the whole service down.
		OnFatalError: func(err error) { slog.Error("repository failed", "id", id, "error", err) },
	})
	if err != nil {
		return nil, "", openError(err)
	}
	return rep, host, nil
}

// Close releases the repository.
func (r *Repo) Close(ctx context.Context) error {
	// Kopia waits for its log uploads here, and they ignore ctx.
	defer context.AfterFunc(ctx, func() { r.watch.kill(ctx.Err()) })()
	return r.watch.run(ctx, r.rep.Close)
}

// Backup backs up a folder. Files that can't be read don't stop the backup;
// they are listed in the result's Problems.
func (r *Repo) Backup(ctx context.Context, source string, opt BackupOptions) (Backup, error) {
	if opt.RequireSnapshot && opt.Snapshot == nil {
		return Backup{}, ErrSnapshotUnsupported
	}
	if err := CheckExclude(opt.Exclude); err != nil {
		return Backup{}, err
	}
	source, err := filepath.Abs(source)
	if err != nil {
		return Backup{}, err
	}
	resolved, err := filepath.EvalSymlinks(source)
	if err != nil {
		return Backup{}, err
	}
	if err := CheckSource(resolved); err != nil {
		return Backup{}, err
	}
	in := new(reading)
	dir, err := openDir(resolved, in, true)
	if err != nil {
		return Backup{}, err
	}
	live := new(liveFolders)
	if opt.Snapshot != nil {
		f, err := openFrozen(opt.Snapshot, dir.Name(), in)
		if err != nil {
			return Backup{}, fmt.Errorf("%w: %w", ErrSnapshotFailed, err)
		}
		dir, live = f, f.live
	}
	si := snapshot.SourceInfo{Host: r.host, UserName: userName, Path: source}

	var man, fuller *snapshot.Manifest
	write := func(ctx context.Context, w kopia.RepositoryWriter) error {
		previous, err := snapshot.FindPreviousManifests(ctx, w, si, nil)
		if err != nil {
			return err
		}
		// Kopia doesn't read a file again if its size and times are as they were.
		// Some programs change a file without changing those, so the first backup
		// of each month reads every file.
		month := func(t time.Time) string { return t.UTC().Format("2006-01") }
		previous = slices.DeleteFunc(previous, func(m *snapshot.Manifest) bool {
			if month(m.StartTime.ToTime()) == month(w.Time()) {
				return false
			}
			in.remember(w, m)
			return true
		})
		u := upload.NewUploader(keepBackups{w})
		u.CheckpointInterval = checkpointInterval
		u.Progress = in
		defer context.AfterFunc(ctx, u.Cancel)()

		man, err = u.Upload(ctx, dir, backupPolicy(opt), si, previous...)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if man.IncompleteReason != "" {
			return fmt.Errorf("backup is incomplete: %s", man.IncompleteReason)
		}
		if opt.Snapshot != nil {
			if err := opt.Snapshot.Check(ctx); err != nil {
				return fmt.Errorf("%w: %w", ErrSnapshotFailed, err)
			}
			if opt.RequireSnapshot && len(live.list) > 0 {
				return fmt.Errorf("%w: it doesn't have these folders, which are on another file system: %s",
					ErrSnapshotFailed, strings.Join(live.paths(source), ", "))
			}
		}
		all, err := snapshot.ListSnapshots(ctx, w, si)
		if err != nil {
			return err
		}
		fuller = lastFuller(newestFirst(all, w.Time()), toBackup(man).Files, w.Time())
		_, err = snapshot.SaveSnapshot(ctx, w, man)
		return err
	}
	err = r.watch.run(ctx, func(ctx context.Context) error {
		return kopia.WriteSession(ctx, r.rep, kopia.WriteSessionOptions{Purpose: "backup"}, write)
	})
	if err != nil {
		return Backup{}, fmt.Errorf("backing up %s: %w", source, err)
	}
	b := toBackup(man)
	b.Live = live.paths(source)
	if fuller != nil {
		f := toBackup(fuller)
		b.FilesBefore, b.Before = f.Files, f.Start
	}
	in.describe(&b)
	return b, nil
}

// Backups lists completed backups, oldest first.
func (r *Repo) Backups(ctx context.Context) ([]Backup, error) {
	var mans []*snapshot.Manifest
	err := r.watch.run(ctx, func(ctx context.Context) (err error) {
		mans, _, err = completeBackups(ctx, r.rep)
		return err
	})
	if err != nil {
		return nil, err
	}
	var list []Backup
	for _, m := range mans {
		list = append(list, toBackup(m))
	}
	return list, nil
}

// completeBackups returns the completed backups, oldest first, and how many
// others are listed but couldn't be loaded.
func completeBackups(ctx context.Context, rep kopia.Repository) (mans []*snapshot.Manifest, lost int, err error) {
	ids, err := snapshot.ListSnapshotManifests(ctx, rep, nil, nil)
	if err != nil {
		return nil, 0, err
	}
	mans, err = snapshot.LoadSnapshots(ctx, rep, ids)
	if err != nil {
		return nil, 0, err
	}
	lost = len(ids) - len(mans) // Kopia only logs these
	// Skip checkpoints of interrupted backups.
	mans = slices.DeleteFunc(mans, func(m *snapshot.Manifest) bool { return m.IncompleteReason != "" })
	slices.SortFunc(mans, func(a, b *snapshot.Manifest) int {
		return a.StartTime.ToTime().Compare(b.StartTime.ToTime())
	})
	return mans, lost, nil
}

// Restore writes a backup's contents into the folder dest, creating it if
// needed. It refuses a folder inside the repository. If something in the backup
// can't be restored it goes on with the rest, and then returns a *NotRestored.
func (r *Repo) Restore(ctx context.Context, id, dest string, opt RestoreOptions) error {
	return r.watch.run(ctx, func(ctx context.Context) error { return r.restore(ctx, id, dest, opt) })
}

func (r *Repo) restore(ctx context.Context, id, dest string, opt RestoreOptions) error {
	man, err := snapshot.LoadSnapshot(ctx, r.rep, manifest.ID(id))
	if err != nil {
		return fmt.Errorf("finding backup %q: %w", id, err)
	}
	dest, err = filepath.Abs(dest)
	if err != nil {
		return err
	}
	if r.path != "" && Contains(r.path, dest) {
		return fmt.Errorf("%s is inside the backup repository at %s: restore to another folder", dest, r.path)
	}
	return r.restoreTo(ctx, man.RootEntry, dest, opt)
}

func (cfg Config) check() error {
	if (cfg.Path == "") == (cfg.S3 == nil) {
		return errors.New("the backup target must be either a folder or S3 storage")
	}
	return nil
}

// checkEmpty returns an error unless the target exists and holds nothing.
func checkEmpty(ctx context.Context, cfg Config) error {
	if cfg.S3 != nil {
		return checkS3Empty(ctx, cfg.S3)
	}
	entries, err := os.ReadDir(cfg.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrTargetMissing, cfg.Path)
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%w: %s", ErrTargetNotEmpty, cfg.Path)
	}
	return nil
}

func openStorage(ctx context.Context, cfg Config, create bool) (blob.Storage, error) {
	if cfg.S3 != nil {
		return openS3(ctx, cfg.S3, create)
	}
	path, err := filepath.Abs(cfg.Path)
	if err != nil {
		return nil, err
	}
	if !create {
		return newGuardedFolder(ctx, &filesystem.Options{Path: path}, false)
	}
	st, err := filesystem.New(ctx, &filesystem.Options{Path: path}, true)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrTargetMissing, path)
	}
	return st, err
}

// layoutFile says how a repository's files are divided over folders. If it's
// missing, Kopia writes one, even when only reading, with another division than
// new repositories have. Then it finds no backups. defaultLayout is what it
// writes for a new repository.
const (
	layoutFile    = sharded.ParametersFile
	defaultLayout = `{"default":[1,3],"maxNonShardedLength":20}`
)

// checkLayout returns an error if a folder has a repository without its layout.
func checkLayout(path string) error {
	_, err := os.Stat(filepath.Join(path, layoutFile))
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrTargetMissing, path)
	}
	return fmt.Errorf("the repository at %s is incomplete: its hidden file %s is missing. "+
		"If this is a copy, copy the original again with its hidden files. "+
		"If there is no original any more, make that file and put this in it: %s", path, layoutFile, defaultLayout)
}

// repositoryID reads the ID straight from the target.
func repositoryID(ctx context.Context, cfg Config) (string, error) {
	data, err := readFormat(ctx, cfg)
	if err != nil {
		return "", err
	}
	return parseID(data)
}

func parseID(data []byte) (string, error) {
	f, err := format.ParseKopiaRepositoryJSON(data)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrNotARepository, err)
	}
	if len(f.UniqueID) == 0 {
		return "", fmt.Errorf("%w: it has no ID", ErrNotARepository)
	}
	return hex.EncodeToString(f.UniqueID), nil
}

// readFormat reads the object that identifies the repository. It doesn't go
// through Kopia's storage layer, which writes a file to a folder even when
// reading.
func readFormat(ctx context.Context, cfg Config) ([]byte, error) {
	if cfg.S3 != nil {
		return readS3Format(ctx, cfg.S3)
	}
	root, err := os.OpenRoot(cfg.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrTargetMissing, cfg.Path)
	} else if err != nil {
		return nil, err
	}
	defer root.Close()
	return readFolderFormat(root)
}

func readFolderFormat(root *os.Root) ([]byte, error) {
	data, err := root.ReadFile(format.KopiaRepositoryBlobID + ".f")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNotARepository, root.Name())
	}
	return data, err
}

func isZero(key recoverykey.Key) bool { return key.Group(1) == "" }

func openError(err error) error {
	if errors.Is(err, kopia.ErrInvalidPassword) {
		return ErrWrongKey
	}
	return fmt.Errorf("opening repository: %w", err)
}

// backupPolicy is used instead of any policy stored in the repository, so that
// nothing outside Kauri changes what gets backed up.
func backupPolicy(opt BackupOptions) *policy.Tree {
	p := *excludePolicy(opt.Exclude)
	p.CompressionPolicy.CompressorName = "zstd"
	if runtime.GOOS == "windows" {
		// Report junctions and other links Kopia can't store. Elsewhere the
		// unsupported types are sockets, pipes and devices, which hold no data.
		p.ErrorHandlingPolicy.IgnoreUnknownTypes = policy.NewOptionalBool(false)
	}
	return sourcePolicy(&p)
}

func toBackup(m *snapshot.Manifest) Backup {
	b := Backup{
		ID:     string(m.ID),
		Host:   m.Source.Host,
		Source: m.Source.Path,
		Start:  m.StartTime.ToTime(),
		End:    m.EndTime.ToTime(),
	}
	if m.RootEntry == nil || m.RootEntry.DirSummary == nil {
		return b
	}
	s := m.RootEntry.DirSummary
	b.Files, b.Bytes = int(s.TotalFileCount), s.TotalFileSize
	b.ProblemCount = s.FatalErrorCount + s.IgnoredErrorCount
	for _, e := range s.FailedEntries {
		b.Problems = append(b.Problems, Problem{Path: e.EntryPath, Message: e.Error})
	}
	return b
}
