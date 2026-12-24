// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode"

	kfs "github.com/kopia/kopia/fs"
	kopia "github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/snapshot"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// NotRestored is the error of a restore that went on after something in the
// backup couldn't be restored. Everything it doesn't count is there.
type NotRestored struct {
	Folder string

	// Count is how many files and folders are missing, and Problems describes
	// the first of them. A folder counts once, with everything in it.
	Count    int
	Problems []Problem

	// Details is how many files and folders are there, but without the owner,
	// permissions or time from the backup. DetailsProblem describes one.
	Details        int
	DetailsProblem Problem
}

// maxNotRestored is how many problems NotRestored describes.
const maxNotRestored = 100

func (e *NotRestored) Error() string {
	var b strings.Builder
	if e.Count > 0 {
		fmt.Fprintf(&b, "not everything could be restored to %s. Missing (%d):", oneLine(e.Folder), e.Count)
		for _, p := range e.Problems {
			fmt.Fprintf(&b, "\n  %s: %s", oneLine(p.Path), oneLine(p.Message))
		}
		if n := e.Count - len(e.Problems); n > 0 {
			fmt.Fprintf(&b, "\n  and %d more", n)
		}
	} else {
		fmt.Fprintf(&b, "everything was restored to %s, but not with all details.", oneLine(e.Folder))
	}
	if e.Details > 0 {
		fmt.Fprintf(&b, "\nRestored without the owner, permissions or time from the backup (%d), such as\n  %s: %s",
			e.Details, oneLine(e.DetailsProblem.Path), oneLine(e.DetailsProblem.Message))
	}
	return b.String()
}

// oneLine keeps a file's name from passing for something that Kauri says.
func oneLine(s string) string {
	if strings.ContainsFunc(s, unicode.IsControl) {
		return strconv.Quote(s)
	}
	return s
}

var (
	errSameName = errors.New("this disk takes its name for that of another file or folder in the backup, such as a.txt and A.txt." +
		" To get both, restore to a disk that tells them apart")
	errNoRights = errors.New("it was marked setuid or setgid, which lets programs run with more rights." +
		" Only a restore from an administrator's own terminal keeps that")
	errInItsPlace = errors.New("there is something else with its name, which was left as it is")
)

// restoreOwners says whether to give files back to their owners, which only
// root can do. syncFile makes the disk store a file.
var (
	restoreOwners = os.Geteuid() == 0
	syncFile      = (*os.File).Sync
)

// restoring writes a backup to a folder. It goes on after a file that can't be
// restored, unless nothing more can be.
//
// It never goes through a link in the folder, not even one that someone puts
// there during the restore: that could lead anywhere, and a restore often runs
// with more rights than whoever can write to the folder. So it opens each folder
// from the one above it, and uses only names inside a folder it has open.
type restoring struct {
	rep        kopia.Repository
	repository os.FileInfo // its folder, or nil
	dir        string
	top        *os.Root // of dir
	empty      bool     // there was nothing in dir before
	noRights   bool     // leave out setuid and setgid

	slots chan struct{}           // for files and folders that are restored side by side
	stop  context.CancelCauseFunc // ends the restore

	mu     sync.Mutex
	result NotRestored
	// What to do at the end: all links, and then the details of all folders.
	links, details []func(context.Context)
}

// restoreTo restores the folder root to dir.
func (r *Repo) restoreTo(ctx context.Context, root *snapshot.DirEntry, dir string, opt RestoreOptions) error {
	if root == nil || root.Type != snapshot.EntryTypeDirectory {
		return errors.New("this isn't a backup of a folder")
	}
	open := openTop
	if opt.ForSomeoneElse {
		open = openWithoutLinks
	}
	top, err := open(dir)
	if err != nil {
		return err
	}
	defer top.Close() //nolint:errcheck // nothing is written to it
	empty, err := isEmpty(top)
	if err != nil {
		return err
	}
	if !empty && !opt.Overwrite {
		return fmt.Errorf("%w: %s", ErrDestinationNotEmpty, dir)
	}

	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	o := &restoring{
		rep: r.rep, dir: dir, top: top, empty: empty, noRights: opt.ForSomeoneElse, stop: stop,
		slots:  make(chan struct{}, runtime.GOMAXPROCS(0)),
		result: NotRestored{Folder: dir},
	}
	if r.path != "" {
		if o.repository, err = os.Stat(r.path); err != nil {
			return err
		}
	}
	o.folder(ctx, top, "", root)
	// A link needs to know on Windows whether it leads to a folder.
	for _, link := range o.links {
		link(ctx)
	}
	// Whatever is put in a folder changes its time, and may not be allowed once it
	// has its own permissions. So each folder comes after the ones inside it.
	for _, details := range o.details {
		details(ctx)
	}
	if ctx.Err() != nil {
		return fmt.Errorf("restoring to %s: %w", dir, context.Cause(ctx))
	}
	return o.err()
}

