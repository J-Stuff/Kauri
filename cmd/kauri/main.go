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
	"slices"
	"strings"
	"syscall"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/api"
	"github.com/j-stuff/kauri/internal/elevate"
)

const usage = `usage: kauri <command>

Commands that change or read backups need administrator rights: use sudo, or a
prompt opened with "Run as administrator".

  kauri status

  kauri repo create NAME <target> --kit FILE    make a new repository
  kauri repo confirm NAME                       show that its recovery kit is saved
  kauri repo connect NAME <target>              use a repository that already exists
  kauri repo kit NAME --kit FILE                write its recovery kit again
  kauri repo forget NAME                        stop using it and delete its key here;
                                                its backups stay

    <target> is one of:
      --path FOLDER [--smb-user USER]
          Windows can log in to a share: --path \\nas\backup\kauri
      --s3-endpoint HOST --s3-bucket BUCKET [--s3-prefix FOLDER]
          [--s3-region REGION] [--s3-ca FILE]

  kauri job set NAME --repo REPO --source FOLDER [--source FOLDER]... [--new]
      [--schedule "daily 02:00" | "every 6h" | manual]
      [--require-snapshot | --no-snapshot]
      [--keep-latest N] [--keep-hourly N] [--keep-daily N] [--keep-weekly N]
      [--keep-monthly N] [--keep-annual N] [--exclude PATTERN]...

    Without a --keep option every backup is kept. With any, a good backup is
    followed by deleting those of the same folder that no option covers.
    --keep-daily 7 keeps the last backup of each of the last 7 days that have
    one. The other periods work the same way.
    Setting a job again replaces all of its options. With --new that fails.

    Kauri reads files from a snapshot of the disk where the system can make one,
    so that programs can keep using them. Otherwise it reads them as they are.
    --require-snapshot makes the backup fail instead.

    --exclude leaves files out, with patterns like those in a .gitignore file.
    Quote them, use / between folders, and mind upper and lower case. On Linux,
    use single quotes: a double-quoted ! can fail there.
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

  kauri restore --kit FILE [<target>]           list the backups with only a kit
  kauri restore --kit FILE [<target>] BACKUP-ID FOLDER [--overwrite]

    With --kit, this works on any computer, without the service. Besides the
    kit, you need what it leaves out: the two keys for S3 storage, and --s3-ca if
    that has its own certificate authority, or --smb-user and the password for a
    file share. Give a <target> if the backups aren't where the kit says, such as
    when the disk has another drive letter or mount point.

  kauri check REPO [--full] [--accept-missing]  can the backups still be restored?
  kauri check --kit FILE [<target>] [--full]    the same with only a kit

    This changes nothing. It finds data that has gone missing from a repository or
    was cut short, and says which files can't be restored. With --full it also
    reads all data, which is the only way to find what has changed. That can take
    hours, and S3 storage may charge for the download.

    With REPO, it also says which backups made by this computer are missing. If
    someone deleted them on purpose, --accept-missing stops that for the ones that
    the last check found.

    Once a job has run, Kauri does a check without --full of its repository by
    itself every week, and kauri status says what it found.

  kauri service run [--state FOLDER]            run the background service
  kauri version

Every command except version also takes --address, to use a service that isn't at
the usual address. With --kit there is no service, so that is refused.
`

// errUsage means the command line made no sense.
var errUsage = errors.New("wrong usage")

func main() {
	args := os.Args[1:]
	do := run
	if last := len(args) - 1; last >= 0 && strings.HasPrefix(args[last], elevate.Flag) {
		channel := strings.TrimPrefix(args[last], elevate.Flag)
		args = args[:last]
		do = func(args []string) error { return runForWindow(channel, args) }
	}
	err := do(args)
	if err == errUsage {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if errors.Is(err, errUsage) {
		fmt.Fprintf(os.Stderr, "kauri: %s\nTo see how it works: kauri help\n", plain(err.Error()))
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "kauri:", plain(err.Error()))
		os.Exit(1)
	}
}

func run(args []string) error {
	if forSomeoneElse() && slices.ContainsFunc(args, misleads) {
		return errors.New("a name with a line break or another invisible character in it can't be approved by an administrator: rename it, or run the command with sudo in a terminal")
	}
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
		"check":        check,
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

// parse returns the arguments, and checks that there are n of them or as many as
// one of the others. Flags can come before or after them.
func (o *options) parse(args []string, n int, others ...int) ([]string, error) {
	o.VisitAll(func(f *flag.Flag) {
		if f.Name != "source" && f.Name != "exclude" {
			f.Value = &once{Value: f.Value}
		}
	})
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
	if len(found) != n && !slices.Contains(others, len(found)) {
		return nil, errUsage
	}
	return found, nil
}

// once is a flag that can only be given once. All but the last would do nothing,
// and could hide what does from whoever approves the command.
type once struct {
	flag.Value
	given bool
}

func (o *once) Set(s string) error {
	if o.given {
		return errors.New("given twice")
	}
	o.given = true
	return o.Value.Set(s)
}

// IsBoolFlag tells the flag package whether the flag goes without a value.
func (o *once) IsBoolFlag() bool {
	b, ok := o.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

// withoutService refuses what a command with a recovery kit would ignore.
func (o *options) withoutService() (err error) {
	o.Visit(func(f *flag.Flag) {
		if f.Name == "address" {
			err = fmt.Errorf("%w: --address doesn't go with --kit, which needs no service", errUsage)
		}
	})
	return err
}

// caller is one of the api package's endpoints.
type caller[Req, Resp any] interface {
	Call(context.Context, *api.Client, Req) (Resp, error)
}

// call asks the service for something. Ctrl+C cancels it.
func call[Req, Resp any](o *options, e caller[Req, Resp], req Req) (resp Resp, err error) {
	err = cancellable(func(ctx context.Context) error {
		resp, err = e.Call(ctx, api.NewClient(o.address), req)
		return err
	})
	if errors.Is(err, fs.ErrPermission) {
		err = errNotAdmin()
	}
	return resp, err
}

// cancellable runs something that Ctrl+C cancels. So does closing the terminal,
// unless the command was started with nohup.
func cancellable(do func(context.Context) error) error {
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	base, cancelled := context.Background(), errors.New("cancelled")
	if window != nil {
		base, cancelled = window.Context(), elevate.ErrStopped
	}
	ctx, stop := signal.NotifyContext(base, signals...)
	defer stop()
	err := do(ctx)
	if ctx.Err() != nil && !errors.Is(err, agent.ErrLeftBehind) {
		return cancelled
	}
	return err
}

func errNotAdmin() error {
	if runtime.GOOS == "windows" {
		return errors.New(`this needs administrator rights: open a prompt with "Run as administrator"`)
	}
	return errors.New("this needs administrator rights: use sudo")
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
