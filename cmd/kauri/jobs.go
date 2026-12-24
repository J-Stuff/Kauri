// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/api"
	"github.com/j-stuff/kauri/internal/elevate"
	"github.com/j-stuff/kauri/internal/repo"
)

func jobSet(args []string) error {
	o := newOptions()
	var j agent.Job
	o.StringVar(&j.Repository, "repo", "", "")
	o.BoolVar(&j.RequireSnapshot, "require-snapshot", false, "")
	o.BoolVar(&j.NoSnapshot, "no-snapshot", false, "")
	o.Func("source", "", func(s string) error {
		path, err := filepath.Abs(s) // the service has another working folder
		j.Sources = append(j.Sources, path)
		return err
	})
	o.Func("exclude", "", func(s string) error {
		j.Exclude = append(j.Exclude, s)
		return nil
	})
	o.Func("schedule", "", func(s string) (err error) {
		j.Schedule, err = agent.ParseSchedule(s)
		return err
	})
	onlyNew := o.Bool("new", false, "")
	o.IntVar(&j.Keep.Latest, "keep-latest", 0, "")
	o.IntVar(&j.Keep.Hourly, "keep-hourly", 0, "")
	o.IntVar(&j.Keep.Daily, "keep-daily", 0, "")
	o.IntVar(&j.Keep.Weekly, "keep-weekly", 0, "")
	o.IntVar(&j.Keep.Monthly, "keep-monthly", 0, "")
	o.IntVar(&j.Keep.Annual, "keep-annual", 0, "")
	names, err := o.parse(args, 1)
	if err != nil {
		return err
	}
	if j.Repository == "" || len(j.Sources) == 0 {
		return fmt.Errorf("%w: a job needs --repo and --source", errUsage)
	}
	j.Name = names[0]
	if *onlyNew {
		s, err := call(o, api.GetStatus, api.None{})
		if err != nil {
			return err
		}
		if slices.ContainsFunc(s.Jobs, func(old agent.Job) bool { return old.Name == j.Name }) {
			return fmt.Errorf("there is already a job named %q", j.Name)
		}
	}
	if _, err := call(o, api.SetJob, j); err != nil {
		return err
	}
	fmt.Printf("Job %s: schedule %s, keeps %s backups.\n", j.Name, j.Schedule, j.Keep)
	showExclude(j)
	return nil
}

func showExclude(j agent.Job) {
	if len(j.Exclude) > 0 {
		fmt.Printf("Job %s leaves out: %s\n", j.Name, show(strings.Join(j.Exclude, "  ")))
	}
}

func jobRemove(args []string) error {
	o := newOptions()
	names, err := o.parse(args, 1)
	if err != nil {
		return err
	}
	_, err = call(o, api.RemoveJob, api.Name{Name: names[0]})
	return err
}

func backup(args []string) error {
	o := newOptions()
	names, err := o.parse(args, 1)
	if err != nil {
		return err
	}
	run, err := call(o, api.RunJob, api.Name{Name: names[0]})
	if err != nil {
		return err
	}
	for _, r := range run.Results {
		if r.Error == "" {
			fmt.Printf("Backed up %s: %d files, %s, backup %s\n", show(r.Source), r.Files, size(r.Bytes), r.BackupID)
			for _, note := range snapshotNotes(r) {
				fmt.Println(" ", note)
			}
		}
		if missing := missingFiles(r); missing != "" {
			fmt.Fprintf(os.Stderr, "kauri: most files in %s are gone. %s\n", show(r.Source), missing)
		}
		for _, note := range fileNotes(r) {
			fmt.Println(" ", note)
		}
		if r.Warning != "" {
			fmt.Fprintf(os.Stderr, "kauri: a problem with the snapshot of %s: %s\n", show(r.Source), show(r.Warning))
		}
	}
	if run.Warning != "" {
		fmt.Fprintln(os.Stderr, "kauri: the upkeep after the backup failed:", show(run.Warning))
	}
	if run.Error != "" {
		return errors.New(run.Error)
	}
	return nil
}

