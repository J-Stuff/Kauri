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
	bad   map[content.ID]string // data that was read and is no good, and why
	sizes map[blob.ID]int64     // of the files on the target; -1 if missing
	seen  map[object.ID]damage  // backups share most of their folders
}

// damage says what can't be restored in a file or folder.
type damage struct {
	count int
	list  []Problem // the first few
}

// add adds what is damaged in the entry called name.
func (d *damage) add(name string, in damage) {
	d.count += in.count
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
func (c *checker) readData(ctx context.Context, only map[content.ID]string) error {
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
	c.bad = map[content.ID]string{}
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
					if _, err := r.GetContent(ctx, p.id); err != nil {
						c.mu.Lock()
						c.bad[p.id] = explainDamage(err)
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

// walk goes through all files and folders of the backups.
func (c *checker) walk(ctx context.Context, mans []*snapshot.Manifest) (CheckResult, error) {
	var res CheckResult
	blobs, err := blob.ReadBlobMap(ctx, c.rep.BlobReader())
	if err != nil {
		return res, err
	}
	c.sizes, c.seen = make(map[blob.ID]int64, len(blobs)), map[object.ID]damage{}
	for id, m := range blobs {
		c.sizes[id] = m.Length
	}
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
				ID: b.ID, Source: b.Source, Start: b.Start, ProblemCount: found.count, Problems: found.list,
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
	var entries []fs.Entry
	err := fs.IterateEntries(ctx, dir, func(_ context.Context, e fs.Entry) error {
		entries = append(entries, e)
		return nil
	})
	if err != nil {
		return lostFolder(ctx, dir, err)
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
func lostFolder(ctx context.Context, dir fs.Directory, err error) damage {
	lost := 0
	if d, ok := dir.(fs.DirectoryWithSummary); ok {
		if s, err := d.Summary(ctx); err == nil && s != nil {
			lost = int(s.TotalFileCount)
		}
	}
	return damage{1 + lost, []Problem{{Message: fmt.Sprintf(
		"the list of what is in this folder is lost, and with it %d files: %s", lost, explainDamage(err))}}}
}

func (c *checker) file(ctx context.Context, id object.ID) damage {
	var problem string
	parts, err := c.rep.VerifyObject(ctx, id)
	if err != nil {
		problem = explainDamage(err)
	}
	for _, p := range parts {
		if problem = c.part(ctx, p); problem != "" {
			break
		}
	}
	if problem == "" {
		return damage{}
	}
	return damage{1, []Problem{{Message: problem}}}
}

// part returns what is wrong with a piece of a file's data, or "".
func (c *checker) part(ctx context.Context, id content.ID) string {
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
	return c.bad[id]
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

func explainDamage(err error) string {
	switch {
	case errors.Is(err, blob.ErrBlobNotFound):
		return "some of its data is missing from the backup target"
	case errors.Is(err, blob.ErrInvalidRange):
		return "some of its data was cut short on the backup target"
	case errors.Is(err, content.ErrContentNotFound), errors.Is(err, object.ErrObjectNotFound):
		return "the repository no longer lists some of its data, so it is probably missing"
	}
	return fmt.Sprintf("some of its data is damaged or can't be read: %v", err)
}
