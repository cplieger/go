package slogx

import (
	"errors"
	"slices"
	"strconv"
	"strings"
)

// ParseFormat maps a log-format string to a Format. It is case-insensitive,
// trims surrounding space, and accepts "text" and "json" — the same contract
// ParseLevel gives a log-level string.
//
// An empty string returns JSON with ok=true: an unset format is not an error.
// A non-empty unrecognized value returns JSON with ok=false, so the caller can
// warn (a config may hold an expanded secret in the wrong field, so warn
// field-name-only when that is a possibility). Parse the format BEFORE
// installing the handler (via Setup), then warn on ok==false afterward, so the
// warning is emitted through the configured handler.
func ParseFormat(raw string) (format Format, ok bool) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return JSON, true
	}
	if i := slices.Index(formats[:], raw); i >= 0 {
		return Format(i), true
	}
	return JSON, false
}

// formats are the words of the formats.
var formats = [...]string{JSON: "json", Text: "text"}

// String returns "text" or "json", and Format(n) for any other number.
func (f Format) String() string {
	if f >= 0 && int(f) < len(formats) {
		return formats[f]
	}
	return "Format(" + strconv.Itoa(int(f)) + ")"
}

// MarshalText returns the format's word, and refuses a number that is no format.
func (f Format) MarshalText() ([]byte, error) {
	if f < 0 || int(f) >= len(formats) {
		return nil, errors.New("slogx: no format " + strconv.Itoa(int(f)))
	}
	return []byte(formats[f]), nil
}

// UnmarshalText reads a word as [ParseFormat] does, and refuses an empty or
// unknown one. The error does not repeat it: a secret can stand in the wrong field.
func (f *Format) UnmarshalText(text []byte) error {
	format, ok := ParseFormat(string(text))
	if !ok || strings.TrimSpace(string(text)) == "" {
		return errors.New(`slogx: the log format is neither "text" nor "json"`)
	}
	*f = format
	return nil
}
