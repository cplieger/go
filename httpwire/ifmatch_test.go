package httpwire_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

type (
	noteID     string
	noteParams struct {
		ID noteID `json:"id"`
	}
	noteBody struct {
		Text label `json:"text"`
	}
	mergeBody struct {
		Base label `json:"base"`
	}
	note struct {
		Text string `json:"text"`
		Tag  string `json:"tag"`
	}
)

func (noteID) Bytes() (lo, hi int) { return 0, 16 }

func ifMatchDoc(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/openapi/ifmatch.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// ifMatchTable is a read answering a tag, the write that takes it back in
// If-Match, and a write without IfMatch.
func ifMatchTable() *httpwire.Table {
	return &httpwire.Table{
		Prefix: "/api", Catalog: builtins,
		Endpoints: []httpwire.Endpoint{
			{
				Name: "notes.read", Method: http.MethodGet, Path: "/notes/{id}", Summary: "Read a note",
				Description: "Reads one note and its tag.", Params: reflect.TypeFor[noteParams](), Response: reflect.TypeFor[note](),
				Access: public,
			},
			{
				Name: "notes.save", Method: http.MethodPut, Path: "/notes/{id}", Summary: "Save a note",
				Description: "Saves a note read at its tag.", Params: reflect.TypeFor[noteParams](), Request: reflect.TypeFor[noteBody](),
				Access: public, IfMatch: true,
			},
			{
				Name: "notes.merge", Method: http.MethodPost, Path: "/notes/{id}/merge", Summary: "Merge a note",
				Description: "Merges a note from a base tag.", Params: reflect.TypeFor[noteParams](), Request: reflect.TypeFor[mergeBody](),
				Access: public,
			},
		},
	}
}

// noteStore is one note whose store makes an opaque tag per save; its save
// handler compares If-Match's bytes with the current tag, as an IfMatch
// row's handler does inside its write.
type noteStore struct {
	api   *httpwire.API
	got   []string
	saved []string
	rev   int
}

func (s *noteStore) tag() string { return "rev-" + string(rune('a'+s.rev)) }

func newNoteStore(t *testing.T) *noteStore {
	t.Helper()
	s := &noteStore{}
	api, err := httpwire.New(described(ifMatchTable()), []httpwire.Binding{
		httpwire.Bind("notes.read", func(context.Context, httpwire.Call[noteParams, noQ, noB, noH]) (note, error) {
			return note{Text: "hello", Tag: s.tag()}, nil
		}),
		httpwire.Bind("notes.save", func(_ context.Context, c httpwire.Call[noteParams, noQ, noteBody, noH]) (httpwire.None, error) {
			s.got = append(s.got, c.IfMatch)
			if c.IfMatch != s.tag() {
				return httpwire.None{}, &httpwire.Error{Code: "stale_version", Message: "the note changed since it was read"}
			}
			s.saved = append(s.saved, string(c.Body.Text))
			s.rev++
			return httpwire.None{}, nil
		}),
		httpwire.Bind("notes.merge", func(_ context.Context, c httpwire.Call[noteParams, noQ, mergeBody, noH]) (httpwire.None, error) {
			s.got = append(s.got, c.IfMatch)
			return httpwire.None{}, nil
		}),
	}, httpwire.WithSchema(ifMatchDoc(t)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s.api = api
	return s
}

// serveIfMatch answers one request carrying each value as its own If-Match
// line.
func serveIfMatch(api http.Handler, method, target, body string, ifMatch ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for _, v := range ifMatch {
		r.Header.Add("If-Match", v)
	}
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, r)
	return rec
}

// A tag is the store's opaque bytes: the handler receives the text inside
// one strong entity-tag (RFC 9110 sections 8.8.3 and 13.1.1) and answers
// stale_version unless it equals the store's current tag byte for byte.
func TestIfMatchComparesTheStoresBytes(t *testing.T) {
	for name, tc := range map[string]struct {
		ifMatch  []string
		status   int
		code     string
		handler  []string // the IfMatch values the handler saw
		wantSave bool
	}{
		"the read's tag":            {[]string{`"rev-a"`}, http.StatusNoContent, "", []string{"rev-a"}, true},
		"another store's tag":       {[]string{`"rev-b"`}, http.StatusPreconditionFailed, "stale_version", []string{"rev-b"}, false},
		"the tag in another case":   {[]string{`"REV-A"`}, http.StatusPreconditionFailed, "stale_version", []string{"REV-A"}, false},
		"an empty tag":              {[]string{`""`}, http.StatusPreconditionFailed, "stale_version", []string{""}, false},
		"no If-Match":               {nil, http.StatusPreconditionRequired, "if_match_required", nil, false},
		"a star":                    {[]string{"*"}, http.StatusBadRequest, "if_match_invalid", nil, false},
		"a weak tag":                {[]string{`W/"rev-a"`}, http.StatusBadRequest, "if_match_invalid", nil, false},
		"unquoted":                  {[]string{"rev-a"}, http.StatusBadRequest, "if_match_invalid", nil, false},
		"a list on one line":        {[]string{`"rev-a", "rev-a"`}, http.StatusBadRequest, "if_match_invalid", nil, false},
		"two lines":                 {[]string{`"rev-a"`, `"rev-a"`}, http.StatusBadRequest, "if_match_invalid", nil, false},
		"an empty value":            {[]string{""}, http.StatusBadRequest, "if_match_invalid", nil, false},
		"one quote":                 {[]string{`"`}, http.StatusBadRequest, "if_match_invalid", nil, false},
		"a quote inside":            {[]string{`"rev"a"`}, http.StatusBadRequest, "if_match_invalid", nil, false},
		"a space inside":            {[]string{`"rev a"`}, http.StatusBadRequest, "if_match_invalid", nil, false},
		"a byte past visible ASCII": {[]string{"\"rev-\u00e9\""}, http.StatusBadRequest, "if_match_invalid", nil, false},
		"a control byte":            {[]string{"\"rev-\x01\""}, http.StatusBadRequest, "if_match_invalid", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := newNoteStore(t)
			rec := serveIfMatch(s.api, http.MethodPut, "/api/notes/a", `{"text":"x"}`, tc.ifMatch...)
			code := ""
			if rec.Code >= 400 {
				code = string(envelopeOf(t, rec).Code)
			}
			if rec.Code != tc.status || code != tc.code {
				t.Errorf("If-Match %q answered %d %q, want %d %q", tc.ifMatch, rec.Code, code, tc.status, tc.code)
			}
			if !slices.Equal(s.got, tc.handler) || (len(s.saved) == 1) != tc.wantSave {
				t.Errorf("handler saw %q and saved %q, want %q and save %v", s.got, s.saved, tc.handler, tc.wantSave)
			}
		})
	}
}

// The read answers the store's tag as its own string, and a save moves it,
// so the earlier tag is stale.
func TestIfMatchReadsBackTheTag(t *testing.T) {
	s := newNoteStore(t)
	read := serve(s.api, http.MethodGet, "/api/notes/a", "")
	var n note
	if err := json.Unmarshal(read.Body.Bytes(), &n); read.Code != http.StatusOK || err != nil || n.Tag != "rev-a" {
		t.Fatalf("read answered %d %q (%v), want tag rev-a", read.Code, read.Body.String(), err)
	}
	if rec := serveIfMatch(s.api, http.MethodPut, "/api/notes/a", `{"text":"y"}`, `"`+n.Tag+`"`); rec.Code != http.StatusNoContent {
		t.Errorf("the read's tag answered %d %q, want 204", rec.Code, rec.Body.String())
	}
	rec := serveIfMatch(s.api, http.MethodPut, "/api/notes/a", `{"text":"z"}`, `"`+n.Tag+`"`)
	if env := envelopeOf(t, rec); rec.Code != http.StatusPreconditionFailed || env.Code != "stale_version" {
		t.Errorf("the read's tag after a save answered %d %q, want 412 stale_version", rec.Code, env.Code)
	}
}

// If-Match is read by the wire stage, after a body that is not JSON and
// before the typed stage's path and body refusals.
func TestIfMatchIsReadAfterTheWireBody(t *testing.T) {
	for name, tc := range map[string]struct {
		target, body, code string
	}{
		"a body that is not JSON": {"/api/notes/a", `{`, "bad_body"},
		"a typed body fault":      {"/api/notes/a", `{"text":7}`, "if_match_required"},
		"a bad path":              {"/api/notes/" + strings.Repeat("a", 17), `{"text":"x"}`, "if_match_required"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newNoteStore(t)
			rec := serveIfMatch(s.api, http.MethodPut, tc.target, tc.body)
			if env := envelopeOf(t, rec); string(env.Code) != tc.code {
				t.Errorf("answered %d %q, want %s", rec.Code, env.Code, tc.code)
			}
		})
	}
}

func TestIfMatchIgnoredOnOtherRows(t *testing.T) {
	s := newNoteStore(t)
	rec := serveIfMatch(s.api, http.MethodPost, "/api/notes/a/merge", `{"base":"rev-a"}`, "*")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("a row without IfMatch answered %d %q", rec.Code, rec.Body.String())
	}
	if !slices.Equal(s.got, []string{""}) {
		t.Errorf("handler saw IfMatch %q, want the empty string", s.got)
	}
}
