// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

// Package window is the part of Kauri's window that doesn't need Qt: what the
// words are, and which kauri commands do the work.
package window

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/repo"
)

// Level says how good or bad something is. The window shows it as an icon next
// to the words.
type Level int

const (
	None Level = iota
	Good
	Busy
	Warning
	Bad
)

// Row is one job in the overview.
type Row struct {
	Name, Repository, Schedule string

	State    string
	Level    Level
	LastGood string // when the last good backup was
}

// Rows says how the jobs are doing.
func Rows(o agent.Overview, now time.Time) []Row {
	var rows []Row
	for _, j := range o.Jobs {
		r := Row{Name: j.Name, Repository: j.Repository, Schedule: schedule(j.Schedule), LastGood: "never"}
		if !j.LastSuccess.IsZero() {
			r.LastGood = when(j.LastSuccess, now)
		}
		r.State, r.Level = state(j, now)
		rows = append(rows, r)
	}
	return rows
}

func state(j agent.JobOverview, now time.Time) (string, Level) {
	switch {
	case !j.Running.IsZero():
		return "Running since " + when(j.Running, now), Busy
	case j.Waiting:
		return "Waiting to start", Busy
	case j.Damaged:
		return "There is a problem with some of its backups", Bad
	case j.LastStart.IsZero():
		return "Hasn't run yet", None
	case j.Offline:
		return "Skipped: its disk isn't connected", Warning
	case j.Failed:
		return "Failed " + when(j.LastEnd, now), Bad
	case j.FilesGone:
		return "Most files are gone since an earlier backup", Warning
	case j.Problems > 0:
		return "Finished, but " + plural(j.Problems, "file was", "files were") + " left out", Warning
	case j.SnapshotWarned:
		return "Backed up, but there was a problem with a snapshot", Warning
	case j.Warned:
		return "Backed up, but the upkeep after it failed", Warning
	case j.CheckFailed:
		return "Backed up, but its backups couldn't be checked", Warning
	}
	return "Good", Good
}

// Summary is one line about all jobs.
func Summary(rows []Row) (string, Level) {
	trouble, worst, good := 0, None, 0
	for _, r := range rows {
		if r.Level >= Warning {
			trouble++
		}
		if r.Level == Good {
			good++
		}
		worst = max(worst, r.Level)
	}
	switch {
	case len(rows) == 0:
		return "Nothing is being backed up yet.", None
	case trouble > 0:
		return plural(trouble, "job needs", "jobs need") + " attention.", worst
	case worst == Busy:
		return "A backup is running or about to start.", Busy
	case good == len(rows):
		return "All backups are good.", Good
	}
	return "Not every job has run yet.", None
}

// Detail is one line of the details of a job.
type Detail struct{ Label, Text string }

// Details is what an administrator may know about a job.
func Details(s agent.Status, name string, now time.Time) []Detail {
	for _, j := range s.Jobs {
		if j.Name == name {
			return details(s, j, now)
		}
	}
	return []Detail{{"Job", fmt.Sprintf("There is no job named %s any more.", name)}}
}

func details(s agent.Status, j agent.Job, now time.Time) []Detail {
	d := []Detail{{"Folders", showAll(j.Sources)}}
	if len(j.Exclude) > 0 {
		d = append(d, Detail{"Leaves out", showAll(j.Exclude)})
	}
	for _, r := range s.Repositories {
		if r.Name == j.Repository {
			d = append(d, Detail{"Backed up to", fmt.Sprintf("%s (%s)", Location(r.Target), r.Name)})
			d = append(d, checks(r)...)
		}
	}
	d = append(d, Detail{"Runs", schedule(j.Schedule)}, Detail{"Keeps", j.Keep.String() + " backups"})
	if j.Last == nil {
		return append(d, Detail{"Last run", "It hasn't run yet."})
	}
	d = append(d, Detail{"Last run", fmt.Sprintf("%s to %s", Date(j.Last.Start), Date(j.Last.End))})
	if j.Last.Error != "" {
		d = append(d, Detail{"What went wrong", Show(j.Last.Error)})
	}
	if j.Last.Warning != "" {
		d = append(d, Detail{"The upkeep after it failed", Show(j.Last.Warning)})
	}
	for _, r := range j.Last.Results {
		if r.FilesBefore > 0 {
			d = append(d, Detail{"Most files are gone", fmt.Sprintf(
				"%s has %d files, but the backup of %s has %d. If nobody deleted them, is a disk not mounted?",
				Show(r.Source), r.Files, Date(r.Before), r.FilesBefore)})
		}
		if r.Warning != "" {
			d = append(d, Detail{"A problem with the snapshot", Show(r.Source) + ": " + Show(r.Warning)})
		}
		list := func(label string, count int, first []string) {
			if more := count - len(first); more > 0 {
				first = append(first, fmt.Sprintf("and %d more", more))
			}
			if count > 0 {
				d = append(d, Detail{label, strings.Join(first, "\n")})
			}
		}
		var problems []string
		for _, p := range r.Problems {
			problems = append(problems, Show(p.Path)+": "+Show(p.Message))
		}
		list("Left out", r.ProblemCount-r.OnlineOnly.Count, problems)
		list("Left out, because they are only online", r.OnlineOnly.Count, showEach(r.OnlineOnly.First))
		list("Changed while they were read", r.Changed.Count, showEach(r.Changed.First))
	}
	good := "never"
	if !j.LastSuccess.IsZero() {
		good = when(j.LastSuccess, now)
	}
	return append(d, Detail{"Last good backup", good})
}

