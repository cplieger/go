package httpwire

import (
	"net/http"
	"reflect"
	"testing"
)

// Every pattern accepted here reads alike under RE2 and ECMA-262's u flag.
// Of the refused ones, most are an error in one of the two or mean another
// set of texts there (ECMA-262 section 22.2.1, RE2's syntax page), and the
// others do not match a whole value or have an anchor inside.
func TestSharedPattern(t *testing.T) {
	for _, p := range []string{
		`^$`, `^[a-z0-9]{1,32}$`, `^(?:a|b)+$`, `^(a|b)?c$`, `^\$[^\]]+$`, `^a\.b\/c$`, `^[a\-z]{2}$`, `^x{3,}$`, `^[A-Za-z0-9_-]{22}$`,
		PatternHeader, `^[!#$%&'*+.^_|~0-9A-Za-z-]+$`, `^\x41$`, `^a{0}b{10,}$`,
	} {
		if why := sharedPattern(p); why != "" {
			t.Errorf("%s %s, want it accepted", p, why)
		}
	}
	for _, p := range []string{
		"", "^", "a", "^a", "a$", `^a|b$`, `^\d+$`, `^\w$`, `^\Aa$`, `^[[:alpha:]]$`, `^[]a]$`, `^[^]a]$`, `^(?i:a)$`, `^(?P<n>a)$`,
		`^a{$`, `^a{,3}$`, `^a}$`, `^a]$`, `^a^b$`, `^a$b$`, `^*$`, `^a\$`, `^a\-b$`, `^(a$`, `^a++$`, "^\u00e9$", "^a\n$", `^\x4$`, `^a{01}$`, `^a{1,02}$`,
	} {
		if sharedPattern(p) == "" {
			t.Errorf("%q is accepted", p)
		}
	}
}

// A row's fingerprint moves once the guard reads a header there, sent or
// not, so a record kept before the declaration, which may be another
// identity's, answers no request. TestTheFingerprintOfAQuery pins the bytes
// of a row the guard reads none on.
func TestTheFingerprintOfARowWithAGuardHeader(t *testing.T) {
	d := &decoded{sent: sent{path: []string{"one"}}, jsonBody: []byte(`{}`)}
	seen := map[[32]byte]string{}
	for name, sent := range map[string]map[string][]string{
		"no guard header is read": nil, "one is read and not sent": {"X-Acting": nil}, "two are read and not sent": {"X-Acting": nil, "X-Self": nil},
		"an empty one": {"X-Acting": {""}}, "one": {"X-Acting": {"bot"}}, "one under another key": {"X-Acting": nil, "x-acting": {"bot"}},
	} {
		sum := fingerprint("jobs.retry", APIVersion{Major: 1}, d, sent)
		if other, dup := seen[sum]; dup {
			t.Errorf("%q has the fingerprint of %q", name, other)
		}
		seen[sum] = name
	}
}

func TestSentGuardHeaders(t *testing.T) {
	const lower = "x-acting"
	h := http.Header{lower: {"bot"}, "X-Other": {"1"}}
	if got := sentGuardHeaders(h, nil); got != nil {
		t.Errorf("a row the guard reads no header on has the guard part %v", got)
	}
	want := map[string][]string{"X-Acting": nil, lower: {"bot"}, "X-Self": nil}
	if got := sentGuardHeaders(h, []string{"X-Acting", "X-Self"}); !reflect.DeepEqual(got, want) {
		t.Errorf("the guard part is %v, want %v", got, want)
	}
}
