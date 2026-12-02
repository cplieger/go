package httpfield

import (
	"net/http"
	"slices"
	"testing"
)

func TestList(t *testing.T) {
	cases := []struct {
		name   string
		lines  []string
		syntax Syntax
		want   []string
	}{
		{"no field", nil, Tokens, nil},
		{"empty elements and OWS dropped", []string{" a ,, \tb\t, "}, Tokens, []string{"a", "b"}},
		{"field lines joined in order", []string{"a, b", "c"}, Tokens, []string{"a", "b", "c"}},
		{"an empty line between lines", []string{"a", "", "b"}, Tokens, []string{"a", "b"}},
		{"a token list splits at a comma inside quotes", []string{`"a,b", c`}, Tokens, []string{`"a`, `b"`, "c"}},
		{"a stray quote in a token list swallows nothing", []string{`"1.2.3.4`, "5.6.7.8"}, Tokens, []string{`"1.2.3.4`, "5.6.7.8"}},
		{"a quoted-string keeps its comma", []string{`for="a,b";by=c, for=d`}, QuotedStrings, []string{`for="a,b";by=c`, "for=d"}},
		{"a quoted-pair escapes the quote", []string{`x="a\",b", y`}, QuotedStrings, []string{`x="a\",b"`, "y"}},
		{"an escaped backslash ends with the quote", []string{`x="a\\", y`}, QuotedStrings, []string{`x="a\\"`, "y"}},
		{"an unclosed quoted-string runs to the end", []string{`x="a, b`, "c"}, QuotedStrings, []string{`x="a, b,c`}},
		{"an opaque-tag keeps its comma and star", []string{`"other,*,tag", W/"a,*"`}, EntityTags, []string{`"other,*,tag"`, `W/"a,*"`}},
		{"a backslash in an opaque-tag escapes nothing", []string{`"a\", "b"`}, EntityTags, []string{`"a\"`, `"b"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for _, line := range tc.lines {
				h.Add("X-List", line)
			}
			if got := slices.Collect(List(h, "X-List", tc.syntax)); !slices.Equal(got, tc.want) {
				t.Errorf("List(%q) = %q, want %q", tc.lines, got, tc.want)
			}
		})
	}

	t.Run("a caller stops the scan", func(t *testing.T) {
		h := http.Header{"X-List": {"a, b, c"}}
		var got []string
		for elem := range List(h, "X-List", Tokens) {
			got = append(got, elem)
			if elem == "b" {
				break
			}
		}
		if !slices.Equal(got, []string{"a", "b"}) {
			t.Errorf("elements read before the break = %q, want [a b]", got)
		}
	})
}
