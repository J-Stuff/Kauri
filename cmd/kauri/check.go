// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/api"
	"github.com/j-stuff/kauri/internal/repo"
)

func check(args []string) error {
	o := newOptions()
	full, kitFile, target := o.Bool("full", false, ""), o.String("kit", "", ""), o.target()
	accept := o.Bool("accept-missing", false, "")
	names, err := o.parse(args, 1, 0)
	if err != nil {
		return err
	}
	if (len(names) == 0) != (*kitFile != "") || *kitFile == "" && *target != (targetFlags{}) || *kitFile != "" && *accept {
		return errUsage
	}
	if *kitFile != "" {
		if err := o.withoutService(); err != nil {
			return err
		}
		return useKit(*kitFile, target, func(ctx context.Context, r *repo.Repo) error {
			res, err := r.Check(ctx, *full)
			if err != nil {
				return err
			}
			return showCheck(os.Stdout, "", res, *full)
		})
	}
	res, err := call(o, api.Check, api.CheckRequest{Repository: names[0], Full: *full, AcceptMissing: *accept})
	if err != nil {
		return err
	}
	return showCheck(os.Stdout, names[0], res, *full)
}

// showCheck prints what a check found. Damage is an error, and so is finding no
// backups at all.
func showCheck(w io.Writer, repository string, res repo.CheckResult, full bool) error {
	for _, d := range res.Damaged {
		fmt.Fprintf(w, "%s  %s  backup %s", date(d.Start), show(d.Source), show(d.ID))
		if d.Missing {
			fmt.Fprintln(w, " is missing") // missingAdvice says the rest once for all
			continue
		}
		fmt.Fprintln(w)
		switch faultOf(d) {
		case unread:
			fmt.Fprintf(w, "  %d files or folders in it couldn't be read:\n", d.ProblemCount)
		default:
			fmt.Fprintf(w, "  %d files or folders in it can't be restored:\n", d.ProblemCount)
		}
		for _, p := range d.Problems {
			fmt.Fprintf(w, "    %s: %s\n", show(p.Path), show(p.Message))
		}
		if more := d.ProblemCount - len(d.Problems); more > 0 {
			fmt.Fprintf(w, "    and %d more\n", more)
		}
	}
	none := errors.New("nothing was checked, because the repository holds no backups. If there were any, the list of them is lost")
	if len(res.Backups) == 0 && len(res.Damaged) == 0 {
		return none
	}
	showNewest(w, res.Backups)
	fmt.Fprintf(w, "Checked %s: ", count(len(res.Backups), "backup"))
	if len(res.Damaged) == 0 {
		if full {
			fmt.Fprintln(w, "all of their data can be read.")
			return nil
		}
		fmt.Fprintln(w, "nothing is missing.")
		fmt.Fprintln(w, "This can't tell whether the contents of a file have changed. To read everything, which can take hours, add --full.")
		return nil
	}
	n := faults(res.Damaged)
	var parts []string
	var err error
	if n[unread] > 0 {
		parts = append(parts, fmt.Sprint(n[unread], " couldn't be read"))
		err = errors.New("some of the backups couldn't be read")
	}
	if n[missing] > 0 {
		parts = append(parts, fmt.Sprint(n[missing], " ", isAre(n[missing]), " missing"))
		err = errors.New("some of the backups are missing")
	}
	if n[damaged] > 0 {
		parts = append(parts, fmt.Sprint(n[damaged], " can't be restored completely"))
		err = errors.New("some of the backups are damaged")
	}
	fmt.Fprintln(w, strings.Join(parts, ", ")+".")
	if n[unread] > 0 {
		fmt.Fprint(w, unreadAdvice)
	}
	if n[damaged] > 0 {
		fmt.Fprint(w, damageAdvice)
	}
	if n[missing] > 0 {
		fmt.Fprintf(w, missingAdvice, repository)
	}
	if n[damaged]+n[missing] > 0 {
		fmt.Fprint(w, newRepositoryAdvice)
	}
	if len(res.Backups) == 0 {
		return none
	}
	return err
}

