package scheduler

import (
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
)

// Lock is an advisory exclusive lock backed by flock(2). It is the overlap
// guard for a scheduled job: it serializes runs both in-process (a startup run
// racing a tick) and cross-process (an external trigger — a docker exec —
// racing the built-in loop), because flock associates the lock with the open
// file description, so two independent OpenFile calls contend even within one
// process.
type Lock struct {
	f *os.File
}

// TryLock attempts a non-blocking exclusive lock on path, creating the file if
// absent. ok is false without error when another holder owns the lock; the
// caller must release an acquired lock with Unlock. It records the
// acquisition time for ReadHolder. A failure is an *Error whose message names
// no path. Place path where untrusted local users cannot write, such as a
// container-private or service-owned directory, never a shared host /tmp.
// Opening the path follows symlinks, and a successful acquisition can
// truncate the target.
func TryLock(path string) (l *Lock, ok bool, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644) // #nosec G304 G703 -- caller-supplied trusted lock path
	if err != nil {
		return nil, false, fileFault("open lock file", err)
	}
	defer func() {
		if l == nil {
			_ = f.Close()
		}
	}()
	if lockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); lockErr != nil {
		if errors.Is(lockErr, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, fileFault("lock lock file", lockErr)
	}
	writeHolder(f)
	return &Lock{f: f}, true, nil
}

// Unlock releases the lock and closes its file, leaving the file in place.
func (l *Lock) Unlock() {
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = l.f.Close()
}

// ReadHolder reads the acquisition time last recorded in the lock file, as
// TryLock records it, best effort. While a new holder is acquiring, or after
// its record failed, that can still be the previous holder's time. When no
// valid time can be read, because the line was torn mid-write, the file is
// longer than a holder line or the file is absent, it returns the zero time
// and false. It is for observation only and never affects locking.
func ReadHolder(path string) (since time.Time, known bool) {
	f, err := os.Open(path) // #nosec G304 -- caller-supplied trusted lock path
	if err != nil {
		return time.Time{}, false
	}
	defer func() { _ = f.Close() }()

	buf := make([]byte, holderMaxBytes+1)
	n, rerr := f.ReadAt(buf, 0)
	if (rerr != nil && !errors.Is(rerr, io.EOF)) || n > holderMaxBytes {
		return time.Time{}, false
	}
	t, perr := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(buf[:n])))
	if perr != nil {
		return time.Time{}, false
	}
	return t, true
}

// holderMaxBytes bounds a holder line; a longer file is not one writeHolder
// wrote, so its prefix is never parsed.
const holderMaxBytes = 64

// writeHolder records the current UTC time as the lock-acquisition timestamp.
// Best-effort: a failure only degrades the holder age a later contender can
// read, never correctness. Truncate-then-write keeps a shorter line from
// leaving a stale tail.
func writeHolder(f *os.File) {
	line := time.Now().UTC().Format(time.RFC3339Nano) + "\n"
	if err := f.Truncate(0); err != nil {
		return
	}
	_, _ = f.WriteAt([]byte(line), 0)
}
