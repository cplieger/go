// Package ioclass reduces an I/O error to its standard class, so that a
// failure message keeps the class for errors.Is and drops the path, URL or
// cause text the error carries.
package ioclass

import (
	"context"
	"errors"
	"io/fs"
)

// ErrOther is an I/O error of none of the standard classes.
var ErrOther = errors.New("I/O error")

var classes = []error{fs.ErrNotExist, fs.ErrPermission, fs.ErrInvalid, context.Canceled, context.DeadlineExceeded}

// Of returns the first of fs.ErrNotExist, fs.ErrPermission, fs.ErrInvalid,
// context.Canceled and context.DeadlineExceeded that err is, by errors.Is,
// or ErrOther. err must not be nil.
func Of(err error) error {
	for _, class := range classes {
		if errors.Is(err, class) {
			return class
		}
	}
	return ErrOther
}
