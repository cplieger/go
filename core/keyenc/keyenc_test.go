package keyenc

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// keys.json was made by the first version and is what the page's code is
// tested with.
func TestConformance(t *testing.T) {
	text, err := os.ReadFile("conformance/keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Cases []struct {
			Name  string
			Parts []string
			Key   string
		}
	}
	if err := json.Unmarshal(text, &f); err != nil || len(f.Cases) < 10 {
		t.Fatalf("%d cases, %v", len(f.Cases), err)
	}
	for _, c := range f.Cases {
		if got := Join(c.Parts...); got != c.Key {
			t.Errorf("%s: %.80q, want %.80q", c.Name, got, c.Key)
		}
	}
}

func TestSplit(t *testing.T) {
	for _, parts := range [][]string{{"a"}, {"a:b", "c"}, {"a", "b:c"}, {"", ""}, {`\`, `\:`, ""}, {"\xff", "é"}, {Join("a", "b"), "c"}} {
		if got, err := Split(Join(parts...)); err != nil || !slices.Equal(got, parts) {
			t.Errorf("Split(Join(%q)) = %q, %v", parts, got, err)
		}
	}
	for _, bad := range []string{`a\`, `a\b`, Join(""), Join(strings.Repeat("a", Max+1)), "sha256:x"} {
		if got, err := Split(bad); !errors.Is(err, ErrSplit) {
			t.Errorf("Split(%.20q) = %q, %v; want ErrSplit", bad, got, err)
		}
	}
	if got, err := Split(""); got != nil || err != nil || Join() != "" {
		t.Errorf("no parts: %q, %v", got, err)
	}
}

// Two lists with one key are one list.
func FuzzJoin(f *testing.F) {
	f.Add("a:b", "c", "a", "b:c")
	f.Add("", "", "", "")
	f.Fuzz(func(t *testing.T, a, b, c, d string) {
		if (Join(a, b) == Join(c, d)) != (a == c && b == d) || Join(a, b) == Join(a+b) || Join(a, b) == Join(a) {
			t.Errorf("%q and %q, %q and %q", a, b, c, d)
		}
		if got, err := Split(Join(a, b)); err == nil && !slices.Equal(got, []string{a, b}) {
			t.Errorf("Split(Join(%q, %q)) = %q", a, b, got)
		}
	})
}
