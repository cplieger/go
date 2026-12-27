package filesafe

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"syscall"
)

// Cause names why an operation on a file or a folder failed, so that every app
// says the same of the same fault. It encodes as text by its name, so a log field
// or a stored state carries "full", never the number. The set only grows.
type Cause uint8

// The causes [CauseOf] reports.
const (
	CauseUnknown      Cause = iota // nil, or an error no other cause names
	CauseNotFound                  // nothing has this name
	CauseExists                    // something has this name already, or the folder is not empty
	CausePermission                // the app may not do this
	CauseFull                      // the disk is full, or a quota is used up
	CauseTooLarge                  // the file is over the size limit of the app or of the disk
	CauseReadOnly                  // the disk is mounted read-only
	CauseNotDirectory              // something else stands where a folder is expected
	CauseNotRegular                // something else stands where a file is expected
	CauseSymlink                   // a link stands where none is followed, or links lead in a circle
	CauseNotOwned                  // another user owns it than expected
	CauseMode                      // the disk does not keep the permissions asked for
	CauseRaced                     // it changed between the check and the act; a second try is right
	CauseBusy                      // a program holds it, or something is mounted there
	CauseExhausted                 // the machine has no open files, processes or memory left
	CauseIO                        // the disk or the network share failed
	CauseCanceled                  // a context or a deadline ended first
)

var causeWords = [...]struct{ name, sentence string }{
	CauseUnknown:      {"unknown", "The cause is not known."},
	CauseNotFound:     {"not_found", "It does not exist."},
	CauseExists:       {"exists", "Something is already there."},
	CausePermission:   {"permission", "The app is not allowed to do this. Check the owner and the permissions."},
	CauseFull:         {"full", "The disk is full, or its quota is used up."},
	CauseTooLarge:     {"too_large", "The file is larger than allowed."},
	CauseReadOnly:     {"read_only", "The disk is mounted read-only."},
	CauseNotDirectory: {"not_directory", "This is not a folder."},
	CauseNotRegular:   {"not_regular", "This is not a file."},
	CauseSymlink:      {"symlink", "This is a link, and the app does not follow it."},
	CauseNotOwned:     {"not_owned", "It belongs to another user than expected."},
	CauseMode:         {"mode", "The disk does not keep the permissions the app sets."},
	CauseRaced:        {"raced", "It changed while the app opened it. Try again."},
	CauseBusy:         {"busy", "It is in use."},
	CauseExhausted:    {"exhausted", "The machine is out of open files, processes or memory."},
	CauseIO:           {"io", "The disk or the network share reported an error."},
	CauseCanceled:     {"canceled", "It was stopped before it ended."},
}

// String returns the cause's snake_case name, or Cause(n) for a value outside
// the constants.
func (c Cause) String() string {
	if int(c) < len(causeWords) {
		return causeWords[c].name
	}
	return "Cause(" + strconv.Itoa(int(c)) + ")"
}

// Describe returns one sentence for a person, without a path or a name. It is
// CauseUnknown's for a value outside the constants.
func (c Cause) Describe() string {
	if int(c) < len(causeWords) {
		return causeWords[c].sentence
	}
	return causeWords[CauseUnknown].sentence
}

// MarshalText returns the cause's name, and refuses a value outside the
// constants.
func (c Cause) MarshalText() ([]byte, error) {
	if int(c) >= len(causeWords) {
		return nil, fmt.Errorf("filesafe: no cause %d", uint8(c))
	}
	return []byte(causeWords[c].name), nil
}

// UnmarshalText reads a name [Cause.MarshalText] writes, and refuses any other
// with [ErrUnknownCause], which does not quote it.
func (c *Cause) UnmarshalText(text []byte) error {
	for i := range causeWords {
		if string(text) == causeWords[i].name {
			*c = Cause(i)
			return nil
		}
	}
	return ErrUnknownCause
}

// ErrUnknownCause is [Cause.UnmarshalText]'s refusal of text no
// [Cause.MarshalText] writes.
var ErrUnknownCause = errors.New("filesafe: unknown cause")

// causes are the errors each cause is known by. The first row that matches
// decides: this package's own verdicts, then the end of a context, then the
// system's numbers, the general ones last.
var causes = []struct {
	err   error
	cause Cause
}{
	{ErrRaced, CauseRaced},
	{ErrNotOwned, CauseNotOwned},
	{ErrModeNotStored, CauseMode},
	{ErrSymlinkTarget, CauseSymlink},
	{ErrNotRegular, CauseNotRegular},
	{ErrNotDirectory, CauseNotDirectory},
	{ErrFileTooLarge, CauseTooLarge},
	{ErrLeaseHeld, CauseBusy},

	{context.Canceled, CauseCanceled},
	{context.DeadlineExceeded, CauseCanceled},
	{os.ErrDeadlineExceeded, CauseCanceled},

	{syscall.ENOSPC, CauseFull},
	{syscall.EDQUOT, CauseFull},
	{syscall.EFBIG, CauseTooLarge},
	{syscall.EROFS, CauseReadOnly},
	{syscall.ENOTDIR, CauseNotDirectory},
	{syscall.EISDIR, CauseNotRegular},
	{syscall.ELOOP, CauseSymlink},
	{syscall.EBUSY, CauseBusy},
	{syscall.ETXTBSY, CauseBusy},
	{syscall.EMFILE, CauseExhausted},
	{syscall.ENFILE, CauseExhausted},
	{syscall.EAGAIN, CauseExhausted},
	{syscall.ENOMEM, CauseExhausted},
	{syscall.EIO, CauseIO},
	{syscall.ESTALE, CauseIO},
	{syscall.ENXIO, CauseIO},
	{syscall.ENODEV, CauseIO},
	{syscall.ENOTCONN, CauseIO},
	{syscall.EHOSTDOWN, CauseIO},
	{syscall.ETIMEDOUT, CauseIO},

	{fs.ErrNotExist, CauseNotFound},
	{fs.ErrExist, CauseExists},
	{fs.ErrPermission, CausePermission},
}

// CauseOf names why an operation on a file failed, for an error of this package,
// of package os or of a system call, wrapped or not. It asks errors.Is and never
// reads a text, so an error that only prints a cause is CauseUnknown, and so is
// nil. It names the first fault it knows of several joined ones.
func CauseOf(err error) Cause {
	for _, c := range causes {
		if errors.Is(err, c.err) {
			return c.cause
		}
	}
	return CauseUnknown
}
