package fixtures_test

import (
	"bytes"
	"maps"
	"slices"
	"testing"

	"github.com/cplieger/go/apptest/fixtures"
)

func FuzzDecode_roundtrip(f *testing.F) {
	f.Add([]byte(base(`"headers": {"Content-Type": ["text/html"], "x-upstream": ["one", "two"]}, "body": "<p>synthetic</p>"`)))
	f.Add([]byte(base(`"body": {"base64": "H4sIAAAAAAAA/w=="}`)))
	f.Add([]byte(base(`"body": "\ud800 lone surrogate"`)))
	f.Add([]byte(withStatus("204", "")))
	for _, r := range refusals {
		f.Add([]byte(r.file))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		a, err := fixtures.Decode(b)
		if err != nil {
			return
		}
		enc, err := fixtures.Encode(a)
		if err != nil {
			t.Fatalf("Encode refused an answer Decode accepted: %v", err)
		}
		got, err := fixtures.Decode(enc)
		if err != nil {
			t.Fatalf("Decode refused Encode's file: %v", err)
		}
		if got.Source != a.Source || got.Read != a.Read || got.Request != a.Request || got.Status != a.Status ||
			!bytes.Equal(got.Body, a.Body) || !maps.EqualFunc(got.Header, a.Header, slices.Equal) {
			t.Fatalf("Decode(Encode(a)) = %+v, want %+v", got, a)
		}
	})
}
