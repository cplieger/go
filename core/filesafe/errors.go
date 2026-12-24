package filesafe

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// What this package refuses. Every error is an [fs.PathError] with the full
// path; it wraps one of these or the error of the system.
var (
	ErrLink        = errors.New("is a link")
	ErrNotFile     = errors.New("is not a regular file")
	ErrNotFolder   = errors.New("is not a folder")
	ErrTooLarge    = errors.New("is larger than allowed")
	ErrLocked      = errors.New("is locked by somebody else")
	ErrNotOurs     = errors.New("belongs to another user")
	ErrOpenToWrite = errors.New("can be changed by every user")
	// ErrNotSynced means that the change is made, but the folder could not be
	// written to the disk, so a power cut may bring the old state back. The
	// same call again is the way to repair it.
	ErrNotSynced = errors.New("is changed, but its folder could not be synced to the disk")
	// ErrOutside means that the name, or a link on the way to it, leads out of
	// the folder. A link inside a folder must be relative.
	ErrOutside = errors.New("leads out of the folder")
)

// pathError is err with the operation and the full path the caller knows. A
// nil err stays nil.
func pathError(op, path string, err error) error {
	if err == nil {
		return nil
	}
	return &fs.PathError{Op: op, Path: path, Err: reason(err)}
}

// reason takes the names off an error of os, which can be those of a temporary
// file or relative to a folder, and says in this package's words what it can.
func reason(err error) error {
	switch e := err.(type) {
	case *fs.PathError:
		err = e.Err
	case *os.LinkError:
		err = e.Err
	}
	switch err {
	case syscall.ELOOP:
		return ErrLink
	case syscall.ENOTDIR:
		return ErrNotFolder
	case syscall.EISDIR, syscall.ENXIO: // ENXIO: a socket
		return ErrNotFile
	}
	// os.Root has no name for this refusal.
	if err.Error() == "path escapes from parent" {
		return ErrOutside
	}
	return err
}
