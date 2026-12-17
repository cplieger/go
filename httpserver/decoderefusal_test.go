package httpserver_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/jsonx/v2"
)

// errOwnDecode is the error a destination's own decode method returns.
var errOwnDecode = errors.New("own decode refused")

type (
	// ownDecode refuses in its own UnmarshalJSON.
	ownDecode struct{}
	// ownJSONX calls jsonx.Unmarshal itself, so its refusal is jsonx's type.
	ownJSONX struct{}
	// stamped holds a type whose parse error quotes the value.
	stamped struct {
		At time.Time `json:"at"`
	}
)

func (*ownDecode) UnmarshalJSON([]byte) error { return errOwnDecode }
func (*ownJSONX) UnmarshalJSON([]byte) error {
	return jsonx.Unmarshal([]byte(`{"a":1,"a":2}`), new(map[string]int), jsonx.Limits{})
}

var (
	_ json.Unmarshaler = (*ownDecode)(nil)
	_ json.Unmarshaler = (*ownJSONX)(nil)
)

// decodeInto runs DecodeJSONInto on body into v.
func decodeInto(body string, v any) error {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	return httpserver.DecodeJSONInto(httptest.NewRecorder(), req, v, httpserver.MaxJSONBody)
}

// jsonxOffset is where jsonx.Unmarshal places its own refusal of body into a
// T, the offset httpserver passes on for the classes jsonx positions.
func jsonxOffset[T any](t *testing.T, body string) int {
	t.Helper()
	err := jsonx.Unmarshal([]byte(body), new(T), jsonx.Limits{MaxBytes: len(body), RefuseUnknownFields: true})
	if le, ok := errors.AsType[*jsonx.LimitError](err); ok {
		return le.Offset
	}
	if oe, ok := errors.AsType[*jsonx.OffsetError](err); ok {
		return oe.Offset
	}
	t.Fatalf("jsonx.Unmarshal(%q) = %v, want a positioned refusal", body, err)
	return 0
}

// TestDecodeJSONInto_namesEveryRefusal pins one body for every refusal class
// jsonx/v2's Unmarshal can return under DecodeJSONInto's limits: each is a
// *DecodeRefusalError with its reason and its byte offset in the body as sent,
// and no jsonx value or type matches it.
func TestDecodeJSONInto_namesEveryRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		dst    func() any
		name   string
		body   string
		want   httpserver.DecodeRefusalReason
		offset int
	}{
		{func() any { return new(payload) }, "a body cut short", `{"name":"a"`, httpserver.DecodeMalformed, 11},
		{func() any { return new(payload) }, "invalid UTF-8 in a value", "{\"name\":\"a\xffb\"}", httpserver.DecodeInvalidText, 8},
		{func() any { return new(map[string]string) }, "a lone surrogate in a member name", ` {"a\udfffb":"v"}`, httpserver.DecodeInvalidText, 2},
		{func() any { return new(payload) }, "a member repeated in another case", `{"name":"a","Name":"b"}`, httpserver.DecodeRepeatedMember, 12},
		{func() any { return new(payload) }, "a member no field takes", `{"name":"a","intall":true}`, httpserver.DecodeUnknownMember, 12},
		{func() any { return new(payload) }, "data after the value", `{"name":"a"} junk`, httpserver.DecodeTrailingData, 13},
		{func() any { return new(any) }, "nesting deeper than 64", nestedArrays(65), httpserver.DecodeOverLimit, jsonxOffset[any](t, nestedArrays(65))},
		{func() any { return new([]int) }, "more than 100,000 elements", zeroArray(100_001), httpserver.DecodeOverLimit, jsonxOffset[[]int](t, zeroArray(100_001))},
		{func() any { return new(payload) }, "a JSON kind its Go type refuses", `{"name":1}`, httpserver.DecodeValueRefused, 9},
		{func() any { return new(ownDecode) }, "a decode method's own error", `{}`, httpserver.DecodeValueRefused, -1},
		{func() any { return new(ownJSONX) }, "a decode method's own jsonx refusal", `{}`, httpserver.DecodeValueRefused, -1},
		{func() any { return payload{} }, "a destination that is not a pointer", `{}`, httpserver.DecodeNoDestination, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := decodeInto(tc.body, tc.dst())
			re, ok := errors.AsType[*httpserver.DecodeRefusalError](err)
			if !ok {
				t.Fatalf("DecodeJSONInto = %v (%T), want a *httpserver.DecodeRefusalError", err, err)
			}
			if re.Reason() != tc.want || re.Offset() != tc.offset {
				t.Errorf("Reason(), Offset() = %v, %d; want %v, %d", re.Reason(), re.Offset(), tc.want, tc.offset)
			}
			if _, ok := errors.AsType[*jsonx.ValueError](err); ok {
				t.Errorf("DecodeJSONInto = %v matches *jsonx.ValueError, want httpserver's error alone", err)
			}
			if tc.want == httpserver.DecodeValueRefused {
				return
			}
			for _, v := range []error{jsonx.ErrMalformed, jsonx.ErrInvalidUTF8, jsonx.ErrDuplicateKey, jsonx.ErrUnknownField, jsonx.ErrTrailingData, jsonx.ErrLimit, jsonx.ErrNoDestination} {
				if errors.Is(err, v) {
					t.Errorf("DecodeJSONInto = %v matches %v, want no jsonx value", err, v)
				}
			}
		})
	}
}

