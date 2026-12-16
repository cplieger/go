package httpserver

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"
)

var fsClasses = []error{fs.ErrNotExist, fs.ErrPermission, fs.ErrExist, fs.ErrInvalid, fs.ErrClosed}

// fsError is a file system failure reduced to what, fixed text that names the
// file by its setting or position, and the failure's errno or io/fs class.
// The path an *fs.PathError holds and any other text a custom fs.FS wrote are
// dropped, and errors.Is still reaches the class.
func fsError(what string, err error) error {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return fmt.Errorf("%s: %w", what, errno)
	}
	for _, class := range fsClasses {
		if errors.Is(err, class) {
			return fmt.Errorf("%s: %w", what, class)
		}
	}
	return errors.New(what)
}
