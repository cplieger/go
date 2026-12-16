package unpack

import "io"

// Limit names the bound a [*LimitError] reports crossed.
type Limit uint8

// The limits: MaxBytes is [Decompress]'s maxOut, and MaxDict the maxDict a [Decoder] is given.
const (
	MaxBytes Limit = iota + 1
	MaxDict
)

var limitNames = [...]string{MaxBytes: "max_bytes", MaxDict: "max_dict"}

// String returns the limit's snake_case name for a log field, such as "max_dict", and "unknown" for a value that is
// none of the constants.
func (l Limit) String() string {
	if l == 0 || int(l) >= len(limitNames) {
		return "unknown"
	}
	return limitNames[l]
}

// LimitError reports that the input crossed one of the caller's limits. Every limit this package or a [Decoder]
// enforces is reported as a *LimitError, and no other failure is, so [errors.As] tells a limit from a corrupt
// stream.
type LimitError struct {
	// At is the configured bound that was crossed.
	At int64
	// Limit is the crossed bound.
	Limit Limit
}

func (e *LimitError) Error() string { return "unpack: input exceeds " + e.Limit.String() }

// again is err to hand out: a new copy when it is a *LimitError, so a caller that changes the one it got does not
// change the verdict kept.
func again(err error) error {
	if le, ok := err.(*LimitError); ok && le != nil { //nolint:errorlint // the package's own value, never wrapped
		c := *le
		return &c
	}
	return err
}

// corrupt is a stream in format f that is corrupt or could not be read. Its text is the format alone: no error it
// builds carries a decoder's text, an input value or the caller's path.
type corrupt Format

func (e corrupt) Error() string {
	return "unpack: corrupt or unreadable " + Format(e).name() + " stream"
}

// end reports whether err ends a stream: only the io.EOF sentinel itself does. An error that merely wraps it is a
// failure, so a source that fails at the end of a valid stream never reads as a complete one.
func end(err error) bool { return err == io.EOF } //nolint:errorlint // the sentinel itself, by design
