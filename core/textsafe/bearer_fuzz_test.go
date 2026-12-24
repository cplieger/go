package textsafe_test

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/cplieger/go/core/textsafe"
)

var token68Pattern = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)

func FuzzIsToken68(f *testing.F) {
	for _, s := range []string{"", "=", "a", "a==", "=a", "a=b", "AZaz09-._~+/", "a b", "\u00e9", "a\xffb"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got, want := textsafe.IsToken68(s), token68Pattern.MatchString(s); got != want {
			t.Fatalf("IsToken68(%q) = %v, regexp oracle says %v", s, got, want)
		}
	})
}

func FuzzBearerCredential(f *testing.F) {
	for _, s := range []string{
		"", "Bearer", "Bearer ", "Bearer abc", "bearer abc", "BEARER a==", "Bearer  abc",
		"Bearer\tabc", "Bearer \tabc", "Bearer abc ", "Bearer a b", "Bearer =", "Basic abc",
		"Bearerabc", " Bearer abc", "B\u0435arer abc", "Bearer ab\u00e9",
	} {
		f.Add(s, "Bearer abc", false)
	}
	f.Add("Bearer abc", "Bearer abc", true)
	f.Fuzz(func(t *testing.T, line, second string, twoLines bool) {
		h := http.Header{}
		h.Add("Authorization", line)
		if twoLines {
			h.Add("Authorization", second)
		}
		got, ok := textsafe.BearerCredential(h)
		want, wantOK := bearerOracle(line)
		if twoLines {
			want, wantOK = "", false
		}
		if got != want || ok != wantOK {
			t.Fatalf("BearerCredential(%q) = %q, %v, oracle says %q, %v", h.Values("Authorization"), got, ok, want, wantOK)
		}
	})
}

// bearerOracle matches the scheme byte by byte in ASCII only, so a Unicode
// case fold that ever let a non-ASCII scheme through fails the fuzz.
func bearerOracle(line string) (string, bool) {
	const lower, upper = "bearer", "BEARER"
	if len(line) <= len(lower) || line[len(lower)] != ' ' {
		return "", false
	}
	for i := range len(lower) {
		if line[i] != lower[i] && line[i] != upper[i] {
			return "", false
		}
	}
	credential := line[len(lower):]
	for strings.HasPrefix(credential, " ") {
		credential = credential[1:]
	}
	if !token68Pattern.MatchString(credential) {
		return "", false
	}
	return credential, true
}
