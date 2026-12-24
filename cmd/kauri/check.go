// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/api"
	"github.com/j-stuff/kauri/internal/repo"
)

func check(args []string) error {
	o := newOptions()
	full, kitFile, target := o.Bool("full", false, ""), o.String("kit", "", ""), o.target()
	names, err := o.parse(args, 1, 0)
	if err != nil {
		return err
	}
	if (len(names) == 0) != (*kitFile != "") || *kitFile == "" && *target != (targetFlags{}) {
		return errUsage
	}
	if *kitFile != "" {
		return useKit(*kitFile, target, func(ctx context.Context, r *repo.Repo) error {
			res, err := r.Check(ctx, *full)
			if err != nil {
				return err
			}
			return showCheck(res, *full)
		})
	}
	res, err := call(o, api.Check, api.CheckRequest{Repository: names[0], Full: *full})
	if err != nil {
		return err
	}
	return showCheck(res, *full)
}

// showCheck prints what a check found. Damage is an error.
func showCheck(res repo.CheckResult, full bool) error {
	for _, d := range res.Damaged {
		fmt.Printf("%s  %s  backup %s\n", date(d.Start), show(d.Source), show(d.ID))
		fmt.Printf("  %d files or folders in it can't be restored:\n", d.ProblemCount)
		for _, p := range d.Problems {
			fmt.Printf("    %s: %s\n", show(p.Path), show(p.Message))
		}
		if more := d.ProblemCount - len(d.Problems); more > 0 {
			fmt.Printf("    and %d more\n", more)
		}
	}
	fmt.Printf("Checked %s: ", count(len(res.Backups), "backup"))
	if len(res.Damaged) == 0 {
		if full {
			fmt.Println("all of their data can be read.")
			return nil
		}
		fmt.Println("nothing is missing.")
		fmt.Println("This can't tell whether the contents of a file have changed. To read everything, which can take hours, add --full.")
		return nil
	}
	fmt.Printf("%d can't be restored completely.\n", len(res.Damaged))
	fmt.Print(damageAdvice)
	return errors.New("some of the backups are damaged")
}

const damageAdvice = `
The other files in these backups can still be restored, as far as this check can
tell.

Don't rely on this repository for new backups. Another backup doesn't repair it:
Kauri doesn't store data again that it has stored before, even if it's gone now.
Instead, make a new repository in another place with kauri repo create, and use
kauri job set to send the job there. Keep the old one for what it still has. If
it's on a disk, that disk may be failing.
`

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
	}
	var w strings.Builder
	if f := r.Checks.Failed; f != nil {
		state = "the last check failed"
		fmt.Fprintf(&w, "WARNING: the check of %s on %s failed: %s\n  To try it again: kauri check %s\n", r.Name, date(f.Start), show(f.Error), r.Name)
	}
	if damaged := r.Checks.Damaged(); len(damaged) > 0 {
		state = "DAMAGED"
		full := ""
		if c := r.Checks.Full; c != nil && len(c.Damaged) > 0 {
			full = " --full" // a quick check may not see it
		}
		fmt.Fprintf(&w, "WARNING: %s in %s can't be restored completely.\n  To see which files, and what to do: kauri check %s%s\n",
			count(len(damaged), "backup"), r.Name, r.Name, full)
	}
	return state, w.String()
}
