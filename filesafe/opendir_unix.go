//go:build !windows

package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// openDirInRoot opens dir inside root read-only, refusing anything that is
// not a directory with ENOTDIR. O_DIRECTORY, not root.Open: a reader-less
// FIFO would block a plain O_RDONLY open(2) forever. O_NONBLOCK covers the
// same hazard again.
func openDirInRoot(root *os.Root, dir string) (*os.File, error) {
	f, err := root.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, notDirectoryErr(err)
	}
	return f, nil
}

// rootOpenErr is err: a failed open of a directory as a root already says
// ENOTDIR for a non-directory here.
func rootOpenErr(err error, _ func() (os.FileInfo, error)) error { return err }

// notDirectoryErr returns the error of a failed O_DIRECTORY open, with
// EOPNOTSUPP reported as ENOTDIR. OpenBSD, NetBSD and DragonFly test for a
// socket before O_DIRECTORY and answer EOPNOTSUPP (vn_open in vfs_vnops.c).
// os.Root translates that errno only for intermediate components
// (os/root_unix.go rootOpenDir).
func notDirectoryErr(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok && errors.Is(pe.Err, syscall.EOPNOTSUPP) {
		return &fs.PathError{Op: pe.Op, Path: pe.Path, Err: syscall.ENOTDIR}
	}
	return err
}

// dirOpenName is an ambient path with a trailing separator, which the kernel
// resolves only to a directory, in the same path walk as the open: a FIFO,
// socket or file there answers ENOTDIR at once instead of an open that waits
// on a FIFO with no writer, which os.Open and os.OpenRoot would, opening
// their final component with neither O_DIRECTORY nor O_NONBLOCK. It is for
// those two only: inside an os.Root a trailing separator is resolved in user
// space, by an lstat and then an openat without O_DIRECTORY, so a FIFO
// swapped in between the two would hang the open; use childDirOpenName.
func dirOpenName(name string) string {
	if strings.HasSuffix(name, string(filepath.Separator)) {
		return name
	}
	return name + string(filepath.Separator)
}

// childDirOpenName is an in-root name with "/." appended, for Root.OpenRoot.
// os.Root opens every component but the last with O_DIRECTORY, so name is
// opened as a directory and "." inside it: a FIFO swapped in for name answers
// ENOTDIR instead of blocking. The child root keeps the "/." in its Name()
// ("<root>/d/.", or "<root>/./d/." after pinDirInRoot opens "."), and so does
// the Name of a plain *os.File opened through it, and so do errors from that
// file's own handle, so the package's own reports clean it with filepath.Join
// or filepath.Clean before a caller sees a path.
func childDirOpenName(name string) string { return name + string(filepath.Separator) + "." }