// missingFiles compares a backup with an earlier one that has far more files.
func missingFiles(r agent.Result) string {
	if r.FilesBefore == 0 {
		return ""
	}
	return fmt.Sprintf("It has %d files, but the backup of %s has %d. If nobody deleted them, is a disk not mounted?",
		r.Files, date(r.Before), r.FilesBefore)
}

// fileNotes names the files that aren't in the backup, or may be wrong in it.
func fileNotes(r agent.Result) (notes []string) {
	list := func(count int, what string, first []string) {
		if count == 0 {
			return
		}
		notes = append(notes, fmt.Sprintf("%d %s:", count, what))
		for _, line := range first {
			notes = append(notes, "  "+line)
		}
		if more := count - len(first); more > 0 {
			notes = append(notes, fmt.Sprintf("  and %d more", more))
		}
	}
	paths := func(p repo.Paths) (lines []string) {
		for _, path := range p.First {
			lines = append(lines, show(path))
		}
		return lines
	}
	var problems []string
	for _, p := range r.Problems {
		problems = append(problems, show(p.Path)+": "+show(p.Message))
	}
	list(r.ProblemCount-r.OnlineOnly.Count, "files or folders were left out", problems)
	list(r.OnlineOnly.Count, "files or folders were left out because they are only online. To back "+
		"them up, have OneDrive, or the program they belong to, keep them on this computer", paths(r.OnlineOnly))
	list(r.Changed.Count, "files changed while they were read, so their copies may be half-changed. "+
		"The next backup reads them again", paths(r.Changed))
	return notes
}

// snapshotNotes says how consistent a backup's files are with each other.
func snapshotNotes(r agent.Result) []string {
	switch {
	case r.Snapshot != "" && len(r.Live) > 0:
		notes := []string{"Read from a snapshot (" + r.Snapshot + "), except these folders, which were read while in use:"}
		for _, folder := range r.Live {
			notes = append(notes, "  "+show(folder))
		}
		return notes
	case r.Snapshot != "":
		return []string{"Read from a snapshot (" + r.Snapshot + ")."}
	case r.NoSnapshot != "":
		return []string{"Read while in use: " + show(r.NoSnapshot)}
	}
	return nil
}

func backups(args []string) error {
	o := newOptions()
	names, err := o.parse(args, 1)
	if err != nil {
		return err
	}
	list, err := call(o, api.ListBackups, api.Name{Name: names[0]})
	if err != nil {
		return err
	}
	return printBackups(list)
}

