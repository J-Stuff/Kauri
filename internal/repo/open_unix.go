//go:build unix

// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package repo

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"

	"github.com/kopia/kopia/fs"
)

var errReplaced = errors.New("it was replaced, or its owner or permissions changed, while the backup ran")

// openLive opens a file or folder that Kopia found. Its user can replace it
// meanwhile: by a pipe, which would block the backup for ever, or by a link to
// something that only the administrator may read.
func openLive(ctx context.Context, e fs.Entry) (*os.File, error) {
	flags := syscall.O_NONBLOCK | syscall.O_NOFOLLOW
	if e.IsDir() {
		flags |= syscall.O_DIRECTORY
	}
	var f *os.File
	var err error
	// EAGAIN means that a program, such as a file server, has a lease on the file.
	// It has just been asked to give that up.
	for range 50 {
		if f, err = openNoLinks(e.LocalFilesystemPath(), flags); !errors.Is(err, syscall.EAGAIN) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR) {
		return nil, errReplaced
	}
	if err != nil || e.IsDir() { // opening a folder can mount a disk on it, with another owner
		return f, err
	}
	now, err := f.Stat()
	if err == nil {
		// With the same owner and permissions, a restored file can't be read by
		// anyone who couldn't read the file that is open now.
		s := now.Sys().(*syscall.Stat_t)
		if owner := (fs.OwnerInfo{UserID: s.Uid, GroupID: s.Gid}); now.Mode() != e.Mode() || owner != e.Owner() {
			err = errReplaced
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
