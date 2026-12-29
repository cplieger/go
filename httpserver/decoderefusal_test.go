package httpserver_test

import (
	"encoding"
	"encoding/hex"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/cplieger/go/core/jsonx"
	"github.com/cplieger/go/httpserver/v3"
)

// errOwnDecode is the error a destination's own decode method returns.
var errOwnDecode = errors.New("own decode refused")

type (
	// ownDecode refuses in its own UnmarshalJSON.
	ownDecode struct{}
	// ownText refuses in its own UnmarshalText.
	ownText struct{}
	// ownValue refuses with a value-typed error that holds request text.
	ownValue struct{}
	// valueCause is an error by value, which fmt's %#v walks field by field.
	valueCause struct{ text string }
	// named and small are destinations with a field to refuse a value into.
	named struct {
		Name string `json:"name"`
		N    int    `json:"n"`
	}
	small struct {
		N int8 `json:"n"`
	}
	// ownDocument is a text that holds a document of its own.
	ownDocument struct{}
	// ownJSONX calls jsonx.Unmarshal itself, so its refusal is jsonx's type.
	ownJSONX struct{}
	// stamped holds a type whose parse error quotes the value.
	stamped struct {
		At time.Time `json:"at"`
	}
)

// The literals write every field: deadset keeps a field reflection reads
// only where the program writes it
// (github.com/cplieger/deadset-go docs/encoding-reflection.md).
var (
	_ = named{Name: "", N: 0}
	_ = small{N: 0}
)

func (*ownDecode) UnmarshalJSON([]byte) error { return errOwnDecode }
func (*ownText) UnmarshalText([]byte) error   { return errOwnDecode }
func (*ownValue) UnmarshalJSON(b []byte) error {
	return valueCause{text: string(b)}
}
func (v valueCause) Error() string { return "refused " + v.text }
func (*ownDocument) UnmarshalText(b []byte) error {
	return jsonv2.Unmarshal(b, new(map[string]int))
}

func (*ownJSONX) UnmarshalJSON([]byte) error {
	return jsonx.Unmarshal([]byte(`{"a":1,"a":2}`), new(map[string]int), jsonx.Limits{})
}

var (
	_ json.Unmarshaler         = (*ownDecode)(nil)
	_ encoding.TextUnmarshaler = (*ownText)(nil)
	_ json.Unmarshaler         = (*ownValue)(nil)
	_ json.Unmarshaler         = (*ownJSONX)(nil)
	_ encoding.TextUnmarshaler = (*ownDocument)(nil)
)

func decodeInto(body string, v any) error {
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	return httpserver.DecodeJSONInto(httptest.NewRecorder(), req, v, httpserver.MaxJSONBody)
}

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
		{func() any { return new(payload) }, "invalid UTF-8 in a value", "{\"name\":\"a\xffb\"}", httpserver.DecodeInvalidText, 10},
		{func() any { return new(string) }, "invalid UTF-8 in a string starting at byte 0", "\"\xff\"", httpserver.DecodeInvalidText, 1},
		{func() any { return new(map[string]string) }, "a lone surrogate in a member name", ` {"a\udfffb":"v"}`, httpserver.DecodeInvalidText, 4},
		{func() any { return new(payload) }, "a member in another case", `{"name":"a","Name":"b"}`, httpserver.DecodeUnknownMember, 12},
		{func() any { return new(map[float64]string) }, "two spellings of one numeric map key", `{"1":"a","1.0":"b"}`, httpserver.DecodeRepeatedMember, 9},
		{func() any { return new(json.RawMessage) }, "a name repeated inside a part kept as it is", `{"a":1,"a":2}`, httpserver.DecodeRepeatedMember, 7},
		{func() any { return new(payload) }, "a member no field takes", `{"name":"a","intall":true}`, httpserver.DecodeUnknownMember, 12},
		{func() any { return new(payload) }, "data after the value", `{"name":"a"} junk`, httpserver.DecodeTrailingData, 13},
		{func() any { return new(any) }, "nesting deeper than 64", nestedArrays(65), httpserver.DecodeOverLimit, 64},
		{func() any { return new([]int) }, "more than 100,000 elements", zeroArray(100_001), httpserver.DecodeOverLimit, 200_001},
		{func() any { return new(payload) }, "a JSON kind its Go type refuses", `{"name":1}`, httpserver.DecodeValueRefused, 8},
		{func() any { return new(named) }, "a refused value after whitespace and multibyte text", `  {"name":"日本","n":"x"}`, httpserver.DecodeValueRefused, 23},
		{func() any { return new(small) }, "a number past its Go type's range", `{"n":300}`, httpserver.DecodeValueRefused, 5},
		{func() any { return new(small) }, "an array for a number", `  {"n":[1]}`, httpserver.DecodeValueRefused, 7},
		{func() any { return new(small) }, "an object for a number", `  {"n":{"k":1}}`, httpserver.DecodeValueRefused, 7},
		{func() any { return new(ownDecode) }, "a decode method's own error", ` {}`, httpserver.DecodeValueRefused, 1},
		{func() any { return new(ownText) }, "an UnmarshalText error", `"x"`, httpserver.DecodeValueRefused, 0},
		{func() any { return new(ownDocument) }, "an error that names a place in another document", `"{\"k\":"`, httpserver.DecodeValueRefused, -1},
		{func() any { return new(ownJSONX) }, "a decode method's own jsonx refusal", `{}`, httpserver.DecodeValueRefused, 0},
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
			if tc.want == httpserver.DecodeValueRefused {
				return
			}
			if inner := errors.Unwrap(err); inner != nil {
				t.Errorf("DecodeJSONInto = %v holds %v, want httpserver's error alone", err, inner)
			}
		})
	}
}

