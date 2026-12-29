package errcode_test

import (
	"regexp"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/cplieger/go/core/errcode"
)

// grammar is the oracle: one or more bytes drawn from a-z, 0-9 and _, written
// with regexp rather than a second copy of Code.Valid's loop, so a
// disagreement is a finding against one of the two implementations.
var grammar = regexp.MustCompile(`^[a-z0-9_]+$`)

func FuzzCode_Valid_matchesGrammar(f *testing.F) {
	for _, seed := range []string{
		"2fa_required", "a", "", "A", "2fa-required", " ",
		"héllo", "\x00", strings.Repeat("a", 300),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got, want := errcode.Code(s).Valid(), grammar.MatchString(s); got != want {
			t.Fatalf("Code(%q).Valid() = %t, want %t from %s", s, got, want, grammar)
		}
	})
}

// pathShape is the oracle's structure half: member segments, each with
// optional bracketed elements of any bytes but the three the grammar forbids.
// The byte length, UTF-8 and control checks run on each element in the test.
var pathShape = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\[[^\[\]/]+\])*(\.[A-Za-z][A-Za-z0-9_]*(\[[^\[\]/]+\])*)*$`)

var pathElement = regexp.MustCompile(`\[([^\[\]/]+)\]`)

func pathOracle(p string) bool {
	if !utf8.ValidString(p) || !pathShape.MatchString(p) {
		return false
	}
	for _, m := range pathElement.FindAllStringSubmatch(p, -1) {
		if len(m[1]) > 128 || strings.IndexFunc(m[1], unicode.IsControl) >= 0 {
			return false
		}
	}
	return true
}

func FuzzField_Valid_matchesPathGrammar(f *testing.F) {
	for _, seed := range []string{
		"name", "items[2].key", "custom[host.reenrol_required]", "grid[1][2]", "labels[café]",
		"", "[0]", "m[]", "m[a/b]", "m[a\nb]", "m[a\u0085b]", "m[a\xffb]", "a..b", "a.", "a[0]b",
		"m[" + strings.Repeat("k", 129) + "]", "Name", "2fa", "subscription.expirationTime", "AZ.Za", "@a", "a\\b", "{a", "a`b", "a^b", "a]b", "\u00e9t\u00e9", "q-key",
		"item2.a1_b2", "m[" + strings.Repeat("\u00e9", 64) + "]", "m[" + strings.Repeat("\u00e9", 65) + "]",
		"m[a b]", "m[a\x1fb]", "m[a\x7fb]", "m[a\u009fb]", "m[a\u00a0b]", "m[a[b]", "zz0.a9", "m[a~b]", "m[\ufffd]",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, p string) {
		got := errcode.Field{Path: p, Code: errcode.FieldMalformed}.Valid()
		if want := pathOracle(p); got != want {
			t.Fatalf("Field{Path: %q}.Valid() = %t, want %t from the grammar", p, got, want)
		}
	})
}
