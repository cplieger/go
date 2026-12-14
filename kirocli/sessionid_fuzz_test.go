package kirocli_test

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/cplieger/go/kirocli"
)

// grammar is the oracle, written as a regexp rather than a second copy of the gate's loop, so a disagreement is a
// finding against one of the two.
var grammar = regexp.MustCompile(`^sess_[A-Za-z0-9_-]+$`)

func FuzzParseSessionID(f *testing.F) {
	for _, seed := range []string{
		"sess_abc", "sess_", "", "sess_../..", "sess_a/b", `sess_a\b`, "sess_é", "sess_\xff", "sess_\x00",
		"sess_b59b9882-2f77-43ce-b0bd-593fd6e50309", "sess_" + strings.Repeat("a", 250), "sess_" + strings.Repeat("a", 251),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		id, err := kirocli.ParseSessionID(s)
		want := grammar.MatchString(s) && len(s) <= 255
		if got := err == nil; got != want {
			t.Fatalf("ParseSessionID(%q) admitted = %t, want %t", s, got, want)
		}
		if err != nil {
			return
		}
		if id.String() != s {
			t.Fatalf("String() = %q, want %q", id, s)
		}
		dir, err := kirocli.SessionDir(filepath.Join("store", "bucket"), id)
		if err != nil || filepath.Dir(dir) != filepath.Join("store", "bucket") || filepath.Base(dir) != s {
			t.Fatalf("SessionDir(store/bucket, %q) = %q, %v; want one element below the bucket", s, dir, err)
		}
	})
}
