package envx

import (
	"errors"
	"strconv"
	"time"
)

// A form is what a parsing getter accepts, in the fixed words its error and
// its Warn give for a value that does not parse.
type form struct {
	want     string // the accepted spellings
	overflow string // for a number past the type's range, where one can be
}

var (
	boolForm     = form{want: "want true/1/yes/on or false/0/no/off"}
	intForm      = form{want: "want a base-10 integer such as 8080", overflow: "out of range for an integer"}
	durationForm = form{want: "want a Go duration such as 30s or 1h30m"}
)

// reason is why a value of f failed to parse, never err's text: a parser's
// error repeats the whole input (https://pkg.go.dev/strconv#NumError).
func (f form) reason(err error) string {
	if f.overflow != "" && errors.Is(err, strconv.ErrRange) {
		return f.overflow
	}
	return f.want
}

// malformed is the strict getters' error for key's value of form f. It holds
// the key and fixed words only, so no rendering and no unwrapped error can
// carry the value, which may be a secret wired to the wrong key.
func malformed(key Key, f form, err error) error {
	return errors.New("environment variable " + key.name + ": malformed value: " + f.reason(err))
}

// BoolStrict returns the boolean value of the environment variable key with
// Bool's spellings, leaving a malformed value to the caller instead of logging:
// unset, empty or whitespace only is (false, false, nil), malformed
// (false, false, err), valid (b, true, nil), so only ok tells "set to false"
// from "not set". The error names the key and the accepted spellings, never
// the value.
func BoolStrict(key Key) (value, ok bool, err error) {
	return Source{}.BoolStrict(key)
}

// IntStrict returns the integer value of the environment variable key, leaving
// a malformed value to the caller instead of logging: unset, empty or
// whitespace only is (0, false, nil), malformed (0, false, err), valid
// (n, true, nil). The error names the key and the accepted form, or that the
// value is out of range, never the value.
func IntStrict(key Key) (value int, ok bool, err error) {
	return Source{}.IntStrict(key)
}

// DurationStrict returns the value of the environment variable key, trimmed
// and parsed with time.ParseDuration, leaving a malformed value to the caller
// instead of logging: unset, empty or whitespace only is (0, false, nil),
// malformed (0, false, err), valid (d, true, nil), "0", "+0" and "-0"
// included. The error names the key and the accepted form, never the value.
func DurationStrict(key Key) (value time.Duration, ok bool, err error) {
	return Source{}.DurationStrict(key)
}
