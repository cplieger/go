package httpserver

import (
	"strconv"

	"github.com/cplieger/go/core/jsonx"
)

// DecodeRefusalReason names which refusal a [DecodeRefusalError] is, so an
// app words its 400 answer by switching on [DecodeRefusalError.Reason] rather
// than matching its text. The set only grows: a release may add a reason, and
// never removes or renumbers one.
type DecodeRefusalReason int

// The reasons DecodeJSONInto refuses a body that arrived whole.
const (
	// DecodeMalformed: the body is not JSON.
	DecodeMalformed DecodeRefusalReason = iota + 1
	// DecodeInvalidText: a string or member name is invalid UTF-8 or holds a
	// lone surrogate.
	DecodeInvalidText
	// DecodeRepeatedMember: an object names one member twice, or two that one
	// map takes for the same key.
	DecodeRepeatedMember
	// DecodeUnknownMember: a member names no field of the struct it decodes
	// into, at any depth. A name in another case is another name.
	DecodeUnknownMember
	// DecodeTrailingData: anything but JSON whitespace follows the value.
	DecodeTrailingData
	// DecodeOverLimit: nesting deeper than 64, or more than 100,000 array
	// elements and object members in all.
	DecodeOverLimit
	// DecodeValueRefused: a value its Go type refuses, by kind, by range or in
	// the type's own decode method, whose error Unwrap returns.
	DecodeValueRefused
	// DecodeNoDestination: v is not a non-nil pointer, a bug in the caller.
	DecodeNoDestination
)

var decodeRefusalNames = [...]string{
	DecodeMalformed:      "malformed",
	DecodeInvalidText:    "invalid_text",
	DecodeRepeatedMember: "repeated_member",
	DecodeUnknownMember:  "unknown_member",
	DecodeTrailingData:   "trailing_data",
	DecodeOverLimit:      "over_limit",
	DecodeValueRefused:   "value_refused",
	DecodeNoDestination:  "no_destination",
}

// String returns the reason's fixed snake_case name, for a log field, or
// DecodeRefusalReason(n) for a value outside the constants.
func (r DecodeRefusalReason) String() string {
	if r >= DecodeMalformed && int(r) < len(decodeRefusalNames) {
		return decodeRefusalNames[r]
	}
	return "DecodeRefusalReason(" + strconv.Itoa(int(r)) + ")"
}

var decodeRefusalText = [...]string{
	0:                    "httpserver: no decode refusal",
	DecodeMalformed:      "httpserver: request body is not JSON",
	DecodeInvalidText:    "httpserver: request body holds a string that is not Unicode text",
	DecodeRepeatedMember: "httpserver: request body names an object member twice",
	DecodeUnknownMember:  "httpserver: request body names an object member no field takes",
	DecodeTrailingData:   "httpserver: unexpected data after the JSON value in the request body",
	DecodeOverLimit:      "httpserver: request body nests too deep or holds too many elements",
	DecodeValueRefused:   "httpserver: request body holds a value its Go type refuses",
	DecodeNoDestination:  "httpserver: DecodeJSONInto needs a non-nil pointer",
}

// DecodeRefusalError is DecodeJSONInto's refusal of a body that arrived
// whole. Read it with errors.AsType. No fmt verb prints a byte of the body:
// its text is fixed, and fmt prints its boxed cause as an address. Only
// DecodeJSONInto builds one: the zero DecodeRefusalError is no refusal.
type DecodeRefusalError struct {
	cause  *causeHolder
	reason DecodeRefusalReason
	offset int
}

// Reason is which refusal this is.
func (e *DecodeRefusalError) Reason() DecodeRefusalReason { return e.reason }

// Offset is a byte offset into the body as it was sent, or -1 where the
// refusal has none: a value its Go type refuses that the decoder did not
// place, DecodeNoDestination and the zero DecodeRefusalError.
func (e *DecodeRefusalError) Offset() int {
	if e.reason == 0 {
		return -1
	}
	return e.offset
}

// Error is the reason's fixed text, followed by the byte offset where there
// is one.
func (e *DecodeRefusalError) Error() string {
	if e.Offset() < 0 {
		return decodeRefusalText[e.reason]
	}
	return decodeRefusalText[e.reason] + " at byte " + strconv.Itoa(e.offset)
}

// Unwrap returns, for DecodeValueRefused, the error of the type's own decode
// method or what Go says of the value, which can quote the body; nil where the
// value had another JSON kind, and for every other reason.
func (e *DecodeRefusalError) Unwrap() error { return e.cause.unwrap() }

// decodeRefusal names err, jsonx.Unmarshal's own error, which is a
// [jsonx.ErrConfig] for a wrong destination and a *jsonx.Error otherwise.
func decodeRefusal(err error) error {
	refused, ok := err.(*jsonx.Error) //nolint:errorlint // one below it is a decode method's own
	if !ok {
		return &DecodeRefusalError{reason: DecodeNoDestination, offset: -1}
	}
	reason := DecodeValueRefused
	switch refused.Kind {
	case jsonx.Malformed:
		reason = DecodeMalformed
	case jsonx.InvalidUTF8:
		reason = DecodeInvalidText
	case jsonx.DuplicateName:
		reason = DecodeRepeatedMember
	case jsonx.UnknownField:
		reason = DecodeUnknownMember
	case jsonx.TrailingData:
		reason = DecodeTrailingData
	case jsonx.TooManyElements, jsonx.TooDeep:
		reason = DecodeOverLimit
	}
	return &DecodeRefusalError{cause: holdCause(refused.Unwrap()), reason: reason, offset: int(refused.Offset)}
}
