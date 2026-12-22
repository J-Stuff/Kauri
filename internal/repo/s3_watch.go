// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/kopia/kopia/repo/blob"
	"github.com/kopia/kopia/repo/blob/s3"
)

// watch gives up on storage that has stopped working. Kopia doesn't: it waits
// without limit for a server that never answers, and retries failed listings for
// ever. For a folder, guardedFolder decides when to give up.
//
// S3 storage counts as working while bytes move or requests are answered, however
// slowly. After s3StallLimit without that, everything using it is cancelled and
// the repository has to be opened again.
type watch struct {
	dead context.Context
	kill context.CancelCauseFunc
	id   string // the repository that is expected; not set while creating one

	mu    sync.Mutex
	busy  int         // requests in progress
	timer *time.Timer // runs while a request is in progress or the last one failed
	last  error       // the latest failure
}

func newWatch() *watch {
	w := &watch{}
	w.dead, w.kill = context.WithCancelCause(context.Background())
	return w
}

// run calls f with a context that ends when the storage is given up on. A nil
// watch, for creating a repository in a folder, only calls f.
func (w *watch) run(ctx context.Context, f func(context.Context) error) error {
	if w == nil {
		return f(ctx)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(w.dead, cancel)()

	err := f(ctx)
	w.idle()
	if err != nil && w.dead.Err() != nil {
		return context.Cause(w.dead) // f only saw a cancelled context
	}
	return err
}

// request is run for a single request to the storage.
func (w *watch) request(ctx context.Context, f func(context.Context) error) error {
	if w.dead.Err() != nil {
		return context.Cause(w.dead)
	}
	w.mu.Lock()
	w.busy++
	if w.timer == nil {
		w.timer = time.AfterFunc(s3StallLimit, w.giveUp)
	}
	w.mu.Unlock()

	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(w.dead, cancel)()
	err := f(reqCtx)
	if err == nil {
		err = reqCtx.Err() // a cancelled listing may just look shorter
	}

	w.mu.Lock()
	w.busy--
	switch {
	case err == nil, errors.Is(err, blob.ErrBlobNotFound), errors.Is(err, blob.ErrInvalidRange):
		w.restart()
	case reqCtx.Err() == nil:
		w.last = err
	}
	w.mu.Unlock()
	if err != nil && w.dead.Err() != nil {
		return context.Cause(w.dead)
	}
	return err
}

// progress notes that the storage works.
func (w *watch) progress() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.restart()
}

func (w *watch) restart() {
	w.last = nil
	if w.timer == nil {
		return
	}
	w.timer.Stop()
	w.timer = nil
	if w.busy > 0 {
		w.timer = time.AfterFunc(s3StallLimit, w.giveUp)
	}
}

// idle forgets an earlier failure once nothing is retrying it.
func (w *watch) idle() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.busy == 0 {
		w.restart()
	}
}

func (w *watch) giveUp() {
	w.mu.Lock()
	defer w.mu.Unlock()
	err := fmt.Errorf("%w: nothing worked for %v", ErrTargetNotResponding, s3StallLimit)
	if w.last != nil {
		err = fmt.Errorf("%w; the last error was: %w", err, w.last)
	}
	w.kill(err)
}

type watchKey struct{}

// withWatch makes storage opened with the returned context report to w.
func withWatch(ctx context.Context, w *watch) context.Context {
	return context.WithValue(ctx, watchKey{}, w)
}

// Kopia opens the storage itself, from its connection file. Registering again
// replaces its own function for that. The file stays as Kopia writes it.
func init() { blob.AddSupportedStorage("s3", s3.Options{}, newWatchedS3) }

func newWatchedS3(ctx context.Context, opt *s3.Options, create bool) (blob.Storage, error) {
	w, _ := ctx.Value(watchKey{}).(*watch)
	if w == nil {
		w = newWatch()
	}
	st := watchedStorage{w: w}
	err := w.request(ctx, func(ctx context.Context) (err error) {
		st.Storage, err = s3.New(ctx, opt, create)
		return err
	})
	if err != nil {
		return nil, err
	}
	return st, nil
}

// watchedStorage reports every request Kauri makes to a watch.
type watchedStorage struct {
	blob.Storage
	w *watch
}

func (s watchedStorage) GetBlob(ctx context.Context, id blob.ID, offset, length int64, out blob.OutputBuffer) error {
	return s.w.request(ctx, func(ctx context.Context) error {
		return s.Storage.GetBlob(ctx, id, offset, length, watchedOutput{out, s.w})
	})
}

func (s watchedStorage) GetMetadata(ctx context.Context, id blob.ID) (m blob.Metadata, err error) {
	err = s.w.request(ctx, func(ctx context.Context) (err error) {
		m, err = s.Storage.GetMetadata(ctx, id)
		return err
	})
	return m, err
}

func (s watchedStorage) ListBlobs(ctx context.Context, prefix blob.ID, callback func(blob.Metadata) error) error {
	return s.w.request(ctx, func(ctx context.Context) error {
		return s.Storage.ListBlobs(ctx, prefix, func(m blob.Metadata) error {
			s.w.progress()
			return callback(m)
		})
	})
}

func (s watchedStorage) PutBlob(ctx context.Context, id blob.ID, data blob.Bytes, opt blob.PutOptions) error {
	return s.w.request(ctx, func(ctx context.Context) error {
		return s.Storage.PutBlob(ctx, id, watchedBytes{data, s.w}, opt)
	})
}

func (s watchedStorage) DeleteBlob(ctx context.Context, id blob.ID) error {
	return s.w.request(ctx, func(ctx context.Context) error { return s.Storage.DeleteBlob(ctx, id) })
}

type watchedOutput struct {
	blob.OutputBuffer
	w *watch
}

func (o watchedOutput) Write(p []byte) (int, error) {
	o.w.progress()
	return o.OutputBuffer.Write(p)
}

type watchedBytes struct {
	blob.Bytes
	w *watch
}

func (b watchedBytes) Reader() io.ReadSeekCloser {
	r := b.Bytes.Reader()
	at, ok := r.(io.ReaderAt)
	if !ok {
		return r
	}
	return &watchedReader{ReadSeekCloser: r, at: at, w: b.w, checksum: int64(b.Length())}
}

// watchedReader has a ReadAt method because the S3 client would otherwise copy
// all the data first. The client reads everything once for a checksum, and only
// then again to send it, which is when reading means progress.
type watchedReader struct {
	io.ReadSeekCloser
	at       io.ReaderAt
	w        *watch
	checksum int64 // bytes still to be read for the checksum
}

func (r *watchedReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.at.ReadAt(p, off)
	if r.checksum > 0 {
		r.checksum -= int64(n)
	} else {
		r.w.progress()
	}
	return n, err
}
