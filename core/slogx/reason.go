package slogx

import (
	"errors"
	"syscall"
)

// Reason returns the operating system's text for the first syscall.Errno in
// err's tree, as errors.AsType finds it, or "" when the tree holds none. It never
// returns err's own text, which can carry a path, a host or a credential. The
// text is the Errno's Error, so on Unix an errno Go has no name for reads as
// "errno N", N in decimal.
func Reason(err error) string {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return errno.Error()
	}
	return ""
}
