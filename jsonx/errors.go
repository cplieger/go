package jsonx

import (
	"bytes"
	"errors"
	"strconv"
)

// Sentinel errors [Unmarshal] returns, matched with errors.Is.
var (
	// ErrLimit reports that a document exceeded one of the caller's bounds.
	// Every *LimitError wraps it, so a consumer can classify "too big to be
	// worth decoding" with one errors.Is and read *LimitError only when it
	// wants the specific bound.
	ErrLimit = errors.New("jsonx: limit exceeded")
	// ErrInvalidLimits reports a negative bound: a mistake in the CALLER, not
	// a property of the document. A zero bound takes its default instead.
	ErrInvalidLimits = errors.New("jsonx: invalid limits")
	// ErrNoDestination reports that Unmarshal's destination was not a non-nil
	// pointer. Unmarshal reads no bytes and changes nothing.
	ErrNoDestination = errors.New("jsonx: destination must be a non-nil pointer")
	// ErrTrailingData reports anything but JSON whitespace after the top-level
	// value, a second value and garbage alike, which json.Unmarshal also
	// refuses. Its *OffsetError's Offset is the first byte after the value
	// that is not whitespace.
	ErrTrailingData = errors.New("jsonx: trailing data after top-level value")
	// ErrMalformed reports a document that is not valid JSON. Its
	// *OffsetError's Offset is where the last complete token ends, at or
	// before the fault rather than at it, and the error carries no document
	// bytes.
	ErrMalformed = errors.New("jsonx: malformed JSON")
	// ErrInvalidUTF8 reports a string, a name or a value, that is not
	// Unicode text: invalid UTF-8, which RFC 8259 §8.1 forbids, an escaped
	// surrogate with no partner (RFC 8259 §8.2), and a noncharacter (RFC 7493
	// §2.1) when Limits.RefuseNoncharacters is set. Its *OffsetError's Offset
	// is the string's opening quote, the text gives a byte at or before it, and
	// the error carries no document bytes.
	ErrInvalidUTF8 = errors.New("jsonx: invalid Unicode text in a string")
	// ErrUnknownField reports, under Limits.RefuseUnknownFields, an object
	// member that names no field of the struct it decodes into. Its
	// *OffsetError's Offset is the opening quote of the member's name, the
	// text gives the byte where the name ends, and the error carries no
	// document bytes, the name included.
	ErrUnknownField = errors.New("jsonx: object member names no struct field")
)

// OffsetError reports a refusal at a position in the document, for
// ErrMalformed, ErrInvalidUTF8, ErrDuplicateKey, ErrTrailingData and
// ErrUnknownField. Match the class with errors.Is against the sentinel, which
// Unwrap returns, and read the position with errors.AsType rather than parsing
// the text. Each sentinel's doc names the byte Offset points at.
type OffsetError struct {
	// Err is the sentinel the refusal matches.
	Err error
	// detail is the message's text after Err's.
	detail string
	// Offset is a byte offset into the document, as LimitError.Offset is.
	Offset int
}

var _ error = (*OffsetError)(nil)

// Error implements error. A zero OffsetError renders its offset alone.
func (e *OffsetError) Error() string {
	if e.Err == nil {
		return "jsonx: refused at byte " + strconv.Itoa(e.Offset)
	}
	return e.Err.Error() + e.detail
}

// Unwrap returns Err.
func (e *OffsetError) Unwrap() error { return e.Err }

// Kind names which bound a *LimitError reports, so a consumer can branch or
// log on the specific bound without parsing an error string.
type Kind uint8

// The bounds [Unmarshal] enforces. KindUnknown is the zero value and never
// appears in a returned error.
const (
	KindUnknown Kind = iota
	// KindBytes: len(data) exceeded Limits.MaxBytes.
	KindBytes
	// KindElements: the document carried more array elements and object
	// members than Limits.MaxElements.
	KindElements
	// KindDepth: container nesting exceeded Limits.MaxDepth.
	KindDepth
)

// what returns the noun this bound is about, for the error message.
func (k Kind) what() string {
	switch k {
	case KindBytes:
		return "document"
	case KindElements:
		return "element count"
	case KindDepth:
		return "nesting depth"
	default:
		return "unknown bound"
	}
}

// String implements fmt.Stringer with the same noun the error message uses.
func (k Kind) String() string { return k.what() }

