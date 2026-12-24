package textsafe_test

import (
	"net/http"
	"testing"

	"github.com/cplieger/go/core/textsafe"
)

func TestBearerCredential(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
		want  string
		ok    bool
	}{
		{"no Authorization line", nil, "", false},
		{"empty line list", []string{}, "", false},
		{"one bearer line", []string{"Bearer abc"}, "abc", true},
		{"lower-case scheme", []string{"bearer abc"}, "abc", true},
		{"upper-case scheme", []string{"BEARER abc"}, "abc", true},
		{"mixed-case scheme", []string{"bEaReR abc"}, "abc", true},
		{"every token68 character", []string{"Bearer AZaz09-._~+/=="}, "AZaz09-._~+/==", true},

		// RFC 9110 section 5.3: Authorization is not a list field, so a repeated line is refused.
		{"two identical lines", []string{"Bearer abc", "Bearer abc"}, "", false},
		{"two different lines", []string{"Bearer abc", "Bearer def"}, "", false},
		{"bearer line beside an empty line", []string{"Bearer abc", ""}, "", false},
		{"bearer line beside a basic line", []string{"Basic dXNlcjpwYXNz", "Bearer abc"}, "", false},

		// The separator is 1*SP: several spaces present the credential, a tab never does.
		{"two spaces", []string{"Bearer  abc"}, "abc", true},
		{"many spaces", []string{"Bearer     abc"}, "abc", true},
		{"tab after the scheme", []string{"Bearer\tabc"}, "", false},
		{"space then tab", []string{"Bearer \tabc"}, "", false},
		{"tab then space", []string{"Bearer\t abc"}, "", false},
		{"no separator", []string{"Bearerabc"}, "", false},

		// An empty credential, or anything after it, is refused.
		{"empty line", []string{""}, "", false},
		{"scheme alone", []string{"Bearer"}, "", false},
		{"scheme and one space", []string{"Bearer "}, "", false},
		{"scheme and only spaces", []string{"Bearer    "}, "", false},
		{"padding alone", []string{"Bearer ="}, "", false},
		{"trailing space", []string{"Bearer abc "}, "", false},
		{"trailing tab", []string{"Bearer abc\t"}, "", false},
		{"two credentials", []string{"Bearer abc def"}, "", false},
		{"auth-param form", []string{"Bearer realm=\"x\""}, "", false},
		{"padding before body", []string{"Bearer =abc"}, "", false},
		{"body after padding", []string{"Bearer ab=c"}, "", false},
		{"non-ASCII credential", []string{"Bearer ab\u00e9"}, "", false},
		{"CRLF in credential", []string{"Bearer ab\r\nc"}, "", false},

		// Only the Bearer scheme is accepted, matched whole.
		{"basic scheme", []string{"Basic dXNlcjpwYXNz"}, "", false},
		{"leading space", []string{" Bearer abc"}, "", false},
		{"scheme prefix", []string{"Bear abc"}, "", false},
		{"scheme with suffix", []string{"Bearers abc"}, "", false},
		{"non-ASCII lookalike scheme", []string{"B\u0435arer abc"}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := http.Header{}
			if tt.lines != nil {
				h["Authorization"] = tt.lines
			}
			got, ok := textsafe.BearerCredential(h)
			if got != tt.want || ok != tt.ok {
				t.Errorf("BearerCredential(%q) = %q, %v, want %q, %v", tt.lines, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestBearerCredentialCanonicalKey(t *testing.T) {
	h := http.Header{}
	h.Add("authorization", "Bearer abc")
	if got, ok := textsafe.BearerCredential(h); got != "abc" || !ok {
		t.Errorf("BearerCredential after Add(%q) = %q, %v, want %q, true", "authorization", got, ok, "abc")
	}
}

func TestIsToken68(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{"empty", "", false},
		{"padding alone", "=", false},
		{"double padding alone", "==", false},
		{"lower-case letter", "a", true},
		{"upper-case letter", "Z", true},
		{"digit zero", "0", true},
		{"digit nine", "9", true},
		{"hyphen", "-", true},
		{"dot", ".", true},
		{"underscore", "_", true},
		{"tilde", "~", true},
		{"plus", "+", true},
		{"slash", "/", true},
		{"one padding", "a=", true},
		{"several padding", "a===", true},
		{"whole alphabet", "AZaz09-._~+/", true},
		{"JWT shape", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2ln", true},
		{"padding before body", "=a", false},
		{"body after padding", "a=b", false},
		{"inner space", "a b", false},
		{"inner tab", "a\tb", false},
		{"leading space", " a", false},
		{"trailing space", "a ", false},
		{"comma", "a,b", false},
		{"quote", "a\"b", false},
		{"colon", "a:b", false},
		{"NUL", "a\x00b", false},
		{"DEL", "a\x7fb", false},
		{"non-ASCII letter", "\u00e9", false},
		{"invalid UTF-8", "a\xffb", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := textsafe.IsToken68(tt.in); got != tt.want {
				t.Errorf("IsToken68(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

// TestIsToken68EveryByte pins the alphabet against each single byte, with and
// without trailing padding.
func TestIsToken68EveryByte(t *testing.T) {
	for c := range 256 {
		b := byte(c)
		want := 'A' <= b && b <= 'Z' || 'a' <= b && b <= 'z' || '0' <= b && b <= '9' ||
			b == '-' || b == '.' || b == '_' || b == '~' || b == '+' || b == '/'
		s := string([]byte{b})
		if got := textsafe.IsToken68(s); got != want {
			t.Errorf("IsToken68(%q) = %v, want %v", s, got, want)
		}
		if got := textsafe.IsToken68(s + "=="); got != want {
			t.Errorf("IsToken68(%q) = %v, want %v", s+"==", got, want)
		}
	}
}
