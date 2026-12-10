package scheduler

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"syscall"
	"time"
)

// The executor's errors.
var (
	ErrUnknownKind   = errors.New("scheduler: unknown kind")
	ErrScope         = errors.New("scheduler: scope outside its grammar")
	ErrTooManyScopes = errors.New("scheduler: more than 64 scheduled scopes")
	ErrLease         = errors.New("scheduler: a kind's watch lease is zero")  // Schedule
	ErrCovered       = errors.New("scheduler: covered by a job that started") // matched through *CoveredError
	ErrYieldTooLong  = errors.New("scheduler: yield more than 24 hours ahead")
	ErrBatchSize     = errors.New("scheduler: batch item count outside 1 to MaxItems") // Start; the wire refuses the count first
	ErrProposed      = errors.New("scheduler: job already proposed")                   // Run.Propose a second time in one job

	ErrQueueFull        = errors.New("scheduler: queue full")               // queue_full
	ErrCapacity         = errors.New("scheduler: no room for a record")     // job_capacity; Records.Insert
	ErrRecent           = errors.New("scheduler: ran recently")             // job_recent, matched through *RecentError
	ErrUnknownJob       = errors.New("scheduler: unknown job")              // job_unknown; Cancel, Records.Get, Records.Dismiss
	ErrNotCancellable   = errors.New("scheduler: job not cancellable")      // job_not_cancellable
	ErrCommitting       = errors.New("scheduler: job is committing")        // job_committing
	ErrUnknownLine      = errors.New("scheduler: unknown line")             // line_unknown; Records.Dismiss
	ErrStoreUnavailable = errors.New("scheduler: record store unavailable") // wraps a failed Records call: an admission write, or Cancel's read of a job no longer live; store_unavailable
	ErrKeyMismatch      = errors.New("scheduler: idempotency key reused")   // idempotency_key_reused: a Key held for another Fingerprint; Start
)

// cause holds a failed operation's cause behind a pointer. fmt renders an
// interface field's contents, so a cause kept in the error struct itself
// reaches %#v on the pointer, %+v on the dereferenced value and a slog
// handler given either; behind this holder each renders an address.
type cause struct{ err error }

// holdCause puts err behind a cause, nil for a nil err.
func holdCause(err error) *cause {
	if err == nil {
		return nil
	}
	return &cause{err: err}
}

// causeOf is the error c holds, nil for a nil c.
func causeOf(c *cause) error {
	if c == nil {
		return nil
	}
	return c.err
}

// storeFault wraps a failed Records call as ErrStoreUnavailable under the
// fixed operation op. An exact context error stays as it is: it is the
// caller's own ending, not a store fault. A decorated one keeps that class
// rather than the store's text, which the caller's logs would otherwise
// carry.
func storeFault(op string, err error) error {
	switch {
	case err == context.Canceled, err == context.DeadlineExceeded:
		return err
	case errors.Is(err, context.Canceled):
		return &Error{Class: context.Canceled, Op: op, cause: holdCause(err)}
	case errors.Is(err, context.DeadlineExceeded):
		return &Error{Class: context.DeadlineExceeded, Op: op, cause: holdCause(err)}
	}
	return &Error{Class: ErrStoreUnavailable, Op: op, cause: holdCause(err)}
}

// pathFault is the *Error for a file operation that failed on path.
func pathFault(op, path string, err error) *Error {
	return &Error{Op: op, path: &path, cause: holdCause(err)}
}

// CoveredError is Yield's answer when a job whose kind covers the yielded one
// started. errors.Is(err, ErrCovered) holds for it.
type CoveredError struct{ By ID }

func (e *CoveredError) Error() string { return ErrCovered.Error() + ": " + string(e.By) }

// Is reports whether target is ErrCovered.
func (*CoveredError) Is(target error) bool { return target == ErrCovered }

// RecentError refuses a request under its kind's Fresh window, which ends at
// Until. errors.Is(err, ErrRecent) holds for it.
type RecentError struct{ Until time.Time }

func (e *RecentError) Error() string {
	return ErrRecent.Error() + " until " + e.Until.UTC().Format(time.RFC3339Nano)
}

// Is reports whether target is ErrRecent.
func (*RecentError) Is(target error) bool { return target == ErrRecent }

// Error is an operation that failed. Its message holds the fixed operation
// and a classified reason, never a path, a caller's value or a foreign
// error's own text, so it is safe to log as is.
type Error struct {
	Class error   // the failure's class, such as ErrStoreUnavailable, where it has one
	cause *cause  // the cause, behind Unwrap, so no rendering of this struct carries it
	path  *string // behind Path(), so no rendering of this struct carries it
	Op    string  // the fixed operation, such as "open lock file"
}

