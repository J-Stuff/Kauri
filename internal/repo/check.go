// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kopia/kopia/fs"
	kopia "github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/repo/blob"
	"github.com/kopia/kopia/repo/content"
	"github.com/kopia/kopia/repo/object"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/snapshotfs"
)

const (
	checkParallel = 4  // a hard disk only gets slower with more
	maxDamage     = 10 // files listed for each backup
)

// CheckResult says which backups can't be restored completely.
type CheckResult struct {
	Backups []Backup        // everything that was checked, oldest first
	Damaged []DamagedBackup // oldest first
}

// DamagedBackup is a backup with files that can't be restored any more.
type DamagedBackup struct {
	ID, Source string
	Start      time.Time

	// ProblemCount is how many files and folders can't be restored. Problems
	// describes the first few of them. Its paths start from Source, with slashes
	// on every system, and "." is Source itself.
	ProblemCount int
	Problems     []Problem

	// UnreadCount is how many of the ProblemCount weren't found to be damaged,
	// but the target gave an error when they were read. That may pass.
	UnreadCount int

	// Missing means that the repository no longer lists a backup that should be
	// there. Check can't know that, so only the agent sets it.
	Missing bool
}

// Check finds out whether the backups can still be restored. It changes nothing.
//
// It reads every folder in every backup, and looks up whether the target still
// has all the data of each file, by name and size. With full it also reads all
// file data, which is the only way to notice that some of it has changed.
//
// An error means that the check couldn't be done, or that the list of backups
// itself is damaged. The repository must have been opened with ReadOnly.
func (r *Repo) Check(ctx context.Context, full bool) (CheckResult, error) {
	rep, ok := r.rep.(kopia.DirectRepository)
	if !ok || !rep.ClientOptions().ReadOnly {
		return CheckResult{}, errors.New("a repository must be opened read-only to check it: otherwise there is a cache, which hides damage")
	}
	var res CheckResult
	err := r.watch.run(ctx, func(ctx context.Context) (err error) {
		c := &checker{rep: rep, watch: r.watch, slots: make(chan struct{}, checkParallel)}
		res, err = c.run(ctx, full)
		return err
	})
	if err != nil {
		return CheckResult{}, fmt.Errorf("checking the backups: %w", err)
	}
	return res, nil
}

// checker does what Kopia's own `snapshot verify` does. That can't be used
// here: it only logs which files are damaged, looks at a file that is in many
// backups for just one of them, and doesn't compare sizes.
type checker struct {
	rep   kopia.DirectRepository
	watch *watch
	slots chan struct{} // held by each extra goroutine

	mu    sync.Mutex
	bad   map[content.ID]fault // data that was read and is no good
	sizes map[blob.ID]int64    // of the files on the target; -1 if missing
	seen  map[object.ID]damage // backups share most of their folders
}

// fault is what is wrong with some data. If text is empty, nothing is.
type fault struct {
	text   string
	unread bool // the target gave an error, so the data itself may be good
}

// damage says what can't be restored in a file or folder.
type damage struct {
	count, unread int       // see DamagedBackup
	list          []Problem // the first few
}

// lost returns the damage of losing n files and folders to one fault.
func (f fault) lost(n int, text string) damage {
	d := damage{count: n, list: []Problem{{Message: text}}}
	if f.unread {
		d.unread = n
	}
	return d
}

// add adds what is damaged in the entry called name.
func (d *damage) add(name string, in damage) {
	d.count += in.count
	d.unread += in.unread
	for _, p := range in.list {
		if len(d.list) < maxDamage {
			d.list = append(d.list, Problem{Path: path.Join(name, p.Path), Message: p.Message})
		}
	}
}

func (c *checker) run(ctx context.Context, full bool) (CheckResult, error) {
	mans, err := c.backups(ctx)
	if err != nil {
		return CheckResult{}, err
	}
	if full {
		if err := c.readData(ctx, nil); err != nil {
			return CheckResult{}, err
		}
	}
	res, err := c.walk(ctx, mans)
	if err != nil || len(res.Damaged) == 0 {
		return res, err
	}

	// Look again before saying so. Maintenance may have moved data, a backup may
	// have been pruned, or a file share may have had a bad moment.
	now, err := c.backups(ctx)
	if err != nil {
		return CheckResult{}, err
	}
	mans = slices.DeleteFunc(mans, func(m *snapshot.Manifest) bool {
		return !slices.ContainsFunc(now, func(n *snapshot.Manifest) bool { return n.ID == m.ID })
	})
	if len(c.bad) > 0 {
		if err := c.readData(ctx, c.bad); err != nil {
			return CheckResult{}, err
		}
	}
	return c.walk(ctx, mans)
}

