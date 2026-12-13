package scheduler

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"path/filepath"

	"github.com/cplieger/go/filesafe"
)

// slotFileMaxBytes bounds a slot's payload, read and written. A slot holds a
// short line; the cap keeps an externally scribbled file from being read whole.
const slotFileMaxBytes = 1 << 16

// SlotFile is a single-slot byte payload shared across processes through one
// file, changed by read-modify-write transactions under an exclusive filesafe
// lease on path+".lock". It backs Exclusive's rerun counter, exported so an app
// can build its own coalescing state on the same transaction. What the bytes
// mean is the caller's policy; a parser MUST read garbage as the zero value.
// Never unlink a live slot's lock file (a new opener would lock another inode).
type SlotFile struct {
	path string
}

// NewSlotFile returns a SlotFile backed by the file at path (see the type
// documentation for the trust and lifecycle rules).
func NewSlotFile(path string) *SlotFile {
	return &SlotFile{path: path}
}

// Mutate applies fn to the slot's bytes (empty on first use or over 64 KiB)
// under the lease, waiting for it, and returns what fn saw, kept beside an
// error that came after the read. A byte-equal return writes nothing and nil
// clears the slot. The read follows a symlink at path; a write renames an
// fsynced temp over path at 0600, refusing a symlink or special file there and
// a payload over 64 KiB (filesafe.ErrFileTooLarge). Keep fn small. A failure
// is an *Error whose Path() answers the slot's path.
func (s *SlotFile) Mutate(fn func(before []byte) []byte) (before []byte, err error) {
	abs, err := filepath.Abs(s.path)
	if err != nil {
		return nil, pathFault("open slot file", s.path, err)
	}
	ctx := context.Background()
	lease, err := filesafe.AcquireLease(ctx, abs+".lock")
	if err != nil {
		return nil, pathFault("open slot file", s.path, err)
	}
	defer func() { _ = lease.Close() }()

	before, err = filesafe.ReadBounded(ctx, abs, slotFileMaxBytes)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, filesafe.ErrFileTooLarge):
		before = nil
	case err != nil:
		return nil, pathFault("read slot file", s.path, err)
	}
	after := fn(before)
	if bytes.Equal(before, after) {
		return before, nil
	}
	if _, err := filesafe.WriteFile(ctx, abs, after, filesafe.WithMode(0o600), filesafe.WithMaxBytes(slotFileMaxBytes)); err != nil {
		return before, pathFault("write slot file", s.path, err)
	}
	return before, nil
}
