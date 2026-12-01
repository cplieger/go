package envx

import (
	"errors"
	"reflect"
	"strconv"
	"time"
)

// ParseError reports a malformed value from IntStrict or DurationStrict. Value
// is the whole trimmed string the parser rejected, so a caller can quote it
// without a second, untrimmed read; Error prints it capped at 64 bytes, and a
// caller that prints Value caps it too. BoolStrict never returns one, because
// its value must not be echoed. errors.As reaches *strconv.NumError through
// Err, whose own text repeats the whole value.
type ParseError struct {
	// Err is the underlying strconv or time parse error.
	Err error
	// Key is the environment variable name whose value did not parse.
	Key Key
	// Value is the trimmed value the parser rejected.
	Value string
}

// Error implements the error interface: the key, the value quoted and capped
// at 64 bytes, then a fixed reason for Err, never Err's own text: "invalid
// syntax" or "value out of range" for strconv.ErrSyntax or strconv.ErrRange,
// one invalid-duration reason for a time.ParseDuration error, and
// "unrecognized reason" for any other cause. An empty Value or a nil Err
// leaves its part out.
func (e *ParseError) Error() string {
	msg := "environment variable " + string(e.Key) + ": malformed value"
	if e.Value != "" {
		msg += " " + quoteCapped(e.Value, valueEchoMax)
	}
	if reason := parseReason(e.Err); reason != "" {
		msg += ": " + reason
	}
	return msg
}

// Unwrap answers the underlying parse error.
func (e *ParseError) Unwrap() error { return e.Err }

// durationErrorType is the type of time.ParseDuration's error, which time does
// not export (https://go.dev/src/time/format.go), so errors.As can find it
// only through a reflect-built target.
var durationErrorType = reflect.TypeOf(func() error {
	_, err := time.ParseDuration("x")
	return err
}())

// parseReason is the fixed reason ParseError.Error gives for err, found with
// errors.Is and errors.As. It never formats err: a parser's text repeats the
// whole input (https://pkg.go.dev/strconv#NumError), and the cause of a
// ParseError a caller builds can hold anything.
func parseReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, strconv.ErrSyntax):
		return strconv.ErrSyntax.Error()
	case errors.Is(err, strconv.ErrRange):
		return strconv.ErrRange.Error()
	case errors.As(err, reflect.New(durationErrorType).Interface()):
		return "invalid duration (want a form such as 30s or 1h30m)"
	}
	return "unrecognized reason"
}

// BoolStrict returns the boolean value of the environment variable key with
// Bool's spellings, leaving a malformed value to the caller instead of logging:
// unset or empty is (false, false, nil), malformed (false, false, err), valid
// (b, true, nil), so only ok tells "set to false" from "not set". The error
// names the key and the accepted spellings, never the value, so use it for a
// key an operator could wire to a secret by mistake.
func BoolStrict(key Key) (value, ok bool, err error) {
	return Source{}.BoolStrict(key)
}

// IntStrict returns the integer value of the environment variable key, leaving
// a malformed value to the caller instead of logging: unset or empty is
// (0, false, nil), malformed (0, false, *ParseError), valid (n, true, nil).
func IntStrict(key Key) (value int, ok bool, err error) {
	return Source{}.IntStrict(key)
}

// DurationStrict returns the value of the environment variable key parsed with
// time.ParseDuration, leaving a malformed value, a bare number included, to the
// caller instead of logging: unset or empty is (0, false, nil), malformed
// (0, false, *ParseError), valid (d, true, nil).
func DurationStrict(key Key) (value time.Duration, ok bool, err error) {
	return Source{}.DurationStrict(key)
}
