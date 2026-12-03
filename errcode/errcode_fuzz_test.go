package errcode_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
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