// A refused value keeps the decoder's or the method's own error inside, so
// an app still finds its own error type, while the text stays httpserver's.
func TestDecodeJSONInto_valueRefusedKeepsTheCause(t *testing.T) {
	t.Parallel()
	if err := decodeInto(`{"name":1}`, new(payload)); !isTypeError(err) {
		t.Errorf("number into a string field: err = %v, want a *json.UnmarshalTypeError inside", err)
	}
	if err := decodeInto(`{}`, new(ownDecode)); !errors.Is(err, errOwnDecode) {
		t.Errorf("own decode method: err = %v, want errors.Is errOwnDecode", err)
	}
	if err := decodeInto(`{}`, new(ownJSONX)); !errors.Is(err, jsonx.ErrDuplicateKey) {
		t.Errorf("own jsonx decode: err = %v, want the method's own jsonx.ErrDuplicateKey inside", err)
	}
}

func isTypeError(err error) bool {
	_, ok := errors.AsType[*json.UnmarshalTypeError](err)
	return ok
}

// The error's text is httpserver's fixed text and the offset, so a value
// the type refuses, which its own error can quote, never reaches a log line.
func TestDecodeJSONInto_refusalTextHoldsNoBodyByte(t *testing.T) {
	t.Parallel()
	err := decodeInto(`{"at":"MARKER"}`, new(stamped))
	re, ok := errors.AsType[*httpserver.DecodeRefusalError](err)
	if !ok || re.Reason() != httpserver.DecodeValueRefused {
		t.Fatalf("DecodeJSONInto = %v, want a value_refused *httpserver.DecodeRefusalError", err)
	}
	if !strings.Contains(errors.Unwrap(err).Error(), "MARKER") {
		t.Fatalf("the inner parse error %q does not quote the value, so this test proves nothing", errors.Unwrap(err))
	}
	for _, format := range []string{"%s", "%v", "%+v", "%#v"} {
		if text := fmt.Sprintf(format, err); strings.Contains(text, "MARKER") {
			t.Errorf("Sprintf(%q, err) = %q, carries the refused value", format, text)
		}
	}
	if text := err.Error(); strings.Contains(text, "byte") {
		t.Errorf("Error() = %q names a byte, want none for a method's own refusal", text)
	}
	if text, want := decodeInto(`{"name":1}`, new(payload)).Error(), " at byte 9"; !strings.HasSuffix(text, want) {
		t.Errorf("Error() = %q, want it to end %q", text, want)
	}
}

func TestDecodeRefusalReason_String(t *testing.T) {
	t.Parallel()
	for r, want := range map[httpserver.DecodeRefusalReason]string{
		httpserver.DecodeMalformed:        "malformed",
		httpserver.DecodeInvalidText:      "invalid_text",
		httpserver.DecodeRepeatedMember:   "repeated_member",
		httpserver.DecodeUnknownMember:    "unknown_member",
		httpserver.DecodeTrailingData:     "trailing_data",
		httpserver.DecodeOverLimit:        "over_limit",
		httpserver.DecodeValueRefused:     "value_refused",
		httpserver.DecodeNoDestination:    "no_destination",
		httpserver.DecodeRefusalReason(0): "DecodeRefusalReason(0)",
		httpserver.DecodeRefusalReason(9): "DecodeRefusalReason(9)",
	} {
		if got := r.String(); got != want {
			t.Errorf("DecodeRefusalReason(%d).String() = %q, want %q", int(r), got, want)
		}
	}
}

// reasonOf is err's DecodeRefusalReason, or 0 for any other error.
func reasonOf(err error) httpserver.DecodeRefusalReason {
	if re, ok := errors.AsType[*httpserver.DecodeRefusalError](err); ok {
		return re.Reason()
	}
	return 0
}