// A refused value keeps the method's own error inside, so an app still finds its
// own error type, while the text stays httpserver's.
func TestDecodeJSONInto_valueRefusedKeepsTheCause(t *testing.T) {
	t.Parallel()
	if inner := errors.Unwrap(decodeInto(`{"name":1}`, new(payload))); inner != nil {
		t.Errorf("a number into a string field holds %v, want no error of ours inside", inner)
	}
	if err := decodeInto(`{}`, new(ownDecode)); !errors.Is(err, errOwnDecode) {
		t.Errorf("own decode method: err = %v, want errors.Is errOwnDecode", err)
	}
	if own, ok := errors.AsType[*jsonx.Error](decodeInto(`{}`, new(ownJSONX))); !ok || own.Kind != jsonx.DuplicateName || own.Offset != 7 {
		t.Errorf("own jsonx decode: got %v, want the method's own *jsonx.Error for a repeated name at byte 7 inside", own)
	}
}

// A body that cannot be read is no refusal: its read error comes back as it is.
func TestDecodeJSONInto_returnsTheBodysReadError(t *testing.T) {
	t.Parallel()
	errRead := errors.New("read failed")
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.Body = io.NopCloser(iotest.ErrReader(errRead))
	err := httpserver.DecodeJSONInto(httptest.NewRecorder(), req, new(payload), httpserver.MaxJSONBody)
	if !errors.Is(err, errRead) || errors.Unwrap(err) != nil {
		t.Errorf("DecodeJSONInto = %v, want the read error itself", err)
	}
}

// holdsMarker reports s holding MARKER as sent or as %x and %X write it.
func holdsMarker(s string) bool {
	h := hex.EncodeToString([]byte("MARKER"))
	return strings.Contains(s, "MARKER") || strings.Contains(s, h) || strings.Contains(s, strings.ToUpper(h))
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
	if inner := errors.Unwrap(err); inner == nil || !strings.Contains(inner.Error(), "MARKER") {
		t.Fatalf("the inner parse error %v does not quote the value, so this test proves nothing", inner)
	}
	value := decodeInto(`"MARKER"`, new(ownValue))
	held, _ := errors.AsType[*httpserver.DecodeRefusalError](value)
	if inner := errors.Unwrap(value); held == nil || inner == nil || !strings.Contains(inner.Error(), "MARKER") {
		t.Fatalf("DecodeJSONInto = %v, want a refusal holding the method's MARKER error", value)
	}
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x", "%X", "%t"} {
		for _, v := range []any{err, value, *held, struct{ e httpserver.DecodeRefusalError }{*held}} {
			if text := fmt.Sprintf(format, v); holdsMarker(text) {
				t.Errorf("Sprintf(%q, %T) = %q, carries the refused value", format, v, text)
			}
		}
	}
	if text, want := err.Error(), "httpserver: request body holds a value its Go type refuses at byte 6"; text != want {
		t.Errorf("Error() = %q, want %q", text, want)
	}
}

func TestDecodeRefusalError_zeroIsNoRefusal(t *testing.T) {
	t.Parallel()
	var re httpserver.DecodeRefusalError
	if got, want := re.Error(), "httpserver: no decode refusal"; got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
	if got := re.Offset(); got != -1 {
		t.Errorf("Offset() = %d, want -1", got)
	}
	if re.Reason() != 0 || re.Unwrap() != nil {
		t.Errorf("Reason(), Unwrap() = %v, %v, want 0, nil", re.Reason(), re.Unwrap())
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