// LimitError reports which bound a document exceeded. Match it with
// errors.AsType; match the class with errors.Is against ErrLimit.
//
// It carries no excerpt of the document, because the offending bytes are
// untrusted input and an error built from them would be an unbounded,
// unsanitized string on its way to a log line, which is the amplification this
// package exists to stop reintroduced through its own diagnostics.
type LimitError struct {
	// Kind names the bound that fired.
	Kind Kind
	// Limit is the configured bound.
	Limit int
	// Offset is the byte offset in the document where the rejection was
	// detected, or 0 for KindBytes, which is detected before any byte is read.
	Offset int
}

var _ error = (*LimitError)(nil)

// Error implements error.
func (e *LimitError) Error() string {
	return "jsonx: " + e.detail() + e.where()
}

// detail renders the bound that fired.
func (e *LimitError) detail() string {
	if e.Kind == KindBytes {
		return "document longer than " + strconv.Itoa(e.Limit) + " bytes"
	}
	return e.Kind.what() + " over " + strconv.Itoa(e.Limit)
}

// where renders the offset suffix, omitted when there is none.
func (e *LimitError) where() string {
	if e.Offset <= 0 {
		return ""
	}
	return " at byte " + strconv.Itoa(e.Offset)
}

// Unwrap returns ErrLimit for every LimitError, so a consumer that only cares
// about the class does not have to enumerate kinds.
func (*LimitError) Unwrap() error { return ErrLimit }

// ConfigError reports a negative bound, naming the field that is wrong. It
// wraps ErrInvalidLimits.
type ConfigError struct {
	// Field is the offending bound, as its type and field name, such as
	// "Limits.MaxDepth".
	Field string
	// Value is what the caller set it to.
	Value int
}

var _ error = (*ConfigError)(nil)

// Error implements error.
func (e *ConfigError) Error() string {
	return "jsonx: " + e.Field + " must not be negative, got " + strconv.Itoa(e.Value)
}

// Unwrap returns ErrInvalidLimits.
func (*ConfigError) Unwrap() error { return ErrInvalidLimits }

// orDefault returns n, def when n is zero, or a ConfigError when n is
// negative.
func orDefault(field string, n, def int) (int, error) {
	switch {
	case n < 0:
		return 0, &ConfigError{Field: field, Value: n}
	case n == 0:
		return def, nil
	default:
		return n, nil
	}
}

// Reason identifies which policy gate rejected a value. Consumers that
// wrap a *ParseError with their own message can switch on it.
type Reason string

// The rejection reasons a ParseError can carry, one per Policy gate.
const (
	// ReasonEmptyInput rejects zero-length input.
	ReasonEmptyInput Reason = "empty input"
	// ReasonNull rejects the JSON null literal.
	ReasonNull Reason = "json null"
	// ReasonEmptyString rejects `""`.
	ReasonEmptyString Reason = "empty string"
	// ReasonMalformedString rejects an invalid JSON string token.
	ReasonMalformedString Reason = "malformed string"
	// ReasonNonNumericString rejects string content that is not a
	// decimal number.
	ReasonNonNumericString Reason = "non-numeric string"
	// ReasonOtherShape rejects objects, arrays, booleans, and invalid
	// tokens.
	ReasonOtherShape Reason = "non-number JSON shape"
	// ReasonPaddedString rejects whitespace-padded numeric string
	// content.
	ReasonPaddedString Reason = "whitespace-padded string"
	// ReasonFloatForm rejects float-syntax literals.
	ReasonFloatForm Reason = "float form"
	// ReasonFractional rejects non-integral values.
	ReasonFractional Reason = "fractional value"
	// ReasonOutOfRange rejects values outside the policy's range,
	// including int64 overflows.
	ReasonOutOfRange Reason = "out of range"
)

// snippetCap bounds the raw-input excerpt embedded in a ParseError so an
// oversized upstream token cannot balloon error strings or logs.
const snippetCap = 40

// snippet returns a bounded excerpt of the offending value bytes.
func snippet(data []byte) string {
	data = bytes.Trim(data, jsonWhitespace)
	if len(data) <= snippetCap {
		return string(data)
	}
	return string(data[:snippetCap]) + "..."
}

// ParseError reports a value rejected by a Policy: which gate fired
// (Reason), the full syntactic Facts, and a bounded excerpt of the raw
// input for logs. Match it with errors.As.
type ParseError struct {
	// Snippet is a bounded excerpt of the offending value bytes.
	Snippet string
	// Reason names the policy gate that rejected the value.
	Reason Reason
	// Facts carries the full classification of the rejected value.
	Facts Facts
}

var _ error = (*ParseError)(nil)

// Error implements error with a stable, greppable shape:
// `jsonx: <reason>: "<snippet>"`.
func (e *ParseError) Error() string {
	return "jsonx: " + string(e.Reason) + ": " + strconv.Quote(e.Snippet)
}
