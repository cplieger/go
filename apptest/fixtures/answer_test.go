package fixtures_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"unicode/utf8"

	"github.com/cplieger/go/apptest/fixtures"
)

func TestEncodeDecodeRoundTripsAGzipBody(t *testing.T) {
	body := gzipBody(t)
	if utf8.Valid(body) {
		t.Fatal("the gzip body is valid UTF-8, so it cannot exercise the base64 form")
	}
	a := fixtures.Answer{
		Header: http.Header{
			"Content-Type":     {"application/gzip"},
			"Content-Encoding": {"gzip"},
			"x-upstream":       {"one", "two"},
		},
		Source:  "Example upstream 1.0",
		Read:    "2026-12-08",
		Request: "GET /archive.gz with no credential",
		Body:    body,
		Status:  200,
	}
	b, err := fixtures.Encode(a)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	var raw struct {
		Body map[string]string `json:"body"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatalf("the encoded file is not JSON: %v", err)
	}
	if got, want := raw.Body["base64"], base64.StdEncoding.EncodeToString(body); got != want {
		t.Errorf("file body.base64 = %q, want %q", got, want)
	}
	got, err := fixtures.Decode(b)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if !bytes.Equal(got.Body, body) {
		t.Errorf("body = %x, want %x", got.Body, body)
	}
	if !maps.EqualFunc(got.Header, a.Header, slices.Equal) {
		t.Errorf("headers = %v, want %v with names in the recorded case", got.Header, a.Header)
	}
	if got.Source != a.Source || got.Read != a.Read || got.Request != a.Request || got.Status != a.Status {
		t.Errorf("provenance and status = %q %q %q %d, want %q %q %q %d",
			got.Source, got.Read, got.Request, got.Status, a.Source, a.Read, a.Request, a.Status)
	}
}

func TestEncodeKeepsATextBodyReadable(t *testing.T) {
	a := fixtures.Answer{
		Header:  http.Header{"Content-Type": {"text/html; charset=utf-8"}},
		Source:  "Example upstream 1.0",
		Read:    "2026-12-08",
		Request: "GET /page with no credential",
		Body:    []byte("<p>synthetic &amp; text</p>"),
		Status:  200,
	}
	got, err := fixtures.Encode(a)
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	want := `{
  "source": "Example upstream 1.0",
  "read": "2026-12-08",
  "request": "GET /page with no credential",
  "status": 200,
  "headers": {
    "Content-Type": [
      "text/html; charset=utf-8"
    ]
  },
  "body": "<p>synthetic &amp; text</p>"
}
`
	if string(got) != want {
		t.Errorf("Encode =\n%s\nwant\n%s", got, want)
	}
}

func TestDecodeRequiresProvenance(t *testing.T) {
	tests := []struct {
		name, member string
		value        any // nil deletes the member
	}{
		{"no source", "source", nil},
		{"empty source", "source", ""},
		{"no read", "read", nil},
		{"a read date without padding", "read", "2026-1-2"},
		{"a read that is no date", "read", "not a date"},
		{"a read date that does not exist", "read", "2026-02-30"},
		{"no request", "request", nil},
		{"empty request", "request", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal(answerFile(t, nil, "ok"), &m); err != nil {
				t.Fatal(err)
			}
			if tt.value == nil {
				delete(m, tt.member)
			} else {
				m[tt.member] = tt.value
			}
			b, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			_, err = fixtures.Decode(b)
			if err == nil {
				t.Fatalf("Decode accepted an answer with %s", tt.name)
			}
			if !strings.HasPrefix(err.Error(), tt.member+" ") {
				t.Errorf("error %q does not name %s", err, tt.member)
			}
		})
	}
}

// refusals are files Decode must refuse, each holding the planted value
// synthetic-secret-value wherever the case can carry it.
var refusals = []struct {
	name, file, want string
}{
	{"not UTF-8", "{\"source\": \"synthetic-secret-value\xff\"}", "not UTF-8 at byte 34"},
	{"two values", `{"source": "a", "read": "2026-12-08", "request": "b", "status": 200}{}`, "text after the object at byte 68"},
	{"an object and a lone bracket", `{"source": "synthetic-secret-value"}[`, "text after the object at byte 36"},
	{"a syntax error at a planted character", `{"source": synthetic-secret-value}`, "not JSON at byte 11"},
	{"a trailing comma in an array", `{"source": [1,]}`, "not JSON at byte 14"},
	{"a comma before the first element", `{"source": [,1]}`, "not JSON at byte 12"},
	{"a file that ends early", `{"source": "synthetic-secret-value"`, "not JSON: the file ends early"},
	{"a file that ends after a comma", `{"source": "synthetic-secret-value",`, "not JSON: the file ends early"},
	{"white space only", "\t\r\n ", "not JSON: the file ends early"},
	{"a stray character after white space", "\t ?", "not JSON at byte 2"},
	{"a comma before the first member", `{,"source": "synthetic-secret-value"}`, "not JSON at byte 1"},
	{"a lone comma before the end", `{,`, "not JSON at byte 1"},
	{"a comma before the closing brace", `{"source": "synthetic-secret-value",}`, "not JSON at byte 36"},
	{"two colons", `{"source"::"synthetic-secret-value"}`, "not JSON at byte 10"},
	{"a missing comma", `{"body": ["\"synthetic"] "read": "x"}`, "not JSON at byte 25"},
	{"a short unicode escape", `{"source": "\uZ`, "not JSON at byte 11"},
	{"a bad unicode escape", `{"source": "\uZ000 synthetic-secret-value"}`, "not JSON at byte 11"},
	{"a unicode escape cut short", `{"source": "\u00`, "not JSON at byte 11"},
	{"a bad escape late in a string", `{"source": "synthetic-secret-value \q"}`, "not JSON at byte 11"},
	{"a non-ASCII character outside a string", `{"source": é}`, "not JSON at byte 11"},
	{"a bracket after the object", `{"body": []} ]`, "text after the object at byte 13"},
	{"a top-level array", `["synthetic-secret-value"]`, "not a JSON object"},
	{"an unknown member", `{"synthetic-secret-value": 1}`, "an unknown member at byte 1"},
	{"a member in another case", `{"Source": "synthetic-secret-value"}`, "an unknown member at byte 1"},
	{"a repeated member", `{"body": "synthetic-secret-value", "body": "ok"}`, "a member repeats at byte 35"},
	{"a repeated header", `{"headers": {"synthetic-secret-value": ["a"], "synthetic-secret-value": ["b"]}}`, "a member repeats at byte 46"},
	{"a header of the wrong type", base(`"headers": {"synthetic-secret-value": "x"}`), "headers has the wrong type"},
	{"status 199", withStatus("199", ""), "status is outside 200 to 599"},
	{"status 600", withStatus("600", ""), "status is outside 200 to 599"},
	{"status of the wrong type", withStatus(`"synthetic-secret-value"`, ""), "status has the wrong type"},
	{"a 204 with a body", withStatus("204", `"body": "synthetic-secret-value"`), "body is not allowed with status 204 or 304"},
	{"a header name holding a space", base(`"headers": {"synthetic secret value": ["x"]}`), "header 1 has a name that is not a token"},
	{"a header value holding CR LF", base(`"headers": {"X-Note": ["synthetic-secret-value\r\nX-Evil: 1"]}`), "header 1 has a value holding a control character"},
	{"a header value holding NUL", base(`"headers": {"X-Note": ["synthetic-secret-value\u0000"]}`), "header 1 has a value holding a control character"},
	{"Content-Length", base(`"headers": {"content-length": ["12"]}`), "header 1 is a framing header the server writes"},
	{"Transfer-Encoding", base(`"headers": {"Transfer-Encoding": ["chunked"]}`), "header 1 is a framing header the server writes"},
	{"a header with no value", base(`"headers": {"X-Note": []}`), "header 1 has no value"},
	{"Content-Type on a 304", withStatus("304", `"headers": {"Content-Type": ["synthetic-secret-value"]}`), "header 1 is Content-Type, which status 304 does not send"},
	{"content-type on a 304", withStatus("304", `"headers": {"ETag": ["\"v1\""], "content-type": ["synthetic-secret-value"]}`), "header 1 is Content-Type, which status 304 does not send"},
	{"a header name repeated in another case", base(`"headers": {"X-Note": ["a"], "x-note": ["b"]}`), "header 2 repeats header 1 in another case"},
	{"a body object without base64", base(`"body": {"synthetic-secret-value": "aGk="}`), "body is neither a string nor a base64 object"},
	{"a body object with a second member", base(`"body": {"base64": "aGk=", "note": "synthetic-secret-value"}`), "body is neither a string nor a base64 object"},
	{"base64 without padding", base(`"body": {"base64": "aGk"}`), "body is not strict standard base64"},
	{"a null body", base(`"body": null`), "body is neither a string nor a base64 object"},
	{"a number body", base(`"body": 7`), "body is neither a string nor a base64 object"},
}

// base is a valid answer file with members appended.
func base(members string) string {
	return `{"source": "Example upstream 1.0", "read": "2026-12-08", "request": "GET /x", "status": 200, ` + members + `}`
}

// withStatus is a valid answer file with its status replaced and members
// appended.
func withStatus(status, members string) string {
	b := `{"source": "Example upstream 1.0", "read": "2026-12-08", "request": "GET /x", "status": ` + status
	if members != "" {
		b += ", " + members
	}
	return b + "}"
}

func TestDecodeRefuses(t *testing.T) {
	for _, tt := range refusals {
		t.Run(tt.name, func(t *testing.T) {
			_, err := fixtures.Decode([]byte(tt.file))
			if err == nil {
				t.Fatalf("Decode accepted %s", tt.name)
			}
			if err.Error() != tt.want {
				t.Errorf("error = %q, want %q", err, tt.want)
			}
		})
	}
}

// json's own errors quote the character or member they stop at; a
// character as encoding/json quotes it is 's' for the planted value.
var fixtureText = regexp.MustCompile(`synthetic|secret|'s'|"s"`)

func TestDecodeErrorsCarryNoFixtureBytes(t *testing.T) {
	for _, tt := range refusals {
		t.Run(tt.name, func(t *testing.T) {
			_, err := fixtures.Decode([]byte(tt.file))
			if err == nil {
				t.Fatalf("Decode accepted %s", tt.name)
			}
			if loc := fixtureText.FindStringIndex(err.Error()); loc != nil {
				t.Errorf("error %q carries fixture text at %d", err, loc[0])
			}
		})
	}
}

func TestEncodeRefusesWhatTheFileCannotHold(t *testing.T) {
	const notUTF8 = "synthetic-secret-value\xff"
	tests := []struct {
		name   string
		header http.Header
		source string
		want   string
		status int
	}{
		{"a source that is not UTF-8", nil, notUTF8, "source is not UTF-8", 200},
		{"a header value that is not UTF-8", http.Header{"Server": {"ok", notUTF8}}, "Example upstream 1.0", "header 1 has a value that is not UTF-8", 200},
		{"Content-Type on a 304", http.Header{"Content-Type": {"text/plain"}}, "Example upstream 1.0", "header 1 is Content-Type, which status 304 does not send", 304},
		{"content-type on a 304", http.Header{"content-type": {"text/plain"}}, "Example upstream 1.0", "header 1 is Content-Type, which status 304 does not send", 304},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := fixtures.Answer{Header: tt.header, Source: tt.source, Read: "2026-12-08", Request: "GET /x", Status: tt.status}
			b, err := fixtures.Encode(a)
			if err == nil {
				t.Fatalf("Encode accepted %s and wrote %s", tt.name, b)
			}
			if err.Error() != tt.want {
				t.Errorf("error = %q, want %q", err, tt.want)
			}
		})
	}
	t.Run("a request that is not UTF-8", func(t *testing.T) {
		a := fixtures.Answer{Source: "Example upstream 1.0", Read: "2026-12-08", Request: notUTF8, Status: 200}
		if _, err := fixtures.Encode(a); err == nil || err.Error() != "request is not UTF-8" {
			t.Errorf("error = %v, want %q", err, "request is not UTF-8")
		}
	})
}

func TestDecodeAdmitsAnAnswerWithNoHeaderAndNoBody(t *testing.T) {
	got, err := fixtures.Decode(answerFile(t, nil, nil))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got.Header != nil || got.Body != nil || got.Status != 200 {
		t.Errorf("answer = %+v, want status 200, no header, no body", got)
	}
}

func TestLoadReturnsTheAnswer(t *testing.T) {
	fsys := fstest.MapFS{"answers/info.json": {Data: answerFile(t, map[string][]string{"Content-Type": {"application/json"}}, `{"Version":"1.0"}`)}}
	got := fixtures.Load(t, fsys, "answers/info.json")
	if string(got.Body) != `{"Version":"1.0"}` || got.Header.Get("Content-Type") != "application/json" {
		t.Errorf("Load = %+v, want the file's body and Content-Type", got)
	}
}

func TestLoadNamesTheReasonOnly(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "a.json"), []byte(`{"source": "x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct{ name, want string }{
		{"sub/a.json", "fixtures: the file is not an answer: read is required"},
		{"sub/gone.json", "fixtures: the file cannot be read: file does not exist"},
	}
	for _, tt := range tests {
		t.Run(strings.ReplaceAll(tt.name, "/", "_"), func(t *testing.T) {
			r := run(t, func(tb testing.TB) { fixtures.Load(tb, os.DirFS(root), tt.name) })
			if r.fatal != tt.want {
				t.Errorf("fatal = %q, want %q", r.fatal, tt.want)
			}
		})
	}
	t.Run("an fs.FS whose error names an absolute path", func(t *testing.T) {
		fsys := absFS{MapFS: fstest.MapFS{"sub/a.json": {Data: answerFile(t, nil, nil)}}, fail: "sub/a.json"}
		r := run(t, func(tb testing.TB) { fixtures.Load(tb, fsys, "sub/a.json") })
		if want := "fixtures: the file cannot be read: permission denied"; r.fatal != want {
			t.Errorf("fatal = %q, want %q", r.fatal, want)
		}
	})
}
