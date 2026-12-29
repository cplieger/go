package scheduler

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"syscall"

	"github.com/cplieger/go/core/slogx"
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

// fileFault is the *Error for a file operation that failed on the path the
// caller passed. The cause stays whole: the path it names is the caller's own.
func fileFault(op string, err error) *Error {
	return &Error{Op: op, cause: holdCause(err)}
}

// derivedFault re-makes err, a fileFault on a file this package derived, so
// that Op names the file by name and the cause is reduced to its errno:
// errors.As then never reaches the derived path, while errors.Is still
// matches the errno and the fs sentinels. Any other error is returned as is.
func derivedFault(err error, name string) error {
	se, ok := errors.AsType[*Error](err)
	if !ok {
		return err
	}
	return &Error{Op: se.Op + " " + name, cause: holdCause(osCause(causeOf(se.cause)))}
}

// startFault is the *Error for a Command that did not start, its cause
// reduced by osCause. The context's own error is returned as it is.
func startFault(err error) error {
	if err == context.Canceled || err == context.DeadlineExceeded {
		return err
	}
	return &Error{Op: "start command", cause: holdCause(osCause(err))}
}

// osCause reduces an operating-system error to its syscall.Errno, else to
// what its *fs.PathError, *os.LinkError or *os.SyscallError wraps, so no path
// survives in it.
func osCause(err error) error {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return errno
	}
	for {
		if e, ok := errors.AsType[*fs.PathError](err); ok {
			err = e.Err
		} else if e, ok := errors.AsType[*os.LinkError](err); ok {
			err = e.Err
		} else if e, ok := errors.AsType[*os.SyscallError](err); ok {
			err = e.Err
		} else {
			return err
		}
	}
}

// Error is an operation that failed. Its message holds the fixed operation
// and a classified reason, never a path, a caller's value or a foreign
// error's own text, so it is safe to log as is.
type Error struct {
	cause *cause // the cause, behind Unwrap, so no rendering of this struct carries it
	Op    string // the fixed operation, such as "open lock file"
}

func (e *Error) Error() string {
	msg := "scheduler: " + e.Op
	if reason := reasonOf(causeOf(e.cause)); reason != "" {
		msg += ": " + reason
	}
	return msg
}

// Unwrap returns the cause, so errors.Is matches its sentinels. Where the cause is kept
// whole for a file the caller named, errors.As reaches its *fs.PathError.
func (e *Error) Unwrap() error { return causeOf(e.cause) }

// reasonOf is the reason a message renders for err: the operating system's
// own where it has one, else a fixed phrase for a cause this package can
// name, else "". A foreign error's text can hold a path or a caller's value,
// so it never reaches a message.
func reasonOf(err error) string {
	if reason := slogx.Reason(err); reason != "" {
		return reason
	}
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		return "deadline exceeded"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "context deadline exceeded"
	case errors.Is(err, exec.ErrNotFound):
		return "executable not found"
	case errors.Is(err, exec.ErrDot):
		return "executable found only through a relative PATH entry"
	case errors.Is(err, fs.ErrNotExist):
		return "not found"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	case errors.Is(err, fs.ErrExist):
		return "already exists"
	}
	return ""
}
