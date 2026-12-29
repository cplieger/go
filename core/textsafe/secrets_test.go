package textsafe_test

import (
	"math"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/textsafe"
)

// TestSecretsLeaveTheText pins what a secret leaves behind together with the
// cleaning and the cap, one group per property.
func TestSecretsLeaveTheText(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		n       int
		marker  string
		secrets []string
		want    string
		wantCut bool
	}{
		// An occurrence in the sanitized form is redacted like one in s.
		{"CR split secret joined by sanitizing", "auth pass\rword ok", 100, "...", []string{"pass word"}, "auth [redacted] ok", false},
		{"invalid byte joined into a U+FFFD secret", "k=a\xffb;", 100, "...", []string{"a\ufffdb"}, "k=[redacted];", false},
		{"invalid-UTF-8 secret inside a rune redacts the whole rune", "a\xffb", 100, "...", []string{"\xef"}, "a[redacted]b", false},
		{"invalid-UTF-8 secret ending inside a rune redacts the whole rune", "a\xffb", 100, "...", []string{"\xbd"}, "a[redacted]b", false},
		{"unsafe rune inside a secret", "x to\x1bken y", 100, "...", []string{"to\x1bken"}, "x [redacted] y", false},
		{"stray continuation byte between ASCII keeps its neighbours", "A\x82B", 100, "...", []string{"\x82"}, "A[redacted]B", false},
		{"stray continuation byte at the start", "\x82B", 100, "...", []string{"\x82"}, "[redacted]B", false},
		{"stray continuation byte at the end", "A\x82", 100, "...", []string{"\x82"}, "A[redacted]", false},
		{"stray continuation byte after a valid rune keeps the rune", "é\x82", 100, "...", []string{"\x82"}, "é[redacted]", false},

		// Occurrences in s and in its sanitized form that overlap are one mark.
		{"raw prefix overlaps a CR-joined secret", "user=bob\rpw end", 100, "...", []string{"bob pw", "user=b"}, "[redacted] end", false},
		{"raw prefix inside a CR-joined secret", "auth pass\rword ok", 100, "...", []string{"pass word", "auth pas"}, "[redacted] ok", false},
		{"raw occurrence overlaps sanitized ones of the same secret", "a\ra a", 100, "...", []string{"a a"}, "[redacted]", false},

		// A cut leaves no part of a secret before the marker.
		{"cut through a redacted secret", "id SECRETVALUE tail text", 10, "...", []string{"SECRETVALUE"}, "id [red...", true},
		{"a secret that begins at the last byte", "0123456789SECRETVALUE", 11, "...", []string{"SECRETVALUE"}, "01234567...", true},
		{"a secret that the marker would complete", "alpha/rest", 8, "...", []string{"alpha..."}, "alpha/re", true},
		{"the reason behind a long secret", "k=" + strings.Repeat("0123456789", 6) + " is expired", 40, "...", []string{strings.Repeat("0123456789", 6)}, "k=[redacted] is expired", false},
		{"a secret behind the cut", "0123456789 SECRETVALUE", 8, "...", []string{"SECRETVALUE"}, "01234...", true},

		// Writers differ in what they escape, and each form counts.
		{"JSON escapes", `{"k":"a\"b\\c\u003cd"}`, 100, "...", []string{`a"b\c<d`}, `{"k":"[redacted]"}`, false},
		{"a URL's escapes", "https://h/?k=a%22b+c%2Fd%c3%a9&x=1", 100, "...", []string{"a\"b c/dé"}, "https://h/?k=[redacted]&x=1", false},
		{"only some characters escaped", `x a%22b\/c y`, 100, "...", []string{`a"b/c`}, "x [redacted] y", false},
		{"a rune of two escapes", `x \ud83d\uDE00k y`, 100, "...", []string{"😀k"}, "x [redacted] y", false},
		{"a backslash that stands for itself", `x a\b y`, 100, "...", []string{`a\b`}, "x [redacted] y", false},
		{"a text cleaned before", "x -----BEGIN KEY----- y", 100, "...", []string{"-----BEGIN\nKEY-----"}, "x [redacted] y", false},
		{"a text cleaned and then escaped", "x?k=alpha%20beta y", 100, "...", []string{"alpha\nbeta"}, "x?k=[redacted] y", false},
		{"a text cleaned and then written as a query", "x?k=alpha+beta y", 100, "...", []string{"alpha\nbeta"}, "x?k=[redacted] y", false},
		{"an invalid byte that became an escape", `x a\ufffdb y`, 100, "...", []string{"a\xffb"}, "x [redacted] y", false},
		{"an escaped secret that ends inside a rune", "x tok%C3%A9 y", 100, "...", []string{"tok\xc3"}, "x [redacted]%A9 y", false},
		{"no secret, but its escapes", `x a%22 y`, 100, "...", []string{`a"b`}, `x a%22 y`, false},

		// What the mark and its neighbours spell goes as well, and the mark is none of them.
		{"the mark's end and a neighbour", "x KEYz y", 100, "...", []string{"KEY", "]z"}, "x [redacted] y", false},
		{"a neighbour and the mark's beginning", "x aKEY y", 100, "...", []string{"KEY", "a[red"}, "x [redacted] y", false},
		{"a word of the mark", "x redacted y", 100, "...", []string{"redacted"}, "x *** y", false},
		{"both marks", "x e* y", 100, "...", []string{"e", "*"}, "x  y", false},
		{"what the removal joins", "<aXb>", 100, "...", []string{"X", "e", "*", "ab"}, "<>", false},

		// Secrets are deduplicated, empty ones dropped, overlaps redacted whole.
		{"empty secret dropped", "abc", 100, "...", []string{""}, "abc", false},
		{"duplicate secrets", "a key b key", 100, "...", []string{"key", "key"}, "a [redacted] b [redacted]", false},
		{"shorter secret listed first", "x apikey123 y", 100, "...", []string{"key", "apikey123"}, "x [redacted] y", false},
		{"longer secret listed first", "x apikey123 y", 100, "...", []string{"apikey123", "key"}, "x [redacted] y", false},
		{"overlapping secrets", "<abcdef>", 100, "...", []string{"abcd", "cdef"}, "<[redacted]>", false},
		{"overlapping occurrences of one secret", "<aaaa>", 100, "...", []string{"aaa"}, "<[redacted]>", false},
		{"adjacent occurrences", "keykey", 100, "...", []string{"key"}, "[redacted]", false},
		{"adjacent different secrets", "<key1key2>", 100, "...", []string{"key2", "key1"}, "<[redacted]>", false},
		{"no secrets", "a\x1bb", 100, "...", nil, "a b", false},

		// One line, at most n bytes, the marker inside n, cut only when cut.
		{"within cap", "a\nb", 10, "...", nil, "a b", false},
		{"exactly at cap", "hello", 5, "...", nil, "hello", false},
		{"marker inside the cap", "hello world", 8, "...", nil, "hello...", true},
		{"cap below marker width drops the marker", "hello world", 2, "...", nil, "he", true},
		{"empty marker caps silently", "hello world", 5, "", nil, "hello", true},
		{"zero cap", "abc", 0, "...", nil, "", true},
		{"negative cap", "abc", -3, "...", nil, "", true},
		{"most negative cap", "secret text", math.MinInt, "...", []string{"secret"}, "", true},
		{"empty input with negative cap", "", -1, "...", []string{"k"}, "", false},
		{"cap measures the redacted form", "k=ab", 6, "...", []string{"ab"}, "k=[...", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, cut := textsafe.SanitizeSingleLineCapped(tt.in, tt.n, textsafe.Marker(tt.marker), tt.secrets...)
			if got != tt.want || cut != tt.wantCut {
				t.Errorf("SanitizeSingleLineCapped(%q, %d, %q, %q) = (%q, %v), want (%q, %v)",
					tt.in, tt.n, tt.marker, tt.secrets, got, cut, tt.want, tt.wantCut)
			}
		})
	}
}

