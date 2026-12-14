package kirocli

import (
	"errors"
	"syscall"
)

// opError is a fixed reason plus at most a bare errno: a *fs.PathError would carry the path, and the path holds the
// session id.
type opError struct {
	errno  error
	reason string
}

func (e *opError) Error() string {
	if e.errno == nil {
		return "kirocli: " + e.reason
	}
	return "kirocli: " + e.reason + ": " + e.errno.Error()
}

func (e *opError) Unwrap() error { return e.errno }

// fail keeps err's errno, so errors.Is(err, fs.ErrNotExist) still answers, and drops every other cause.
func fail(reason string, err error) error {
	e := &opError{reason: reason}
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		e.errno = errno
	}
	return e
}