// backups lists the completed backups the target has now, oldest first.
func (c *checker) backups(ctx context.Context) ([]*snapshot.Manifest, error) {
	var lost int
	for range 2 { // one may be pruned just as it's being loaded
		if err := c.rep.Refresh(ctx); err != nil {
			return nil, err
		}
		var mans []*snapshot.Manifest
		var err error
		mans, lost, err = completeBackups(ctx, c.rep)
		if err == nil {
			err = c.stopped(ctx)
		}
		if err != nil || lost == 0 {
			return mans, err
		}
	}
	return nil, fmt.Errorf("%d of the backups are listed, but what they consist of can't be read", lost)
}

// stopped returns why the check can't go on. Everything that fails from then on
// says nothing about the backups.
func (c *checker) stopped(ctx context.Context) error {
	if c.watch.dead.Err() != nil {
		return context.Cause(c.watch.dead)
	}
	return ctx.Err()
}

// readData reads and decrypts all data in the repository, or only some of it,
// and notes what is bad. Each piece is read once, however many files have it.
func (c *checker) readData(ctx context.Context, only map[content.ID]fault) error {
	// In the order in which it's stored, which a hard disk reads much faster.
	type piece struct {
		id     content.ID
		offset uint32
	}
	files := map[blob.ID][]piece{}
	r := c.rep.ContentReader()
	err := r.IterateContents(ctx, content.IterateOptions{IncludeDeleted: true}, func(i content.Info) error {
		if _, ok := only[i.ContentID]; ok || only == nil {
			files[i.PackBlobID] = append(files[i.PackBlobID], piece{i.ContentID, i.PackOffset})
		}
		return ctx.Err()
	})
	if err != nil {
		return err
	}
	if err := c.listFiles(ctx); err != nil {
		return err
	}
	c.bad = map[content.ID]fault{}
	queue := make(chan []piece)
	var wg sync.WaitGroup
	for range checkParallel {
		wg.Go(func() {
			for pieces := range queue {
				slices.SortFunc(pieces, func(a, b piece) int { return cmp.Compare(a.offset, b.offset) })
				for _, p := range pieces {
					if c.stopped(ctx) != nil {
						break
					}
					// Look first whether the target has it at all. Kopia tries for
					// 11 seconds to read a piece of an empty file, and a disk may
					// leave many of those after a power cut.
					problem := c.stored(ctx, p.id)
					if problem.text == "" {
						if _, err := r.GetContent(ctx, p.id); err != nil {
							problem = explainDamage(err)
						}
					}
					if problem.text != "" {
						c.mu.Lock()
						c.bad[p.id] = problem
						c.mu.Unlock()
					}
				}
			}
		})
	}
	for _, pieces := range files {
		queue <- pieces
	}
	close(queue)
	wg.Wait()
	return c.stopped(ctx)
}

// listFiles notes the sizes of the files that the target has now.
func (c *checker) listFiles(ctx context.Context) error {
	blobs, err := blob.ReadBlobMap(ctx, c.rep.BlobReader())
	if err != nil {
		return err
	}
	c.sizes = make(map[blob.ID]int64, len(blobs))
	for id, m := range blobs {
		c.sizes[id] = m.Length
	}
	return nil
}

// walk goes through all files and folders of the backups.
func (c *checker) walk(ctx context.Context, mans []*snapshot.Manifest) (CheckResult, error) {
	var res CheckResult
	if err := c.listFiles(ctx); err != nil {
		return res, err
	}
	c.seen = map[object.ID]damage{}
	for _, m := range mans {
		b := toBackup(m)
		root, err := snapshotfs.SnapshotRoot(c.rep, m)
		if err != nil {
			return res, err
		}
		var found damage
		found.add(".", c.entry(ctx, root))
		if err := c.stopped(ctx); err != nil {
			return CheckResult{}, err
		}
		res.Backups = append(res.Backups, b)
		if found.count > 0 {
			res.Damaged = append(res.Damaged, DamagedBackup{
				ID: b.ID, Source: b.Source, Start: b.Start, ProblemCount: found.count, UnreadCount: found.unread, Problems: found.list,
			})
		}
	}
	return res, nil
}

func (c *checker) entry(ctx context.Context, e fs.Entry) damage {
	id, slow := storedAs(e)
	if !slow {
		return c.file(ctx, id)
	}
	c.mu.Lock()
	d, ok := c.seen[id]
	c.mu.Unlock()
	if ok {
		return d
	}
	if dir, ok := e.(fs.Directory); ok {
		d = c.folder(ctx, dir)
	} else {
		d = c.file(ctx, id)
	}
	c.mu.Lock()
	c.seen[id] = d
	c.mu.Unlock()
	return d
}

// storedAs returns where an entry's contents are, and whether checking it means
// reading from the target. That goes for folders, and for large files, which
// have a list of their parts.
func storedAs(e fs.Entry) (id object.ID, slow bool) {
	if h, ok := e.(object.HasObjectID); ok {
		id = h.ObjectID()
	}
	_, inParts := id.IndexObjectID()
	return id, e.IsDir() || inParts
}

