// Package pathless builds kirocli's errors: a fixed reason and at most a bare errno, never a path or a session id.
package pathless

import (
	"errors"
	"syscall"
)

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

// Error keeps err's errno, so errors.Is(err, fs.ErrNotExist) still answers, and drops every other cause: a
// *fs.PathError would carry the path, and a path can hold a session id.
func Error(reason string, err error) error {
	e := &opError{reason: reason}
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		e.errno = errno
	}
	return e
}
