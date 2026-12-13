package scheduler

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"github.com/cplieger/go/filesafe"
)

// holderMaxBytes bounds the holder-file read; writeHolder's line is 20 to 31
// bytes.
const holderMaxBytes = 64

// Lock is an exclusive lease on a lock file, taken with filesafe.TryLease. It
// is the overlap guard for a scheduled job: it serializes runs both in-process
// (a startup run racing a tick) and cross-process (an external trigger — a
// docker exec — racing the built-in loop), because the lease is a flock(2) on
// the open file, so two TryLock calls contend even within one process.
type Lock struct {
	lease *filesafe.Lease
}

// TryLock takes a non-blocking exclusive lock on path, creating it at 0600
// (a relative path resolves against the working directory), and records the
// acquisition time in path+".holder" for ReadHolder. ok is false without error
// while another holder owns it; release an acquired lock with Unlock. A failure
// is an *Error whose Path() answers path. A symlink, a special file, another
// user's file or one with group or other access at path is refused (filesafe's
// ErrSymlinkTarget, ErrNotRegular, ErrNotOwned, ErrModeTooOpen), and a file
// replaced mid-attempt is ErrRaced. Keep path's directory private.
func TryLock(path string) (l *Lock, ok bool, err error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, false, pathFault("open lock file", path, err)
	}
	lease, err := filesafe.TryLease(abs)
	if errors.Is(err, filesafe.ErrLeaseHeld) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, pathFault("open lock file", path, err)
	}
	writeHolder(holderPath(abs))
	return &Lock{lease: lease}, true, nil
}

// Unlock releases the lock. The lock file and its holder file are left on
// disk, reused across runs; the holder file is irrelevant while the lock is
// free.
func (l *Lock) Unlock() {
	_ = l.lease.Close()
}

// ReadHolder reads the acquisition timestamp the current holder of the lock at
// path recorded. known is false when the timestamp could not be read — the
// holder had not written it yet, or the file is absent, malformed or not a
// regular file — in which case since is the zero time. The value is
// observability-only (a contender reporting how long the holder has run) and
// never affects locking correctness; it is meaningful only while the lock is
// actually held.
func ReadHolder(path string) (since time.Time, known bool) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return time.Time{}, false
	}
	raw, err := filesafe.ReadBounded(context.Background(), holderPath(abs), holderMaxBytes)
	if err != nil {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(raw)))
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// holderPath names the file beside a lock file that holds its holder's
// acquisition time: a lease gives no write access to its own lock file.
func holderPath(lockPath string) string { return lockPath + ".holder" }

// writeHolder records the current UTC time as the lock-acquisition timestamp.
// Best-effort: a failure only degrades the holder age a later contender can
// read, never correctness.
func writeHolder(path string) {
	line := time.Now().UTC().Format(time.RFC3339Nano) + "\n"
	_, _ = filesafe.WriteFile(context.Background(), path, []byte(line), filesafe.WithMode(0o600))
}
