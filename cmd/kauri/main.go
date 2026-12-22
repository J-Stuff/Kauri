// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

// Command kauri backs up and restores files. It is both the background service
// and the command line that controls it.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"

	"github.com/j-stuff/kauri/internal/api"
)

const usage = `usage: kauri <command>

Commands that change or read backups need administrator rights: use sudo, or a
prompt opened with "Run as administrator".

  kauri status

  kauri repo create NAME <target> --kit FILE    make a new repository
  kauri repo confirm NAME                       show that its recovery kit is saved
  kauri repo connect NAME <target>              use a repository that already exists
  kauri repo kit NAME --kit FILE                write its recovery kit again
  kauri repo forget NAME                        stop using it; its backups stay

    <target> is one of:
      --path FOLDER [--smb-user USER]
          Windows can log in to a share: --path \\nas\backup\kauri
      --s3-endpoint HOST --s3-bucket BUCKET [--s3-prefix FOLDER]
          [--s3-region REGION] [--s3-ca FILE]

  kauri job set NAME --repo REPO --source FOLDER [--source FOLDER]...
      [--schedule "daily 02:00" | "every 6h" | manual]
      [--require-snapshot | --no-snapshot]
      [--keep-latest N] [--keep-hourly N] [--keep-daily N] [--keep-weekly N]
      [--keep-monthly N] [--keep-annual N] [--exclude PATTERN]...

    Without a --keep option every backup is kept. With any, a good backup is
    followed by deleting those of the same folder that no option covers.
    Setting a job again replaces all of its options.

    Kauri reads files from a snapshot of the disk where the system can make one,
    so that programs can keep using them. Otherwise it reads them as they are.
    --require-snapshot makes the backup fail instead.

    --exclude leaves files out, with patterns like those in a .gitignore file.
    Quote them, use / between folders, and mind upper and lower case:
      "*.tmp"    these files, in every folder
      "cache/"   every folder with this name
      "/cache"   only the one directly in the source folder
      "!a.tmp"   but do back this up, after a pattern that leaves it out. In a
                 folder that is itself left out this does nothing: to keep one
                 file of a folder, use "/cache/*" and then "!/cache/a.txt"

  kauri job remove NAME                         its backups stay

  kauri backup JOB                              run a job now
  kauri backups REPO                            list the backups in a repository
  kauri restore REPO BACKUP-ID FOLDER [--overwrite]

  kauri service run [--state FOLDER]            run the background service
  kauri version

Every command except version also takes --address, to use a service that isn't at
the usual address.
`

// errUsage means the command line made no sense.
var errUsage = errors.New("wrong usage")

func main() {
	err := run(os.Args[1:])
	if err == errUsage {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if errors.Is(err, errUsage) {
		fmt.Fprintf(os.Stderr, "kauri: %v\nTo see how it works: kauri help\n", err)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "kauri:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	commands := map[string]func([]string) error{
		"status":       status,
		"repo create":  repoCreate,
		"repo confirm": repoConfirm,
		"repo connect": repoConnect,
		"repo kit":     repoKit,
		"repo forget":  repoForget,
		"job set":      jobSet,
		"job remove":   jobRemove,
		"backup":       backup,
		"backups":      backups,
		"restore":      restore,
		"service run":  serviceRun,
		"version":      func([]string) error { fmt.Println(version()); return nil },
		"help":         func([]string) error { fmt.Print(usage); return nil },
	}
	for words := 1; words <= min(2, len(args)); words++ {
		if command := commands[strings.Join(args[:words], " ")]; command != nil {
			return command(args[words:])
		}
	}
	return errUsage
}

// options reads a command's flags and arguments.
type options struct {
	*flag.FlagSet
	address string
}

func newOptions() *options {
	o := &options{FlagSet: flag.NewFlagSet("", flag.ContinueOnError)}
	o.SetOutput(io.Discard) // main prints errors
	o.StringVar(&o.address, "address", api.DefaultAddress, "")
	return o
}

// parse returns exactly n arguments. Flags can come before or after them.
func (o *options) parse(args []string, n int) ([]string, error) {
	var found []string
	for {
		if err := o.Parse(args); err != nil {
			return nil, fmt.Errorf("%w: %w", errUsage, err)
		}
		if o.NArg() == 0 {
			break
		}
		found, args = append(found, o.Arg(0)), o.Args()[1:]
	}
	if len(found) != n {
		return nil, errUsage
	}
	return found, nil
}

// caller is one of the api package's endpoints.
type caller[Req, Resp any] interface {
	Call(context.Context, *api.Client, Req) (Resp, error)
}

// call asks the service for something. Ctrl+C cancels it.
func call[Req, Resp any](o *options, e caller[Req, Resp], req Req) (Resp, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	resp, err := e.Call(ctx, api.NewClient(o.address), req)
	switch {
	case ctx.Err() != nil:
		err = errors.New("cancelled")
	case errors.Is(err, fs.ErrPermission) && runtime.GOOS == "windows":
		err = errors.New(`this needs administrator rights: open a prompt with "Run as administrator"`)
	case errors.Is(err, fs.ErrPermission):
		err = errors.New("this needs administrator rights: use sudo")
	}
	return resp, err
}

// packageVersion is set by packaging/build.sh.
var packageVersion string

func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "kauri (unknown version)"
	}
	s := "kauri " + cmp.Or(packageVersion, info.Main.Version)
	for _, d := range info.Deps {
		if d.Path == "github.com/kopia/kopia" {
			s += ", kopia " + d.Version
		}
	}
	return s
}
