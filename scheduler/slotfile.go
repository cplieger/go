package scheduler

import (
	"bytes"
	"io"
	"os"
	"syscall"
)

// slotFileMaxBytes bounds the bytes one transaction reads or writes: hygiene
// against an externally scribbled file, not an expected size.
const slotFileMaxBytes = 1 << 16

// SlotFile is a single-slot byte payload shared across processes through one
// file, mutated by read-modify-write transactions under a short exclusive
// flock(2). It backs Exclusive's rerun counter, exported so an app can build
// its own coalescing state on the same transaction. What the bytes mean is the
// caller's policy, but a parser MUST read torn or garbage bytes as the zero
// value: a crash between Truncate and WriteAt can tear the slot. Never unlink a
// live slot — a concurrent opener would land on a different inode and lose
// mutual exclusion; "clear" writes an empty payload. See TryLock on placement.
type SlotFile struct {
	path string
}

// NewSlotFile returns a SlotFile backed by the file at path (see the type
// documentation for the trust and lifecycle rules).
func NewSlotFile(path string) *SlotFile {
	return &SlotFile{path: path}
}

// Mutate runs fn on a copy of the slot's bytes (empty on first use, which
// creates the file) under a BLOCKING exclusive flock, so keep fn small, and
// stores what fn returns unless it is byte-equal; nil clears the slot. It
// returns the bytes fn saw, also beside an error met after the read. More
// than 64 KiB read or returned fails with an *Error matching syscall.EFBIG
// and leaves the file's bytes as they were. A failure is an *Error naming no
// path.
func (s *SlotFile) Mutate(fn func(before []byte) []byte) (before []byte, err error) {
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_RDWR, 0o644) // #nosec G304 -- caller-supplied trusted slot path
	if err != nil {
		return nil, fileFault("open slot file", err)
	}
	defer func() { _ = f.Close() }()
	if lockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); lockErr != nil {
		return nil, fileFault("lock slot file", lockErr)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()

	before, err = io.ReadAll(io.LimitReader(f, slotFileMaxBytes+1))
	if err != nil {
		return nil, fileFault("read slot file", err)
	}
	if len(before) > slotFileMaxBytes {
		return nil, fileFault("read slot file", syscall.EFBIG)
	}
	after := fn(bytes.Clone(before))
	if bytes.Equal(before, after) {
		return before, nil
	}
	if len(after) > slotFileMaxBytes {
		return before, fileFault("write slot file", syscall.EFBIG)
	}
	if truncErr := f.Truncate(0); truncErr != nil {
		return before, fileFault("truncate slot file", truncErr)
	}
	if _, writeErr := f.WriteAt(after, 0); writeErr != nil {
		return before, fileFault("write slot file", writeErr)
	}
	return before, nil
}
