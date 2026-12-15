// Package osreason is filesafe's copy of slogx.Reason, kept because filesafe
// imports no other module of this repository. Being internal, code outside
// the module cannot import it.
package osreason

import (
	"errors"
	"syscall"
)

// Reason returns the operating system's text for the first syscall.Errno in
// err's tree, or "" when the tree holds none, never err's own text.
//
// copy-of: github.com/cplieger/go/slogx@v1.2.0-dev.6 Reason
func Reason(err error) string {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return errno.Error()
	}
	return ""
}
