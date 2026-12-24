// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/term"

	"github.com/j-stuff/kauri/internal/agent"
	"github.com/j-stuff/kauri/internal/api"
	"github.com/j-stuff/kauri/internal/elevate"
	"github.com/j-stuff/kauri/internal/privatedir"
)

// targetFlags are the flags that say where a repository is.
type targetFlags struct {
	path, smbUser, caFile string
	s3                    agent.S3Target
}

func (o *options) target() *targetFlags {
	t := &targetFlags{}
	o.StringVar(&t.path, "path", "", "")
	o.StringVar(&t.smbUser, "smb-user", "", "")
	o.StringVar(&t.s3.Endpoint, "s3-endpoint", "", "")
	o.StringVar(&t.s3.Bucket, "s3-bucket", "", "")
	o.StringVar(&t.s3.Prefix, "s3-prefix", "", "")
	o.StringVar(&t.s3.Region, "s3-region", "", "")
	o.StringVar(&t.caFile, "s3-ca", "", "")
	return t
}

// request turns the flags into a request, and asks for a password or the S3
// keys if needed. They aren't flags because other users can see a program's flags.
func (t *targetFlags) request(name string) (api.NewRepository, error) {
	r := api.NewRepository{Name: name}
	usesS3 := t.s3 != agent.S3Target{} || t.caFile != ""
	switch {
	case t.path != "" && usesS3:
		return r, fmt.Errorf("%w: use --path or the --s3 flags, not both", errUsage)
	case t.path == "" && t.smbUser != "":
		return r, fmt.Errorf("%w: --smb-user goes with --path", errUsage)
	case t.path != "":
		var err error
		if r.Target.Path, err = filepath.Abs(t.path); err != nil || t.smbUser == "" {
			return r, err
		}
		r.Credentials.SMBUser = t.smbUser
		r.Credentials.SMBPassword, err = askPassword(elevate.SMBPassword, "Password of "+t.smbUser+": ")
		return r, err
	case t.s3.Endpoint == "" || t.s3.Bucket == "":
		return r, fmt.Errorf("%w: say where the repository is, with --path or with --s3-endpoint and --s3-bucket", errUsage)
	}
	if t.caFile != "" {
		pem, err := os.ReadFile(t.caFile)
		if err != nil {
			return r, err
		}
		t.s3.RootCA = string(pem)
	}
	r.Target.S3 = &t.s3
	var err error
	if r.Credentials.S3AccessKey, err = askSecret(elevate.S3AccessKey, "S3 access key: "); err != nil {
		return r, err
	}
	r.Credentials.S3SecretKey, err = askSecret(elevate.S3SecretKey, "S3 secret key: ")
	return r, err
}

func repoCreate(args []string) error {
	o := newOptions()
	target, kitFile := o.target(), o.String("kit", "", "")
	names, err := o.parse(args, 1)
	if err != nil {
		return err
	}
	req, err := target.request(names[0])
	if err != nil {
		return err
	}
	// Made before the repository, so that a kit that can't be saved is found
	// out while there is nothing to lose.
	file, err := newKitFile(*kitFile)
	if err != nil {
		return err
	}
	kit, err := call(o, api.CreateRepository, req)
	if err != nil {
		if file != nil {
			err = errors.Join(err, file.Close(), os.Remove(file.Name()))
		}
		return err
	}
	if err := saveKit(file, kit); err != nil {
		return fmt.Errorf("the repository was made, but its recovery kit wasn't saved: %w\nTry: kauri repo kit %s --kit FILE", err, names[0])
	}
	fmt.Printf("Made repository %s.\n", names[0])
	if kit.Warning != "" {
		fmt.Println("Warning:", show(kit.Warning))
	}
	return confirm(o, names[0], kit.ConfirmGroup)
}

func repoConfirm(args []string) error {
	o := newOptions()
	names, err := o.parse(args, 1)
	if err != nil {
		return err
	}
	s, err := call(o, api.GetStatus, api.None{})
	if err != nil {
		return err
	}
	for _, r := range s.Repositories {
		if r.Name != names[0] {
			continue
		}
		if r.ConfirmGroup == 0 {
			fmt.Printf("Repository %s is ready to use.\n", r.Name)
			return nil
		}
		return confirm(o, r.Name, r.ConfirmGroup)
	}
	return fmt.Errorf("there is no repository named %q", names[0])
}