func TestCapBytesWithSecrets(t *testing.T) {
	long := strings.Repeat("x", 1<<20)
	tests := map[string]struct {
		in         string
		n          int
		head, tail string
	}{
		"nothing is kept":               {in: "KEY", n: 0},
		"a negative cap":                {in: "KEY", n: -1},
		"the whole text":                {in: "aKEYb", n: 20, head: "a[redacted]b", tail: "a[redacted]b"},
		"a key across the cut":          {in: "aaKEYbb", n: 3, head: "aa[", tail: "]bb"},
		"a key behind the cut":          {in: "aaaaKEYbbbb", n: 4, head: "aaaa", tail: "bbbb"},
		"a long text behind it":         {in: "aaKEY" + long + "KEYbb", n: 3, head: "aa[", tail: "]bb"},
		"an escaped key":                {in: "aa%4b%45%59bb", n: 3, head: "aa[", tail: "]bb"},
		"a rune across the edge":        {in: "éKEYé", n: 1},
		"what stands beside a long key": {in: "ab%4b%45%59cd", n: 14, head: "ab[redacted]cd", tail: "ab[redacted]cd"},
		"no limit":                      {in: "aKEYb", n: math.MaxInt, head: "a[redacted]b", tail: "a[redacted]b"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := textsafe.CapBytes(tt.in, tt.n, "KEY"); got != tt.head {
				t.Errorf("CapBytes = %q, want %q", got, tt.head)
			}
			if got := textsafe.CapBytesTail(tt.in, tt.n, "KEY"); got != tt.tail {
				t.Errorf("CapBytesTail = %q, want %q", got, tt.tail)
			}
		})
	}
}

// A cap bounds the work: what lies far behind it is never read.
func TestCappedWithSecrets_readsNoFurtherThanItMust(t *testing.T) {
	long := strings.Repeat("x%", 16<<20)
	for name, call := range map[string]func(){
		"CapBytes":        func() { textsafe.CapBytes(long, 10, "KEY") },
		"CapBytesTail":    func() { textsafe.CapBytesTail(long, 10, "KEY") },
		"SanitizeBounded": func() { textsafe.SanitizeBounded(long, 10, "KEY") },
	} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			call()
			runtime.ReadMemStats(&after)
			if got := after.TotalAlloc - before.TotalAlloc; got > 1<<20 {
				t.Errorf("%d bytes allocated for a cap of 10", got)
			}
		})
	}
}

func TestUntrustedSingleLine_secrets(t *testing.T) {
	if got, want := textsafe.NewUntrusted("auth\nKEY").SingleLine("KEY"), "auth [redacted]"; got != want {
		t.Errorf("SingleLine = %q, want %q", got, want)
	}
}

// TestSecretsOfTheCallerStay pins that the caller's slice
// is neither reordered nor compacted.
func TestSecretsOfTheCallerStay(t *testing.T) {
	secrets := []string{"b", "a", "", "b"}
	want := slices.Clone(secrets)
	textsafe.SanitizeSingleLineCapped("a b", 100, "...", secrets...)
	if !slices.Equal(secrets, want) {
		t.Errorf("secrets = %q after the call, want %q", secrets, want)
	}
}
