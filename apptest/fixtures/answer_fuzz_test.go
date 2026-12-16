package fixtures_test

import (
	"bytes"
	"maps"
	"net/http"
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

// FuzzEncode_roundtrip holds Encode to its contract from the answer's side:
// it refuses an answer or Decode reads its file back as that answer.
func FuzzEncode_roundtrip(f *testing.F) {
	f.Add("Example upstream 1.0", "2026-12-08", "GET /x", "Content-Type", "text/plain", []byte("synthetic"), 200)
	f.Add("Example upstream 1.0\xff", "2026-12-08", "GET /x", "Server", "ok", []byte{}, 200)
	f.Add("Example upstream 1.0", "2026-12-08", "GET /x\xfe", "Server", "ok", []byte{}, 200)
	f.Add("Example upstream 1.0", "2026-12-08", "GET /x", "Server", "proxy\xff", []byte{}, 200)
	f.Add("Example upstream 1.0", "2026-12-08", "GET /x", "x-note", "a\u2028b\tc", []byte{0x1f, 0x8b, 0x08}, 404)
	f.Add("Example upstream 1.0", "2026-12-08", "GET /x", "content-type", "text/plain", []byte{}, 304)
	f.Fuzz(func(t *testing.T, source, read, request, name, value string, body []byte, status int) {
		a := fixtures.Answer{Header: http.Header{name: {value}}, Source: source, Read: read, Request: request, Body: body, Status: status}
		enc, err := fixtures.Encode(a)
		if err != nil {
			return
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
