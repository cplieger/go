package httpwire_test

import (
	"testing"

	"github.com/cplieger/go/httpwire"
)

// Each want is the first 16 hex digits of coreutils sha256sum over the
// case's bytes: the version hashes the committed bytes as they are, so any
// edit to them, words and layout included, moves it.
func TestWireVersionHashesTheBytes(t *testing.T) {
	for name, c := range map[string]struct {
		doc, want, edit, wantEdit string
	}{
		"no bytes":       {doc: "", want: "e3b0c44298fc1c14"},
		"an object":      {doc: `{}`, want: "44136fa355b3678a"},
		"bytes not JSON": {doc: "not json", want: "7ccfa1fbf3940e6f"},
		"a description edit": {
			doc: `{"paths":{"/a":{"get":{"description":"one"}}}}`, want: "837c9bb8b725a2f6",
			edit: `{"paths":{"/a":{"get":{"description":"two"}}}}`, wantEdit: "390a31755565b7be",
		},
		"an info edit": {
			doc: `{"info":{"title":"a"},"paths":{}}`, want: "3629cd38897778a1",
			edit: `{"info":{"title":"b"},"paths":{}}`, wantEdit: "9ca1b77595465d93",
		},
		"a remediation edit": {
			doc:  `{"paths":{"/a":{"get":{"responses":{"404":{"x-error-codes":{"c":{"remediation":"r"}}}}}}}}`,
			want: "8ceb2b3324793830",
			edit: `{"paths":{"/a":{"get":{"responses":{"404":{"x-error-codes":{"c":{"remediation":"s"}}}}}}}}`, wantEdit: "963730a266010012",
		},
		"a whitespace edit": {
			doc: `{"paths":{"/a":{"get":{"description":"one"}}}}`, want: "837c9bb8b725a2f6",
			edit: `{ "paths":{"/a":{"get":{"description":"one"}}}}`, wantEdit: "3984aab2b51327a9",
		},
		"a member order edit": {
			doc: `{"b":1,"a":2}`, want: "a1d46c3cdb4e5795",
			edit: `{"a":2,"b":1}`, wantEdit: "d3626ac30a87e6f7",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := httpwire.WireVersion([]byte(c.doc)); got != c.want {
				t.Errorf("WireVersion(%q) = %q, want %q", c.doc, got, c.want)
			}
			if c.edit == "" {
				return
			}
			if got := httpwire.WireVersion([]byte(c.edit)); got != c.wantEdit {
				t.Errorf("WireVersion(%q) = %q, want %q", c.edit, got, c.wantEdit)
			}
		})
	}
}
