// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package window

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/elevate"
)

// The functions here turn what someone filled in into the arguments of a kauri
// command. Values go behind an equals sign, so that one that starts with a dash
// can't be taken for an option. Secrets are never among the arguments.

// Place is where a repository is or should be, and how to log in.
type Place struct {
	Path                 string
	SMBUser, SMBPassword string

	S3                       *agent.S3Target // instead of Path; RootCA isn't used
	S3CAFile                 string
	S3AccessKey, S3SecretKey string
}

func (p Place) flags() ([]string, error) {
	if s3 := p.S3; s3 != nil {
		switch {
		case s3.Endpoint == "" || s3.Bucket == "":
			return nil, errors.New("fill in the server and the bucket")
		case p.S3AccessKey == "" || p.S3SecretKey == "":
			return nil, errors.New("fill in both S3 keys")
		}
		args := []string{"--s3-endpoint=" + s3.Endpoint, "--s3-bucket=" + s3.Bucket}
		if s3.Prefix != "" {
			args = append(args, "--s3-prefix="+s3.Prefix)
		}
		if s3.Region != "" {
			args = append(args, "--s3-region="+s3.Region)
		}
		if p.S3CAFile != "" {
			if err := fullPath("the certificate", p.S3CAFile); err != nil {
				return nil, err
			}
			args = append(args, "--s3-ca="+p.S3CAFile)
		}
		return args, nil
	}
	if err := fullPath("the backups", p.Path); err != nil {
		return nil, err
	}
	args := []string{"--path=" + p.Path}
	if p.SMBUser != "" {
		if p.SMBPassword == "" {
			return nil, errors.New("fill in the password of " + p.SMBUser)
		}
		args = append(args, "--smb-user="+p.SMBUser)
	} else if p.SMBPassword != "" {
		return nil, errors.New("fill in the user name that goes with the password")
	}
	return args, nil
}

// fullPath checks a path, because the command runs in another folder.
func fullPath(what, path string) error {
	switch {
	case path == "":
		return fmt.Errorf("say where %s should be", what)
	case !filepath.IsAbs(path):
		return fmt.Errorf("%s isn't a full path", Show(path))
	}
	return nil
}

// Answer answers a command's question about how to log in.
func (p Place) Answer(q elevate.Question) (string, error) {
	switch q {
	case elevate.SMBPassword:
		return p.SMBPassword, nil
	case elevate.S3AccessKey:
		return p.S3AccessKey, nil
	case elevate.S3SecretKey:
		return p.S3SecretKey, nil
	}
	return "", fmt.Errorf("the kauri command asked something unexpected: %s", q)
}

// Source is what to restore from: a repository that this computer uses, or one
// that a recovery kit opens.
type Source struct {
	Repository string

	KitFile string // instead of Repository
	Place   Place  // where the kit's backups are now
}

func (s Source) args() (flags, names []string, err error) {
	if s.Repository != "" {
		return nil, []string{s.Repository}, agent.CheckName(s.Repository)
	}
	if s.KitFile == "" {
		return nil, nil, errors.New("choose the recovery kit first")
	}
	if err := fullPath("the recovery kit", s.KitFile); err != nil {
		return nil, nil, err
	}
	// Even if it's what the kit says, because an administrator who approves the
	// command should see it.
	flags, err = s.Place.flags()
	return append([]string{"--kit=" + s.KitFile}, flags...), nil, err
}

// ListBackups lists the backups in a source.
func ListBackups(s Source) ([]string, error) {
	flags, names, err := s.args()
	if err != nil {
		return nil, err
	}
	if s.Repository == "" {
		return append([]string{"restore"}, flags...), nil
	}
	return append([]string{"backups"}, names...), nil
}

// Restore restores a backup to a folder. The command names the folder without
// links: it refuses those, and an administrator should see where the files go.
func Restore(s Source, backupID, folder string, overwrite bool) ([]string, error) {
	flags, names, err := s.args()
	if err != nil {
		return nil, err
	}
	if backupID == "" {
		return nil, errors.New("choose a backup first")
	}
	if err := fullPath("the restored files", folder); err != nil {
		return nil, err
	}
	if overwrite {
		flags = append(flags, "--overwrite")
	} else if list, err := os.ReadDir(folder); err == nil && len(list) > 0 {
		return nil, fmt.Errorf("%s already has files in it: choose an empty folder or a new one", Show(folder))
	}
	return slices.Concat([]string{"restore"}, flags, names, []string{backupID, withoutLinks(folder)}), nil
}

// withoutLinks is where a folder really is, also if it doesn't exist yet.
func withoutLinks(folder string) string {
	if real, err := filepath.EvalSymlinks(folder); err == nil {
		return real
	}
	parent := filepath.Dir(folder)
	if parent == folder {
		return folder
	}
	return filepath.Join(withoutLinks(parent), filepath.Base(folder))
}

// RestoreFolder suggests a folder in home that doesn't exist yet.
func RestoreFolder(home string, now time.Time) string {
	base := filepath.Join(home, "Restored "+now.Format(time.DateOnly))
	for folder, n := base, 2; ; n++ {
		if _, err := os.Lstat(folder); err != nil || n > 100 {
			return folder
		}
		folder = fmt.Sprintf("%s (%d)", base, n)
	}
}

// CreateRepository makes a repository.
func CreateRepository(name string, p Place) ([]string, error) {
	if err := agent.CheckName(name); err != nil {
		return nil, err
	}
	flags, err := p.flags()
	return slices.Concat([]string{"repo", "create"}, flags, []string{name}), err
}

// Job is a job that someone wants to make.
type Job struct {
	Name, Repository string
	Folders          []string
	Schedule         string // as agent.ParseSchedule reads it
	KeepAll          bool   // or a daily, weekly and monthly choice
}

// CreateJob makes a job. It never changes an existing one.
func CreateJob(j Job) ([]string, error) {
	if err := agent.CheckName(j.Name); err != nil {
		return nil, err
	}
	if len(j.Folders) == 0 {
		return nil, errors.New("add at least one folder to back up")
	}
	args := []string{"job", "set", "--new", "--repo=" + j.Repository, "--schedule=" + j.Schedule}
	for _, folder := range j.Folders {
		if err := fullPath("the folder", folder); err != nil {
			return nil, err
		}
		args = append(args, "--source="+folder)
	}
	if !j.KeepAll {
		args = append(args, "--keep-daily=7", "--keep-weekly=4", "--keep-monthly=12")
	}
	return append(args, j.Name), nil
}

// SuggestName makes a name for a job or repository out of a folder's.
func SuggestName(folder, otherwise string) string {
	// Windows folders are also known by names with a backslash, such as D:\.
	base := folder[strings.LastIndexAny(folder, `/\`)+1:]
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return '-'
	}, base)
	name = strings.Trim(name[:min(len(name), 40)], "-")
	if agent.CheckName(name) != nil {
		return otherwise
	}
	return name
}
