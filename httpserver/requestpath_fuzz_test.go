package httpserver_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

// FuzzCanonicalRequestPath_idempotentAndExactVerdict fuzzes arbitrary bytes and
// holds five invariants: CanonicalRequestPath(clean) is (clean, true), so a
// redirect to clean is never refused itself; canonical is exactly p == clean;
// clean is rooted; clean has no "//", "." or ".." element, which an
// input-returning cleaner would fail; and len(clean) <= len(p)+1.
func FuzzCanonicalRequestPath_idempotentAndExactVerdict(f *testing.F) {
	seeds := []string{
		"", "/", "//", "///", "/beat", "/beat/", "/beat/api", "/beat/api/",
		"/beat//", "/beat//api", "//beat/api", "/beat/./api",
		"/beat/api/../ghost", "/beat/..", "/beat/../", "/../beat",
		"/.", "/./", "/..", "/a/b/../../..", "beat/api", ".", "..",
		"/beat/%2e%2e/ghost", "/beat/%2F/api", "/beat/{id}",
		"/api/sessions//title", "/api/sessions/..", "/dump/.",
		"/beat/\x00", "/beat/ ", "/beat/\n", "/beat/\\..", "/beat/é",
		"\x80\x81", "/beat/api?x=1", "/beat/api#frag", strings.Repeat("/a", 512),
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		clean, canonical := httpserver.CanonicalRequestPath(p)

		// Invariant 3: rooted, non-empty.
		if clean == "" || clean[0] != '/' {
			t.Fatalf("CanonicalRequestPath(%q) clean = %q, want a non-empty rooted path", p, clean)
		}

		// Invariant 2: the verdict is exactly the equality.
		if canonical != (p == clean) {
			t.Fatalf("CanonicalRequestPath(%q) canonical = %v but clean = %q (equal: %v)",
				p, canonical, clean, p == clean)
		}

		// Invariant 4: the output is structurally canonical.
		if strings.Contains(clean, "//") {
			t.Fatalf("CanonicalRequestPath(%q) clean = %q contains a repeated slash", p, clean)
		}
		for elem := range strings.SplitSeq(clean, "/") {
			if elem == "." || elem == ".." {
				t.Fatalf("CanonicalRequestPath(%q) clean = %q retains a %q element", p, clean, elem)
			}
		}

		// Invariant 5: rooting costs at most one byte, cleaning only removes.
		if len(clean) > len(p)+1 {
			t.Fatalf("CanonicalRequestPath(%q) clean = %q grew the input (%d > %d)",
				p, clean, len(clean), len(p)+1)
		}

		// Invariant 1: idempotence — the returned path is itself canonical.
		again, againCanonical := httpserver.CanonicalRequestPath(clean)
		if again != clean || !againCanonical {
			t.Fatalf("CanonicalRequestPath(%q) = (%q, %v), want (%q, true): cleaning is not idempotent for input %q",
				clean, again, againCanonical, clean, p)
		}
	})
}