// showNewest prints how old the newest backup of each folder is. Someone with
// only a kit can't tell otherwise that newer ones are missing.
func showNewest(w io.Writer, list []repo.Backup) {
	if len(list) == 0 {
		return
	}
	type folder struct{ source, host string }
	newest, hosts := map[folder]time.Time{}, map[string]bool{}
	for _, b := range list {
		hosts[b.Host] = true
		if f := (folder{b.Source, b.Host}); b.Start.After(newest[f]) {
			newest[f] = b.Start
		}
	}
	fmt.Fprintln(w, "Newest backup of each folder:")
	for _, f := range slices.SortedFunc(maps.Keys(newest), func(a, b folder) int {
		return cmp.Or(cmp.Compare(a.source, b.source), cmp.Compare(a.host, b.host))
	}) {
		fmt.Fprintf(w, "  %s  %s", date(newest[f]), show(f.source))
		if len(hosts) > 1 {
			fmt.Fprintf(w, "  on %s", show(f.host))
		}
		fmt.Fprintln(w)
	}
}

// fault is what is wrong with a backup.
type fault int

const (
	damaged fault = iota
	unread        // the target gave errors, which may pass
	missing
)

func faultOf(d repo.DamagedBackup) fault {
	switch {
	case d.Missing:
		return missing
	case d.UnreadCount > 0 && d.UnreadCount == d.ProblemCount:
		return unread
	}
	return damaged
}

// faults counts the backups with each fault.
func faults(list []repo.DamagedBackup) map[fault]int {
	n := map[fault]int{}
	for _, d := range list {
		n[faultOf(d)]++
	}
	return n
}

const (
	unreadAdvice = `
What couldn't be read may still be good. The disk or storage gave the errors
above. Solve those first, and then check again.
`
	damageAdvice = `
The other files in the damaged backups can still be restored, as far as this
check can tell.
`
	missingAdvice = `
Kauri made the missing backups and didn't delete them. That is only fine if
someone else did it on purpose. In that case, stop the warning with
  kauri check %s --accept-missing
If nobody did, the repository has lost part of its list of backups.
`
	newRepositoryAdvice = `
Don't rely on this repository for new backups. Another backup doesn't repair it:
Kauri doesn't store data again that it has stored before, even if it's gone now.
Instead, make a new repository in another place with kauri repo create, and use
kauri job set to send the job there. Keep the old one for what it still has. If
it's on a disk, that disk may be failing.
`
)

func isAre(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

func count(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprint(n, " ", what)
}

// repositoryState describes a repository in a few words, with warnings that need
// more room.
func repositoryState(r agent.Repository) (state, warnings string) {
	if r.ConfirmGroup != 0 {
		return "not usable yet: run kauri repo confirm " + r.Name, ""
	}
	state = "ready"
	last := r.Checks.Quick
	if last == nil {
		last = r.Checks.Full
	}
	if last != nil {
		state = "ready, checked " + date(last.Start)
		if last.Backups == 0 {
			state = "held no backups when checked " + date(last.Start)
		}
	}
	var w strings.Builder
	if f := r.Checks.Failed; f != nil {
		state = "the last check failed"
		fmt.Fprintf(&w, "WARNING: the check of %s on %s failed: %s\n  To try it again: kauri check %s\n", r.Name, date(f.Start), show(f.Error), r.Name)
	}
	n := faults(r.Checks.Damaged())
	inside := map[fault]int{}
	if c := r.Checks.Full; c != nil {
		inside = faults(c.Damaged)
	}
	command := func(f fault) string {
		if inside[f] > 0 && f != missing {
			return "kauri check " + r.Name + " --full" // a quick check may not see it
		}
		return "kauri check " + r.Name
	}
	if n := n[unread]; n > 0 {
		state = "can't be read"
		fmt.Fprintf(&w, "WARNING: %s in %s couldn't be read.\n  To see why, and what to do: %s\n", count(n, "backup"), r.Name, command(unread))
	}
	if n := n[missing]; n > 0 {
		state = "DAMAGED"
		fmt.Fprintf(&w, "WARNING: %s %s missing from %s.\n  To see which, and what to do: %s\n", count(n, "backup"), isAre(n), r.Name, command(missing))
	}
	if n := n[damaged]; n > 0 {
		state = "DAMAGED"
		fmt.Fprintf(&w, "WARNING: %s in %s can't be restored completely.\n  To see which files, and what to do: %s\n", count(n, "backup"), r.Name, command(damaged))
	}
	return state, w.String()
}