// checks says what is known about whether the backups can still be restored.
func checks(r agent.Repository) (d []Detail) {
	c := r.Checks
	if n := len(c.Damaged()); n > 0 {
		full := ""
		if c.Full != nil && slices.ContainsFunc(c.Full.Damaged, func(d repo.DamagedBackup) bool { return !d.Missing }) {
			full = " --full" // a quick check may not see it
		}
		d = append(d, Detail{"Backups with a problem", fmt.Sprintf(
			"%s damaged, missing or couldn't be read. To see which, and what to do, run as administrator: kauri check %s%s",
			plural(n, "backup is", "backups are"), r.Name, full)})
	}
	if c.Failed != nil {
		d = append(d, Detail{"The last check failed", Date(c.Failed.Start) + ": " + Show(c.Failed.Error)})
	}
	last := c.Quick
	if last == nil {
		last = c.Full
	}
	if last != nil {
		d = append(d, Detail{"Last checked", Date(last.Start)})
	}
	return d
}

// Location says where a repository is.
func Location(t agent.Target) string {
	if t.S3 == nil {
		return Show(t.Path)
	}
	return Show(strings.TrimSuffix("S3 "+t.S3.Endpoint+" "+t.S3.Bucket+"/"+t.S3.Prefix, "/"))
}

// Files says how many files a backup has.
func Files(b repo.Backup) string {
	s := strconv.Itoa(b.Files)
	if b.ProblemCount > 0 {
		s += fmt.Sprintf(" (%d left out)", b.ProblemCount)
	}
	return s
}

// Date shows a time the same way everywhere.
func Date(t time.Time) string { return t.Local().Format("2006-01-02 15:04") }

func when(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	sameDay := func(other time.Time) bool { return t.Format(time.DateOnly) == other.Format(time.DateOnly) }
	switch y, m, d := now.Date(); {
	case sameDay(now):
		return "today " + t.Format("15:04")
	case sameDay(time.Date(y, m, d-1, 12, 0, 0, 0, time.Local)):
		return "yesterday " + t.Format("15:04")
	}
	return Date(t)
}

func schedule(s agent.Schedule) string {
	kind, value, _ := strings.Cut(s.String(), " ")
	if kind == "daily" {
		return "Every day at " + value
	}
	d, err := time.ParseDuration(value)
	switch {
	case kind != "every" || err != nil:
		return "Only when asked"
	case d == time.Hour:
		return "Every hour"
	case d%time.Hour == 0:
		return fmt.Sprintf("Every %d hours", d/time.Hour)
	}
	return "Every " + value
}

func plural(n int, one, more string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, more)
}

// Show makes a file name safe to show. A name can contain codes that hide or
// change what is around it.
func Show(s string) string {
	if strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) && r != '\n' }) {
		return strconv.Quote(s)
	}
	return s
}

func showAll(list []string) string { return strings.Join(showEach(list), "\n") }

func showEach(list []string) (lines []string) {
	for _, s := range list {
		lines = append(lines, Show(s))
	}
	return lines
}

// Sentence makes an error's text fit for a window.
func Sentence(err error) string {
	s := Show(err.Error())
	if s == "" || s[0] == '"' {
		return s
	}
	if !strings.HasSuffix(s, ".") && !strings.HasSuffix(s, "?") {
		s += "."
	}
	first, size := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(first)) + s[size:]
}