// openTop opens the folder dir, and makes it if it's missing.
func openTop(dir string) (*os.Root, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

// openWithoutLinks is openTop for a full path that must not lead through a link.
// It opens each folder from the one above it, so nobody can put a link there
// after it looked.
func openWithoutLinks(dir string) (*os.Root, error) {
	done := filepath.VolumeName(dir) + string(filepath.Separator)
	at, err := os.OpenRoot(done)
	if err != nil {
		return nil, err
	}
	for name := range strings.SplitSeq(strings.TrimPrefix(dir, done), string(filepath.Separator)) {
		if name == "" { // dir is the top of the disk
			continue
		}
		done = filepath.Join(done, name)
		next, err := makeAndOpen(at, name)
		at.Close() //nolint:errcheck // nothing is written to it
		if err != nil {
			return nil, fmt.Errorf("%s %w", done, err)
		}
		at = next
	}
	return at, nil
}

// makeAndOpen opens a folder in at, and makes it if it's missing. Its errors
// follow the folder's name.
func makeAndOpen(at *os.Root, name string) (*os.Root, error) {
	there, err := at.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		err = at.Mkdir(name, 0o700)
	} else if err == nil && there.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("is a link, which could lead somewhere else than an administrator approved: name the folder that it leads to")
	}
	if err == nil {
		at, err = openFolder(at, name)
	}
	if err != nil {
		return nil, fmt.Errorf("can't be opened: %w", err)
	}
	return at, nil
}

func isEmpty(folder *os.Root) (bool, error) {
	f, err := folder.Open(".")
	if err != nil {
		return false, err
	}
	defer f.Close() //nolint:errcheck // only read from
	_, err = f.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return true, nil
	}
	return false, err
}

// err returns what was noted, or nil.
func (o *restoring) err() error {
	if o.result.Count == 0 && o.result.Details == 0 {
		return nil
	}
	slices.SortFunc(o.result.Problems, func(a, b Problem) int { return cmp.Compare(a.Path, b.Path) })
	return &o.result
}

// missing takes note that rel wasn't restored because of err. It ends the
// restore if the rest can't be restored either.
func (o *restoring) missing(ctx context.Context, rel string, err error) {
	if ctx.Err() != nil {
		return
	}
	if _, statErr := os.Stat(o.dir); statErr != nil || rel == "" || cannotWrite(err) {
		o.stop(fmt.Errorf("%s: %w", cmp.Or(rel, "the backup"), err))
		return
	}
	slog.Warn("could not restore", "path", rel, "error", err)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.result.Count++
	if len(o.result.Problems) < maxNotRestored {
		o.result.Problems = append(o.result.Problems, Problem{Path: rel, Message: err.Error()})
	}
}

// cannotWrite says whether err is about the whole disk: it's full or read-only.
func cannotWrite(err error) bool {
	var no syscall.Errno
	if !errors.As(err, &no) {
		return false
	}
	if runtime.GOOS == "windows" { // write protected, and two for a full disk
		return no == 19 || no == 39 || no == 112
	}
	return no == syscall.ENOSPC || no == syscall.EDQUOT || no == syscall.EROFS
}

// noDetails takes note that rel is there, but not with all of its details. It
// does nothing if err is nil.
func (o *restoring) noDetails(ctx context.Context, rel string, err error) {
	if err == nil || ctx.Err() != nil {
		return
	}
	slog.Warn("could not restore the owner, permissions or time", "path", rel, "error", err)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.result.Details++; o.result.Details == 1 {
		o.result.DetailsProblem = Problem{Path: cmp.Or(rel, "."), Message: err.Error()}
	}
}

// folder restores what is in the folder e to at.
func (o *restoring) folder(ctx context.Context, at *os.Root, rel string, e *snapshot.DirEntry) {
	list, err := o.list(ctx, e)
	if err != nil {
		o.missing(ctx, rel, fmt.Errorf("reading the list of what is in it: %w", err))
		return
	}
	// Names that some disk takes for the same are restored one after another, so
	// that the second one finds the first.
	groups := map[string][]*snapshot.DirEntry{}
	for _, child := range list {
		name := looseName(child.Name)
		groups[name] = append(groups[name], child)
	}
	var wg sync.WaitGroup
	for _, group := range groups {
		restore := func() {
			done := &[]string{}
			for _, child := range group {
				if ctx.Err() != nil {
					return
				}
				o.entry(ctx, at, strings.TrimPrefix(rel+"/"+child.Name, "/"), child, done)
			}
		}
		select {
		case o.slots <- struct{}{}:
			wg.Go(func() {
				defer func() { <-o.slots }()
				restore()
			})
		default:
			restore()
		}
	}
	wg.Wait()
	o.later(&o.details, rel, func(ctx context.Context, at *os.Root) {
		err := o.setDetails(itself{at}, e)
		o.noDetails(ctx, rel, errors.Join(err, at.Chtimes(".", e.ModTime.ToTime(), e.ModTime.ToTime())))
	})
}

