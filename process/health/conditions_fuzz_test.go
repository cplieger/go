package health_test

import (
	"encoding/json"
	"testing"

	"github.com/cplieger/go/process/health"
)

// FuzzFacts_getterKinds reads one raw wire value through every getter: at
// most one of Number and Text answers, an instant is also a text, and each
// value a getter answers reads back the same through its setter.
func FuzzFacts_getterKinds(f *testing.F) {
	for _, seed := range []string{
		`943718400`, `-0.5`, `1e400`, `null`, `"text"`, `"2026-12-10T09:00:00Z"`,
		`"2026-12-10T09:00:00.5Z"`, `"2026-12-10T10:00:00+01:00"`, `{"a":1}`, `[1]`, `-`, `"\u00e9"`, ``,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		facts := health.Facts{"f": json.RawMessage(raw)}
		n, isNumber := facts.Number("f")
		s, isText := facts.Text("f")
		at, isInstant := facts.Instant("f")
		if isNumber && isText {
			t.Fatalf("%q reads as both a number and a text", raw)
		}
		if isInstant && !isText {
			t.Fatalf("%q reads as an instant but not as a text", raw)
		}
		var again health.Facts
		if isNumber {
			again.SetNumber("n", n)
			if got, ok := again.Number("n"); !ok || got != n {
				t.Fatalf("SetNumber(%v) reads back %v, %v", n, got, ok)
			}
		}
		if isText {
			again.SetText("s", health.Text(s))
			if got, ok := again.Text("s"); !ok || got != s {
				t.Fatalf("SetText(%q) reads back %q, %v", s, got, ok)
			}
		}
		if isInstant {
			again.SetInstant("at", at)
			want := at.UTC().Truncate(1e9)
			if got, ok := again.Instant("at"); !ok || !got.Equal(want) {
				t.Fatalf("SetInstant(%v) reads back %v, %v, want %v", at, got, ok, want)
			}
		}
	})
}