func printBackups(list []repo.Backup) error {
	if window != nil {
		window.SetResult(elevate.Result{Backups: list})
		return nil
	}
	w := newTable()
	fmt.Fprintln(w, "DATE\tFOLDER\tFILES\tSIZE\tBACKUP ID")
	for _, b := range list {
		files := strconv.Itoa(b.Files)
		if b.ProblemCount > 0 {
			files += fmt.Sprintf(" (%d left out)", b.ProblemCount)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", date(b.Start), show(b.Source), files, size(b.Bytes), show(b.ID))
	}
	return w.Flush()
}

func restore(args []string) error {
	o := newOptions()
	overwrite, kitFile, target := o.Bool("overwrite", false, ""), o.String("kit", "", ""), o.target()
	names, err := o.parse(args, 3, 2, 0)
	if err != nil {
		return err
	}
	if *kitFile != "" {
		if err := o.withoutService(); err != nil {
			return err
		}
		return restoreWithKit(*kitFile, target, names, *overwrite)
	}
	if len(names) != 3 || *target != (targetFlags{}) {
		return errUsage
	}
	folder, err := filepath.Abs(names[2])
	if err != nil {
		return err
	}
	_, err = call(o, api.Restore, api.RestoreRequest{
		Repository: names[0], BackupID: names[1], Folder: folder, Overwrite: *overwrite,
		ForSomeoneElse: forSomeoneElse(),
	})
	if err != nil {
		return err
	}
	fmt.Printf("Restored to %s.\n", folder)
	return nil
}

func status(args []string) error {
	o := newOptions()
	if _, err := o.parse(args, 0); err != nil {
		return err
	}
	s, err := call(o, api.GetStatus, api.None{})
	if err != nil {
		return err
	}
	if window != nil {
		window.SetResult(elevate.Result{Status: &s})
		return nil
	}
	w, warnings := newTable(), ""
	fmt.Fprintln(w, "REPOSITORY\tLOCATION\tSTATE")
	for _, r := range s.Repositories {
		location := r.Target.Path
		if t := r.Target.S3; t != nil {
			location = strings.TrimSuffix("S3 "+t.Endpoint+" "+t.Bucket+"/"+t.Prefix, "/")
		}
		state, warning := repositoryState(r)
		warnings += warning
		fmt.Fprintf(w, "%s\t%s\t%s\n", r.Name, show(location), state)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	fmt.Println()
	fmt.Fprintln(w, "JOB\tREPOSITORY\tSCHEDULE\tKEEPS\tLAST RUN\tLAST GOOD BACKUP")
	for _, j := range s.Jobs {
		last, good := "never", "never"
		if j.Last != nil {
			last = date(j.Last.Start) + " " + outcome(*j.Last)
		}
		if !j.LastSuccess.IsZero() {
			good = date(j.LastSuccess)
		}
		if j.Name == s.Running {
			last = "running since " + date(s.RunningSince)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", j.Name, j.Repository, j.Schedule, j.Keep, last, good)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, j := range s.Jobs {
		showExclude(j)
	}
	if warnings != "" {
		fmt.Print("\n", warnings)
	}
	return nil
}

func outcome(r agent.Run) string {
	if r.Offline {
		return "skipped: disk not connected"
	}
	if r.Error != "" {
		return "failed"
	}
	left, online, changed, snapshot, gone := 0, 0, 0, false, false
	for _, res := range r.Results {
		gone = gone || res.FilesBefore > 0
		left += res.ProblemCount
		online += res.OnlineOnly.Count
		changed += res.Changed.Count
		snapshot = snapshot || res.Warning != ""
	}
	var notes []string
	if gone {
		notes = append(notes, "most files are gone since an earlier backup")
	}
	if left > 0 {
		note := fmt.Sprintf("%d files or folders were left out", left)
		if online > 0 {
			note += fmt.Sprintf(" (%d are only online)", online)
		}
		notes = append(notes, note)
	}
	if changed > 0 {
		notes = append(notes, fmt.Sprintf("%d files changed while they were read", changed))
	}
	if snapshot {
		notes = append(notes, "there was a problem with a snapshot")
	}
	if r.Warning != "" {
		notes = append(notes, "the upkeep after it failed")
	}
	if len(notes) == 0 {
		return "ok"
	}
	return "ok, but " + strings.Join(notes, "; ")
}

func newTable() *tabwriter.Writer { return tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0) }

func date(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }

// plain makes text of several lines safe to print. See show.
func plain(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		if r == '\n' || unicode.IsPrint(r) && !(r == utf8.RuneError && n == 1) {
			b.WriteString(s[:n])
		} else {
			b.WriteString(strings.Trim(strconv.Quote(s[:n]), `"`))
		}
		s = s[n:]
	}
	return b.String()
}

// show makes a file name safe to print. A name can contain codes that make a
// terminal hide or change what it shows.
func show(s string) string {
	if strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(s)
	}
	return s
}

func size(n int64) string {
	if n < 1000 {
		return fmt.Sprintf("%d B", n)
	}
	f, unit := float64(n), -1
	for f >= 1000 && unit < 5 {
		f /= 1000
		unit++
	}
	return fmt.Sprintf("%.1f %cB", f, "kMGTPE"[unit])
}