// later adds do to a list of what to do with the folder rel at the end.
func (o *restoring) later(list *[]func(context.Context), rel string, do func(context.Context, *os.Root)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	*list = append(*list, func(ctx context.Context) {
		if ctx.Err() != nil {
			return
		}
		at := o.top
		if rel != "" {
			for name := range strings.SplitSeq(rel, "/") {
				next, err := openFolder(at, name)
				if at != o.top {
					at.Close() //nolint:errcheck // nothing is written to it
				}
				if err != nil {
					o.missing(ctx, rel, err)
					return
				}
				at = next
			}
			defer at.Close() //nolint:errcheck // nothing is written to it
		}
		do(ctx, at)
	})
}

// openFolder opens a folder in at, unless it's a link.
func openFolder(at *os.Root, name string) (*os.Root, error) {
	folder, err := at.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := folder.Stat(".")
	if err == nil {
		var there os.FileInfo
		if there, err = at.Lstat(name); err == nil && !(there.IsDir() && os.SameFile(there, opened)) {
			err = errInItsPlace
		}
	}
	if err != nil {
		folder.Close() //nolint:errcheck // nothing is written to it
		return nil, err
	}
	return folder, nil
}

// list reads what is in a folder. Kopia's own way replaces a folder's time with
// the newest one inside it, and drops all but one of the entries with one name.
func (o *restoring) list(ctx context.Context, e *snapshot.DirEntry) ([]*snapshot.DirEntry, error) {
	r, err := o.rep.OpenObject(ctx, e.ObjectID)
	if err != nil {
		return nil, err
	}
	defer r.Close() //nolint:errcheck // only read from
	var list snapshot.DirManifest
	if err := json.NewDecoder(r).Decode(&list); err != nil {
		return nil, err
	}
	if list.StreamType != "kopia:directory" {
		return nil, fmt.Errorf("it's a %q, not a folder", list.StreamType)
	}
	return list.Entries, nil
}

// entry restores one file, folder or link to at. Done has the names of what this
// restore already wrote there and some disk may take for this one.
func (o *restoring) entry(ctx context.Context, at *os.Root, rel string, e *snapshot.DirEntry, done *[]string) {
	err := checkName(e.Name)
	var there os.FileInfo
	if err == nil {
		there, err = o.there(at, e.Name, *done)
	}
	if err == nil {
		switch e.Type {
		case snapshot.EntryTypeDirectory:
			var folder *os.Root
			if folder, err = o.makeFolder(at, e.Name, there); err == nil {
				defer folder.Close() //nolint:errcheck // nothing is written to it
				o.folder(ctx, folder, rel, e)
			}
		case snapshot.EntryTypeFile:
			err = o.file(ctx, at, rel, e, there)
		case snapshot.EntryTypeSymlink:
			parent := path.Dir(rel)
			if parent == "." {
				parent = ""
			}
			o.later(&o.links, parent, func(ctx context.Context, at *os.Root) {
				if err := o.link(ctx, at, rel, e, *done); err != nil {
					o.missing(ctx, rel, err)
					return
				}
				*done = append(*done, e.Name)
			})
			return
		default:
			err = errors.New("it's neither a file, a folder nor a link")
		}
	}
	if err != nil {
		o.missing(ctx, rel, err)
		return
	}
	*done = append(*done, e.Name)
}

// there returns what is at a name already, or nil. It returns an error if this
// restore put it there.
func (o *restoring) there(at *os.Root, name string, done []string) (os.FileInfo, error) {
	st, err := at.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if o.empty {
		return nil, errSameName
	}
	for _, other := range done {
		if ours, err := at.Lstat(other); err == nil && os.SameFile(st, ours) {
			return nil, errSameName
		}
	}
	return st, nil
}

// makeFolder opens a folder in at, and makes it if there is nothing there.
func (o *restoring) makeFolder(at *os.Root, name string, there os.FileInfo) (*os.Root, error) {
	switch {
	case there == nil:
		if err := at.Mkdir(name, 0o700); errors.Is(err, os.ErrExist) {
			return nil, errSameName
		} else if err != nil {
			return nil, err
		}
	case !there.IsDir():
		return nil, errInItsPlace
	case o.repository != nil && os.SameFile(there, o.repository):
		return nil, errors.New("the backup repository is in its place")
	}
	return openFolder(at, name)
}

