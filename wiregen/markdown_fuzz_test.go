package wiregen

import (
	"strings"
	"testing"
)

// FuzzParseMarkdown_shape holds every parse to the subset's shape: no
// panic, a refusal naming the field, and an accepted parse holding only the
// blocks its field takes, with line breaks only as soft-break nodes.
func FuzzParseMarkdown_shape(f *testing.F) {
	for _, c := range mdAccepted() {
		f.Add(c.in, uint8(c.kind))
	}
	for _, c := range mdRefused() {
		f.Add(c.in, uint8(c.kind))
	}
	f.Fuzz(func(t *testing.T, in string, k uint8) {
		kind := mdKind(k%4 + 1)
		blocks, err := parseMarkdown(mdField, kind, in)
		if err != nil {
			if !strings.HasPrefix(err.Error(), "wiregen: "+mdField) {
				t.Fatalf("a refusal that does not name the field: %v", err)
			}
			return
		}
		for _, b := range blocks {
			if b.kind == mdHeading && kind == mdRowDescription {
				t.Fatalf("a heading accepted in a row description: %q", in)
			}
			for _, inl := range append([][]mdInline{b.inline}, b.items...) {
				mdFuzzInline(t, in, inl)
			}
		}
	})
}

func mdFuzzInline(t *testing.T, in string, nodes []mdInline) {
	t.Helper()
	for i, n := range nodes {
		if strings.ContainsAny(n.text, "\n\r\t") {
			t.Fatalf("a line break or tab inside an inline node of %q: %#v", in, n)
		}
		if n.kind == mdText && (n.text == "" || i > 0 && nodes[i-1].kind == mdText) {
			t.Fatalf("an empty or unmerged text node in %q", in)
		}
		mdFuzzInline(t, in, n.children)
	}
}
