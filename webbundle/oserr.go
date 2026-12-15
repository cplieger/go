package webbundle

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// osErr reduces an operating-system error to its syscall.Errno, else to
// what its *fs.PathError, *os.LinkError or *os.SyscallError wraps, so its
// text names no path and errors.As reaches none of those types; errors.Is
// still matches the errno and the fs sentinels. The caller names the file.
func osErr(err error) error {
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

// fromDir names p, an absolute path, by its slash path from dir, so a
// message holds no absolute path.
func fromDir(dir, p string) string {
	rel, err := filepath.Rel(dir, p)
	if err != nil {
		return "a path on another volume"
	}
	return filepath.ToSlash(rel)
}