// file restores a file, whole or not at all. A file that replaces another one is
// written under another name first, and stored on the disk before it takes the
// old one's place. That costs far too much time for every file of a restore into
// an empty folder, which has nothing to lose.
func (o *restoring) file(ctx context.Context, at *os.Root, rel string, e *snapshot.DirEntry, there os.FileInfo) error {
	if there != nil && there.IsDir() {
		return errInItsPlace
	}
	r, err := o.rep.OpenObject(ctx, e.ObjectID)
	if err != nil {
		return err
	}
	defer r.Close() //nolint:errcheck // only read from

	name := e.Name
	if !o.empty {
		name = ".kauri-restore-" + rand.Text()
	}
	f, err := at.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrExist) {
		return errSameName
	}
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err == nil && !o.empty {
		err = syncFile(f)
	}
	var noDetails error
	if err == nil {
		noDetails = o.setDetails(f, e)
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		noDetails = errors.Join(noDetails, at.Chtimes(name, e.ModTime.ToTime(), e.ModTime.ToTime()))
		if !o.empty {
			err = at.Rename(name, e.Name)
		}
	}
	if err != nil {
		if rmErr := at.Remove(name); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("%s is incomplete: %w", name, rmErr))
		}
		return err
	}
	o.noDetails(ctx, rel, noDetails)
	return nil
}

// link restores a link. It only replaces another link.
func (o *restoring) link(ctx context.Context, at *os.Root, rel string, e *snapshot.DirEntry, done []string) error {
	r, err := o.rep.OpenObject(ctx, e.ObjectID)
	if err != nil {
		return err
	}
	defer r.Close() //nolint:errcheck // only read from
	target, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	there, err := o.there(at, e.Name, done)
	if err != nil {
		return err
	}
	if there != nil {
		if there.Mode()&os.ModeSymlink == 0 {
			return errInItsPlace
		}
		if err := at.Remove(e.Name); err != nil {
			return err
		}
	}
	if err := symlink(at, string(target), e.Name); err != nil {
		return err
	}
	var noOwner error
	if restoreOwners {
		noOwner = at.Lchown(e.Name, int(e.UserID), int(e.GroupID))
	}
	o.noDetails(ctx, rel, errors.Join(noOwner, setLinkTime(at, e.Name, e.ModTime.ToTime())))
	return nil
}

// itself is an open folder, for setDetails.
type itself struct{ at *os.Root }

func (f itself) Stat() (os.FileInfo, error)   { return f.at.Stat(".") }
func (f itself) Chown(uid, gid int) error     { return f.at.Lchown(".", uid, gid) }
func (f itself) Chmod(mode os.FileMode) error { return f.at.Chmod(".", mode) }

// setDetails gives an open file or folder its owner and permissions.
func (o *restoring) setDetails(f interface {
	Stat() (os.FileInfo, error)
	Chown(uid, gid int) error
	Chmod(mode os.FileMode) error
}, e *snapshot.DirEntry,
) error {
	var noOwner, noRights error
	mode := os.FileMode(e.Permissions) & kfs.ModBits //nolint:gosec // Kopia made it from a FileMode
	if rights := mode & (os.ModeSetuid | os.ModeSetgid); o.noRights && rights != 0 {
		mode &^= rights
		noRights = errNoRights
	}
	if restoreOwners {
		if noOwner = f.Chown(int(e.UserID), int(e.GroupID)); noOwner != nil {
			// Someone else's program must not run with the rights of root.
			mode &^= os.ModeSetuid | os.ModeSetgid
		}
	}
	st, err := f.Stat() // after Chown, which can change the mode
	if err == nil && st.Mode()&kfs.ModBits != mode {
		err = f.Chmod(mode)
	}
	return errors.Join(noOwner, noRights, err)
}

// checkName returns an error if a file with that name would end up somewhere
// else, be something else, or get another name. Windows refuses other names that
// it can't have, but drops dots and spaces from the end.
func checkName(name string) error {
	if name == "." || strings.ContainsAny(name, "/"+string(filepath.Separator)) || !filepath.IsLocal(name) ||
		runtime.GOOS == "windows" && strings.TrimRight(name, " .") != name {
		return errors.New("this system can't have a file or folder with that name")
	}
	return nil
}

// looseName is the same for names that some disk may take for the same.
func looseName(name string) string {
	return cases.Fold().String(norm.NFKD.String(strings.ToUpper(strings.TrimRight(name, " ."))))
}
