package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// openDirInRoot opens dir inside root read-only, refusing anything that is
// not a directory with ENOTDIR, the error the Unix open gives. Go exposes no
// O_DIRECTORY on Windows, so the check runs on the opened handle; a plain
// open cannot hang there, because Windows filesystems hold no FIFOs.
func openDirInRoot(root *os.Root, dir string) (*os.File, error) {
	d, err := root.OpenFile(dir, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	fi, err := d.Stat()
	if err != nil {
		_ = d.Close()
		return nil, err
	}
	if !fi.IsDir() {
		_ = d.Close()
		return nil, &fs.PathError{Op: "openat", Path: dir, Err: syscall.ENOTDIR}
	}
	return d, nil
}

// dirOpenName is name unchanged: Windows has no FIFO to wait on.
func dirOpenName(name string) string { return name }

// childDirOpenName is name unchanged, for the same reason.
func childDirOpenName(name string) string { return name }

// rootOpenErr gives a failed open of a directory as a root the ENOTDIR the Unix
// open gives, when stat, a diagnostic look only, finds a non-directory there:
// os.OpenRoot reports that case on Windows with an error that holds no errno.
// An error that holds one, such as a sharing violation, is kept.
func rootOpenErr(err error, stat func() (os.FileInfo, error)) error {
	pe, ok := err.(*fs.PathError) //nolint:errorlint // the open's own error, unwrapped
	if !ok {
		return err
	}
	if _, isErrno := errors.AsType[syscall.Errno](pe.Err); isErrno {
		return err
	}
	if fi, serr := stat(); serr == nil && !fi.IsDir() {
		return &fs.PathError{Op: pe.Op, Path: pe.Path, Err: syscall.ENOTDIR}
	}
	return err
}