// confirm asks for one group of the recovery key, which shows that someone can
// read the kit.
func confirm(o *options, name string, group int) error {
	askGroup := func(string) (string, error) { return ask(fmt.Sprintf("Type group %d of its recovery key: ", group)) }
	if window != nil {
		askGroup = func(problem string) (string, error) { return window.AskKitGroup(group, problem) }
	} else {
		fmt.Printf("Move the recovery kit off this computer, or print it. Then open that copy.\n")
	}
	for problem := ""; ; {
		typed, err := askGroup(problem)
		if err != nil {
			return fmt.Errorf("repository %s can't be used until its recovery kit is confirmed: %w\nTo do that later: kauri repo confirm %s", name, err, name)
		}
		_, err = call(o, api.ConfirmRepository, api.Confirmation{Name: name, Typed: typed})
		if err == nil {
			fmt.Printf("Repository %s is ready to use.\n", name)
			return nil
		}
		if problem = err.Error(); window == nil {
			fmt.Println(plain(problem))
		}
	}
}

func repoConnect(args []string) error {
	o := newOptions()
	target := o.target()
	names, err := o.parse(args, 1)
	if err != nil {
		return err
	}
	req, err := target.request(names[0])
	if err != nil {
		return err
	}
	if req.RecoveryKey, err = askSecret(elevate.RecoveryKey, "Recovery key: "); err != nil {
		return err
	}
	if _, err := call(o, api.ConnectRepository, req); err != nil {
		return err
	}
	fmt.Printf("Repository %s is ready to use.\n", names[0])
	return nil
}

func repoKit(args []string) error {
	o := newOptions()
	kitFile := o.String("kit", "", "")
	names, err := o.parse(args, 1)
	if err != nil {
		return err
	}
	kit, err := call(o, api.RecoveryKit, api.Name{Name: names[0]})
	if err != nil {
		return err
	}
	file, err := newKitFile(*kitFile)
	if err != nil {
		return err
	}
	return saveKit(file, kit)
}

func repoForget(args []string) error {
	o := newOptions()
	names, err := o.parse(args, 1)
	if err != nil {
		return err
	}
	name := names[0]
	fmt.Printf("This deletes this computer's copy of the recovery key of %s. The backups stay, but from then on only\n"+
		"its recovery kit can open them. To save another kit first: kauri repo kit %s --kit FILE\n", show(name), show(name))
	if typed, err := ask("Type the name of the repository to go on: "); err != nil || typed != name {
		return errors.Join(err, errors.New("nothing was changed"))
	}
	if _, err := call(o, api.ForgetRepository, api.Name{Name: name}); err != nil {
		return err
	}
	fmt.Printf("Repository %s and its key are gone from this computer.\n", show(name))
	return nil
}

// newKitFile creates the file for a recovery kit. It never replaces a file,
// which could be the only kit of another repository. There is no file for a
// window, which saves the kit itself.
func newKitFile(path string) (*os.File, error) {
	if window != nil {
		if path != "" {
			return nil, fmt.Errorf("%w: a window saves the recovery kit itself", errUsage)
		}
		return nil, nil
	}
	if path == "" {
		return nil, fmt.Errorf("%w: say where to save the recovery kit, with --kit FILE", errUsage)
	}
	path, err := filepath.Abs(path) // saveKit prints it
	if err != nil {
		return nil, err
	}
	return privatedir.CreateFile(path)
}

func saveKit(file *os.File, kit agent.Kit) error {
	if window != nil {
		return window.SendKit(kit)
	}
	_, err := io.WriteString(file, kit.Text)
	if err == nil {
		err = file.Sync()
	}
	// With sudo the file would belong to root, and the person who needs to print
	// it couldn't open it.
	uid, uidErr := strconv.Atoi(os.Getenv("SUDO_UID"))
	gid, gidErr := strconv.Atoi(os.Getenv("SUDO_GID"))
	if err == nil && runtime.GOOS != "windows" && os.Geteuid() == 0 && uidErr == nil && gidErr == nil {
		err = file.Chown(uid, gid)
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	fmt.Printf("Saved the recovery kit to %s.\nAnyone who has it and can reach the backups can read them.\n", file.Name())
	return nil
}

// Shared, because a new reader could lose lines that this one has buffered.
var stdin = bufio.NewReader(os.Stdin)

func ask(question string) (string, error) {
	if window != nil {
		// Standard input is the window's channel here, not a person typing.
		return "", errors.New("this command asks a question, so it only works in a terminal")
	}
	fmt.Print(question)
	line, err := readLine()
	return strings.TrimSpace(line), err
}

func readLine() (string, error) {
	line, err := stdin.ReadString('\n')
	if line == "" && err != nil {
		fmt.Println()
		return "", errors.New("nothing was typed")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// askSecret is ask without showing what is typed. A window has its own words
// for q.
func askSecret(q elevate.Question, question string) (string, error) {
	secret, err := askPassword(q, question)
	return strings.TrimSpace(secret), err
}

// askPassword is askSecret for a password, which may start or end with a space.
func askPassword(q elevate.Question, question string) (string, error) {
	if window != nil {
		return window.Ask(q)
	}
	fmt.Print(question)
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return readLine()
	}
	line, err := term.ReadPassword(fd)
	fmt.Println()
	return string(line), err
}