// Path returns the file path the failed operation used, "" for a failure that
// names none. The path is the caller's own text and must not be logged.
func (e *Error) Path() string {
	if e.path == nil {
		return ""
	}
	return *e.path
}

func (e *Error) Error() string {
	msg := "scheduler: " + e.Op
	if e.Class != nil {
		msg = e.Class.Error() + ": " + e.Op
	}
	if reason := reasonOf(causeOf(e.cause)); reason != "" {
		msg += ": " + reason
	}
	return msg
}

// Unwrap returns the class and the cause, so errors.Is matches the class and
// the cause's sentinels, and errors.As reaches the *fs.PathError.
func (e *Error) Unwrap() []error {
	out := make([]error, 0, 2)
	if e.Class != nil {
		out = append(out, e.Class)
	}
	if err := causeOf(e.cause); err != nil {
		out = append(out, err)
	}
	return out
}

// osReason returns the operating system's own reason for err, "" when err
// holds none. A syscall.Errno's text is a fixed table entry, so it names no
// path, unlike the *fs.PathError or *os.LinkError around it.
func osReason(err error) string {
	errno, ok := errors.AsType[syscall.Errno](err)
	if !ok {
		return ""
	}
	return errnoReason(errno)
}

// errnoReasons is this package's own text for each errno it names.
// syscall.Errno.Error() formats an unlisted number into its text, which a
// caller choosing the number then publishes, so the reason is read here
// rather than from it.
var errnoReasons = map[syscall.Errno]string{
	syscall.EACCES:       "permission denied",
	syscall.EPERM:        "operation not permitted",
	syscall.ENOENT:       "no such file or directory",
	syscall.EEXIST:       "file exists",
	syscall.ENOTDIR:      "not a directory",
	syscall.EISDIR:       "is a directory",
	syscall.ENOSPC:       "no space left on device",
	syscall.EROFS:        "read-only file system",
	syscall.EIO:          "input/output error",
	syscall.EMFILE:       "too many open files",
	syscall.ENFILE:       "too many open files in system",
	syscall.EAGAIN:       "resource temporarily unavailable",
	syscall.EINTR:        "interrupted system call",
	syscall.EPIPE:        "broken pipe",
	syscall.ECONNREFUSED: "connection refused",
	syscall.ECONNRESET:   "connection reset by peer",
	syscall.EADDRINUSE:   "address already in use",
	syscall.ENOTEMPTY:    "directory not empty",
	syscall.ETIMEDOUT:    "connection timed out",
	syscall.EBADF:        "bad file descriptor",
	syscall.EBUSY:        "device or resource busy",
	syscall.EINVAL:       "invalid argument",
	syscall.ENOMEM:       "cannot allocate memory",
	syscall.ELOOP:        "too many levels of symbolic links",
	syscall.ENAMETOOLONG: "file name too long",
	syscall.EDQUOT:       "disk quota exceeded",
	syscall.ENODEV:       "no such device",
	syscall.EXDEV:        "invalid cross-device link",
	syscall.ENOSYS:       "function not implemented",
	syscall.EMSGSIZE:     "message too long",
	syscall.ENETUNREACH:  "network is unreachable",
	syscall.EHOSTUNREACH: "no route to host",
	syscall.ENOTCONN:     "transport endpoint is not connected",
	syscall.ESPIPE:       "illegal seek",
	syscall.EOPNOTSUPP:   "operation not supported",
	syscall.EFBIG:        "file too large",
	syscall.EMLINK:       "too many links",
}

// errnoReason is this package's own text for errno, a fixed fallback for one
// it does not name.
func errnoReason(errno syscall.Errno) string {
	if reason, ok := errnoReasons[errno]; ok {
		return reason
	}
	// ENOTSUP holds EOPNOTSUPP's value on Linux, so it cannot be a second key.
	if errno == syscall.ENOTSUP {
		return "operation not supported"
	}
	return "operating system error"
}

// logReason is the reason a log line carries for err: reasonOf's where this
// package can name one, and a fixed phrase otherwise, so the attribute is
// never blank.
func logReason(err error) string {
	if reason := reasonOf(err); reason != "" {
		return reason
	}
	return "no reason this package can name"
}

// reasonOf is the reason a message renders for err: the operating system's
// own where it has one, else a fixed phrase for a cause this package can
// name, else "". A foreign error's text can hold a path or a caller's value,
// so it never reaches a message.
func reasonOf(err error) string {
	if reason := osReason(err); reason != "" {
		return reason
	}
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		return "deadline exceeded"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "context deadline exceeded"
	case errors.Is(err, fs.ErrNotExist):
		return "not found"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	case errors.Is(err, fs.ErrExist):
		return "already exists"
	}
	return ""
}
