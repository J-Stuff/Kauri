// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/j-stuff/kauri/internal/volume"
	"github.com/kopia/kopia/fs/ignorefs"
	"github.com/kopia/kopia/fs/virtualfs"
	"github.com/kopia/kopia/snapshot/policy"
)

// CheckExclude reports patterns that BackupOptions.Exclude can't use. It also
// refuses those that could never match, because the user would only find out from
// a backup that still has the files.
func CheckExclude(patterns []string) error {
	for _, p := range patterns {
		if err := checkPattern(p); err != nil {
			return fmt.Errorf("can't exclude %q: %w", p, err)
		}
	}
	return nil
}

func checkPattern(p string) error {
	switch {
	case strings.Trim(p, "!/ \t") == "":
		return errors.New("it names no file or folder")
	case strings.ContainsAny(p, "\r\n"):
		return errors.New("it has more than one line")
	case runtime.GOOS == "windows" && (strings.Contains(p, `\`) || filepath.VolumeName(p) != ""):
		return errors.New("write it from the backed-up folder on, with / between folders")
	}
	// Kopia only reads the patterns when it lists a folder.
	dir := ignorefs.New(virtualfs.NewStaticDirectory("", nil), sourcePolicy(excludePolicy([]string{p})))
	it, err := dir.Iterate(context.Background())
	if err != nil {
		return err
	}
	it.Close()
	return nil
}

// excludePolicy leaves out what patterns say and Kauri's own snapshots, nothing
// else: no rules from .kopiaignore files, and folders that are tagged as a cache
// are backed up.
func excludePolicy(patterns []string) *policy.Policy {
	p := *policy.DefaultPolicy
	p.FilesPolicy = policy.FilesPolicy{
		// Last, so that no pattern can bring the snapshots back.
		IgnoreRules:            append(slices.Clone(patterns), volume.Prefix+"*/"),
		IgnoreCacheDirectories: policy.NewOptionalBool(false),
	}
	return &p
}

// sourcePolicy applies p to the whole source folder. Kopia ignores the patterns in
// a policy that is only the default.
func sourcePolicy(p *policy.Policy) *policy.Tree {
	return policy.BuildTree(map[string]*policy.Policy{".": p}, p)
}
