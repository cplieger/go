package textsafe_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/core/textsafe"
)

func TestCheckFieldValue_refuses(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		want   error
		offset int
	}{
		{"a NUL byte", "ab\x00cd", textsafe.ErrFieldControl, 2},
		{"a CR", "ab\rcd", textsafe.ErrFieldControl, 2},
		{"an LF", "ab\ncd", textsafe.ErrFieldControl, 2},
		{"a unit separator", "ab\x1fcd", textsafe.ErrFieldControl, 2},
		{"DEL", "ab\x7fcd", textsafe.ErrFieldControl, 2},
		{"a leading space", " abcd", textsafe.ErrFieldEdgeSpace, 0},
		{"a leading tab", "\tabcd", textsafe.ErrFieldEdgeSpace, 0},
		{"a trailing space", "abcd ", textsafe.ErrFieldEdgeSpace, 4},
		{"a trailing tab", "abcd\t", textsafe.ErrFieldEdgeSpace, 4},
		{"a lone continuation byte", "ab\x80cd", textsafe.ErrFieldInvalidUTF8, 2},
		{"a truncated rune", "ab\xe2\x82", textsafe.ErrFieldInvalidUTF8, 2},
		{"a zero-width space", "ab\u200bcd", textsafe.ErrFieldInvisible, 2},
		{"a right-to-left override", "ab\u202ecd", textsafe.ErrFieldInvisible, 2},
		{"a byte order mark", "\ufeffabcd", textsafe.ErrFieldInvisible, 0},
		{"a soft hyphen", "ab\u00adcd", textsafe.ErrFieldInvisible, 2},
		{"a C1 control", "ab\u0085cd", textsafe.ErrFieldInvisible, 2},
		{"a line separator", "ab\u2028cd", textsafe.ErrFieldInvisible, 2},
		{"a paragraph separator", "ab\u2029cd", textsafe.ErrFieldInvisible, 2},
		{"the first of two faults", "a\x00b\u200b", textsafe.ErrFieldControl, 1},
		{"an invisible rune before a trailing space", "a\u200b ", textsafe.ErrFieldInvisible, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := textsafe.CheckFieldValue(tc.in)
			var fe *textsafe.FieldValueError
			if !errors.As(err, &fe) || !errors.Is(err, tc.want) {
				t.Fatalf("CheckFieldValue = %v, want a *FieldValueError matching %v", err, tc.want)
			}
			if fe.Offset != tc.offset {
				t.Errorf("Offset = %d, want %d", fe.Offset, tc.offset)
			}
		})
	}
}

func TestCheckFieldValue_admits(t *testing.T) {
	for name, v := range map[string]string{
		"empty":                 "",
		"a token":               "s3cr3t-token_value.v2",
		"base64 with padding":   "dXNlcjpwYXNz==",
		"an inner space":        "two words",
		"an inner tab":          "a\tb",
		"visible punctuation":   `!"#$%&'()*+,-./:;<=>?@[\]^_{|}~` + "`",
		"accented letters":      "café-crème",
		"a CJK value":           "字幕",
		"an emoji":              "key-🔑",
		"a single visible byte": "x",
	} {
		t.Run(name, func(t *testing.T) {
			if err := textsafe.CheckFieldValue(v); err != nil {
				t.Errorf("CheckFieldValue(%q) = %v, want nil", v, err)
			}
		})
	}
}

func TestCheckFieldValue_errorNamesNoValue(t *testing.T) {
	secret := "s3cr3t-token-value"
	err := textsafe.CheckFieldValue(secret + "\n")
	if err == nil {
		t.Fatal("a value with an LF passed")
	}
	if strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("error %q quotes the value", err)
	}
	if want := "at byte 18"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name %q", err, want)
	}
}

// Every value CheckFieldValue admits survives a real request's header round
// trip unchanged; net/http's own refusal of control bytes stays the oracle.
func TestCheckFieldValue_admittedValueRoundTrips(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Token")
	}))
	t.Cleanup(srv.Close)
	for _, v := range []string{"two words", "a\tb", "café-crème", "key-🔑"} {
		if err := textsafe.CheckFieldValue(v); err != nil {
			t.Fatalf("CheckFieldValue(%q) = %v", v, err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Token", v)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("sending %q: %v", v, err)
		}
		_ = resp.Body.Close()
		if got != v {
			t.Errorf("sent %q, the server read %q", v, got)
		}
	}
}

// The alphabet is written out from RFC 9110 section 5.6.2.
func TestIsToken(t *testing.T) {
	const tchar = "!#$%&'*+-.^_`|~0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	if textsafe.IsToken("") {
		t.Error("the empty string is a token")
	}
	for c := range 256 {
		s := "a" + string([]byte{byte(c)})
		if got, want := textsafe.IsToken(s), strings.IndexByte(tchar, byte(c)) >= 0; got != want {
			t.Errorf("IsToken(%q) = %v, want %v", s, got, want)
		}
	}
}