func (c *checker) folder(ctx context.Context, dir fs.Directory) damage {
	id, _ := storedAs(dir)
	if problem := c.object(ctx, id); problem.text != "" {
		return lostFolder(ctx, dir, problem)
	}
	var entries []fs.Entry
	err := fs.IterateEntries(ctx, dir, func(_ context.Context, e fs.Entry) error {
		entries = append(entries, e)
		return nil
	})
	if err != nil {
		return lostFolder(ctx, dir, explainDamage(err))
	}
	slices.SortFunc(entries, func(a, b fs.Entry) int { return cmp.Compare(a.Name(), b.Name()) })
	found := make([]damage, len(entries))
	var wg sync.WaitGroup
	for i, e := range entries {
		if c.stopped(ctx) != nil {
			break
		}
		if _, slow := storedAs(e); slow {
			select {
			case c.slots <- struct{}{}:
				wg.Go(func() {
					defer func() { <-c.slots }()
					found[i] = c.entry(ctx, e)
				})
				continue
			default: // enough are busy, so do it here
			}
		}
		found[i] = c.entry(ctx, e)
	}
	wg.Wait()
	var all damage
	for i, d := range found {
		all.add(entries[i].Name(), d)
	}
	return all
}

// lostFolder describes a folder that can't be read. How many files were in it
// is also noted in the folder above.
func lostFolder(ctx context.Context, dir fs.Directory, problem fault) damage {
	lost := 0
	if d, ok := dir.(fs.DirectoryWithSummary); ok {
		if s, err := d.Summary(ctx); err == nil && s != nil {
			lost = int(s.TotalFileCount)
		}
	}
	what := "is lost"
	if problem.unread {
		what = "can't be read"
	}
	return problem.lost(1+lost, fmt.Sprintf(
		"the list of what is in this folder %s, and with it %d files: %s", what, lost, problem.text))
}

func (c *checker) file(ctx context.Context, id object.ID) damage {
	problem := c.object(ctx, id)
	if problem.text == "" {
		return damage{}
	}
	return problem.lost(1, problem.text)
}

// object returns what is wrong with the data of a file or folder.
func (c *checker) object(ctx context.Context, id object.ID) fault {
	// The list of its parts has to be read, so look first whether it's there.
	if list, ok := id.IndexObjectID(); ok {
		if problem := c.object(ctx, list); problem.text != "" {
			return problem
		}
	}
	parts, err := c.rep.VerifyObject(ctx, id)
	if err != nil {
		return explainDamage(err)
	}
	for _, p := range parts {
		if problem := c.part(ctx, p); problem.text != "" {
			return problem
		}
	}
	return fault{}
}

// part returns what is wrong with a piece of a file's data.
func (c *checker) part(ctx context.Context, id content.ID) fault {
	if problem := c.stored(ctx, id); problem.text != "" {
		return problem
	}
	return c.bad[id]
}

// stored returns what is wrong, by name and size, with the file on the target
// that has this piece.
func (c *checker) stored(ctx context.Context, id content.ID) fault {
	info, err := c.rep.ContentInfo(ctx, id)
	if err != nil {
		return explainDamage(err)
	}
	size, err := c.size(ctx, info.PackBlobID)
	switch {
	case err != nil:
		return explainDamage(err)
	case size < 0:
		return explainDamage(blob.ErrBlobNotFound)
	case size < int64(info.PackOffset)+int64(info.PackedLength):
		return explainDamage(blob.ErrInvalidRange)
	}
	return fault{}
}

// size returns the size of a file on the target, or -1 if it's missing. One that
// wasn't there when they were listed may be newer than that.
func (c *checker) size(ctx context.Context, id blob.ID) (int64, error) {
	c.mu.Lock()
	size, ok := c.sizes[id]
	c.mu.Unlock()
	if ok {
		return size, nil
	}
	m, err := c.rep.BlobReader().GetMetadata(ctx, id)
	if errors.Is(err, blob.ErrBlobNotFound) {
		m.Length, err = -1, nil
	}
	if err != nil {
		return 0, err
	}
	c.mu.Lock()
	c.sizes[id] = m.Length
	c.mu.Unlock()
	return m.Length, nil
}

func explainDamage(err error) fault {
	switch {
	case errors.Is(err, blob.ErrBlobNotFound):
		return fault{text: "some of its data is missing from the backup target"}
	case errors.Is(err, blob.ErrInvalidRange):
		return fault{text: "some of its data was cut short on the backup target"}
	case errors.Is(err, content.ErrContentNotFound), errors.Is(err, object.ErrObjectNotFound):
		return fault{text: "the repository no longer lists some of its data, so it is probably missing"}
	case strings.Contains(err.Error(), "invalid checksum at"): // Kopia has no error value for it
		return fault{text: fmt.Sprintf("some of its data is damaged: %v", err)}
	}
	return fault{fmt.Sprintf("some of its data couldn't be read: %v", err), true}
}
