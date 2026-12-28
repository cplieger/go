package unpack

import (
	"errors"
	"io"
	"strconv"
	"syscall"
)

// Limit names the [Limits] field a [*LimitError] reports crossed.
type Limit uint8

// The limits, one per [Limits] field.
const (
	MaxBytes Limit = iota + 1
	MaxEntries
	MaxEntryBytes
	MaxDict
)

var limitNames = [...]string{MaxBytes: "max_bytes", MaxEntries: "max_entries", MaxEntryBytes: "max_entry_bytes", MaxDict: "max_dict"}

// String returns the limit's snake_case name for a log field, such as "max_dict", and "unknown" for a value that is
// none of the constants.
func (l Limit) String() string {
	if l == 0 || int(l) >= len(limitNames) {
		return "unknown"
	}
	return limitNames[l]
}

// LimitError reports that the input crossed one of the caller's limits. Every limit this package enforces is reported
// as a *LimitError, and no other failure is, so [errors.As] tells a limit from a corrupt stream.
type LimitError struct {
	// At is the configured bound that was crossed.
	At int64
	// Limit is the crossed [Limits] field. [Decompress] reports its maxOut as MaxBytes.
	Limit Limit
}

func (e *LimitError) Error() string { return "unpack: input exceeds " + e.Limit.String() }

var (
	// ErrNotArchive is [Pick]'s answer for input that holds no archive.
	ErrNotArchive = errors.New("unpack: not an archive")
	// ErrSource is a read of the caller's own source that failed, so the input may be fine. [errors.Is] finds it; the
	// source's own error is not in it.
	ErrSource = errors.New("unpack: the source could not be read")
	// ErrProgram is a program, the one of [Command] or the child that reads a RAR, that could not be started or was ended
	// from outside, as by a machine without memory. So the input may be fine. The text of the error says which.
	ErrProgram = errors.New("unpack: the program that reads this format did not run to its end")
)

// reason is a refusal's text. Every reason is a constant of this package: no error it builds carries an entry name,
// a link target, a header value, a decoder's text or the caller's path.
type reason string

// corrupted is a stream that is corrupt.
const corrupted reason = "corrupt"

// failure is every error this package builds for the input or the destination: a refused entry, a destination
// failure, a corrupt stream, a source that failed or a program that did not run. Its text is the entry's ordinal,
// the reason, and the stream's format or the system's errno, nothing else. A destination failure with an errno has no
// why: its errno is the reason.
type failure struct {
	sentinel error // for errors.Is: zip.ErrAlgorithm for an unsupported method, ErrSource or ErrProgram; nil otherwise
	why      reason
	entry    int64 // the archive entry's ordinal, counted from 1; 0 for none
	errno    syscall.Errno
	f        Format // the stream's format, set only for a corrupt stream
}

func (e *failure) Error() string {
	s := "unpack: "
	if e.entry > 0 {
		s += "entry " + strconv.FormatInt(e.entry, 10) + ": "
	}
	s += string(e.why)
	if e.f != 0 {
		s += " " + e.f.name() + " stream"
	}
	if e.errno != 0 && e.why != "" {
		s += ": "
	}
	if e.errno != 0 {
		s += e.errno.Error()
	}
	return s
}

// Unwrap returns the system's errno, so errors.Is matches fs.ErrExist and the like, or else the sentinel.
func (e *failure) Unwrap() error {
	if e.errno != 0 {
		return e.errno
	}
	return e.sentinel
}

// Is finds the sentinel also beside an errno.
func (e *failure) Is(target error) bool { return e.sentinel != nil && target == e.sentinel } //nolint:errorlint // the sentinel itself

// refuse refuses entry, 0 for none, for why.
func refuse(entry int64, why reason) error { return &failure{why: why, entry: entry} }

// corrupt is f's stream found corrupt.
func corrupt(f Format) error { return &failure{why: corrupted, f: f} }

// unreadable is the caller's source failing.
var unreadable error = &failure{why: "the source could not be read", sentinel: ErrSource}

// destFailed is a failure writing or reading the destination for entry. The cause is reduced to its errno, so
// errors.As never reaches the *fs.PathError or *os.LinkError that names the entry.
func destFailed(entry int64, err error) error {
	if err == nil {
		return nil
	}
	if errno, ok := errors.AsType[syscall.Errno](err); ok && errno != 0 {
		return &failure{errno: errno, entry: entry} // the errno is the reason: "file exists"
	}
	return &failure{why: "the destination refused it", entry: entry}
}

// end reports whether err ends a stream: only the io.EOF sentinel itself does. An error that merely wraps it is a
// failure, so a source that fails at the end of a valid stream never reads as a complete one.
func end(err error) bool { return err == io.EOF } //nolint:errorlint // the sentinel itself, by design
