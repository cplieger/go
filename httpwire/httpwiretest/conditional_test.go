package httpwiretest_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

// poster is how the fixture's handler answers a Conditional row: the ETag
// it sets, the media type of a 200, and whether it reads If-None-Match.
// stale, when set, is the tag a request with If-None-Match is matched and
// answered 304 with; bare304 leaves the ETag off a 304. lower reads
// If-None-Match under any spelling and sets each field under its
// lowercase key, as a handler writing the map directly does. second is a
// second Content-Type a 200 adds, and etag2 a second ETag a 200 and a 304
// add. wildcard answers If-None-Match "*" with a 304 whatever the tag.
type poster struct {
	etag, media string
	stale       string
	second      string
	etag2       string
	always304   bool
	ignoreINM   bool
	bare304     bool
	lower       bool
	wildcard    bool
}

func (p poster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conditions, set := r.Header, w.Header().Set
	if p.lower {
		conditions = http.Header{"If-None-Match": anySpelling(r.Header, "If-None-Match")}
		set = func(name, v string) { w.Header()[strings.ToLower(name)] = []string{v} }
	}
	inm, tag := conditions.Get("If-None-Match"), p.etag
	if p.stale != "" && inm != "" {
		tag = p.stale
	}
	// IfNoneMatch takes the strong form of the current tag, as binder.md
	// tells a Conditional handler.
	if p.always304 || p.wildcard && inm == "*" || !p.ignoreINM && tag != "" && httpserver.IfNoneMatch(conditions, strings.TrimPrefix(tag, "W/")) {
		if tag != "" && !p.bare304 {
			set("ETag", tag)
		}
		if p.etag2 != "" {
			w.Header().Add("ETag", p.etag2)
		}
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if p.etag != "" {
		set("ETag", p.etag)
	}
	set("Content-Type", p.media)
	if p.second != "" {
		w.Header().Add("Content-Type", p.second)
	}
	if p.etag2 != "" {
		w.Header().Add("ETag", p.etag2)
	}
	_, _ = w.Write([]byte("RIFF"))
}

// anySpelling is every value of the field name under any key of h naming
// it.
func anySpelling(h http.Header, name string) []string {
	var vs []string
	for k, v := range h {
		if http.CanonicalHeaderKey(k) == http.CanonicalHeaderKey(name) {
			vs = append(vs, v...)
		}
	}
	return vs
}

// conditionalAPI serves a Conditional row of two media types and a plain
// Raw row, both answered by p.
func conditionalAPI(t *testing.T, p poster) *httpwire.API {
	t.Helper()
	doc, err := os.ReadFile("testdata/conditional.json")
	if err != nil {
		t.Fatal(err)
	}
	raw := func(name, path, summary string, types ...string) httpwire.Endpoint {
		return httpwire.Endpoint{
			Name: name, Method: http.MethodGet, Path: path, Summary: summary, Description: summary + ".",
			Kind: httpwire.Raw, ContentTypes: types, Access: httpwire.Access{Class: httpwire.Public},
		}
	}
	get := raw("poster.get", "/poster", "Read the poster", "image/jpeg", "image/webp")
	get.Conditional = true
	tb := &httpwire.Table{Catalog: newCatalog(t), Prefix: "/api", Endpoints: []httpwire.Endpoint{
		get, raw("poster.plain", "/plain", "Read the plain poster", "image/png"),
	}}
	api, err := httpwire.New(described(tb), []httpwire.Binding{bindHandler("poster.get", p), bindHandler("poster.plain", p)}, httpwire.WithSchema(doc))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

func TestContractPassesAConditionalRowThatFollowsItsRule(t *testing.T) {
	api := conditionalAPI(t, poster{etag: `"v1"`, media: "image/webp"})
	cases := []httpwiretest.Case{
		{Row: "poster.get", Request: request(t, http.MethodGet, "/api/poster", "")},
		{Row: "poster.get", Request: request(t, http.MethodHead, "/api/poster", "")},
	}
	matching := request(t, http.MethodGet, "/api/poster", "")
	matching.Header.Set("If-None-Match", `"v1"`)
	weak := request(t, http.MethodGet, "/api/poster", "")
	weak.Header.Set("If-None-Match", `W/"v1", "v0"`)
	cases = append(cases, httpwiretest.Case{Row: "poster.get", Request: matching}, httpwiretest.Case{Row: "poster.get", Request: weak})
	r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, cases) })
	for _, s := range r.failures {
		t.Errorf("Contract failed a correct answer: %s", s)
	}
}

// A weak current tag matches by weak comparison (RFC 9110 section
// 8.8.3.2): a request naming it weak or strong is answered 304, and
// Contract passes that 304.
func TestContractPassesAWeakETagsNotModified(t *testing.T) {
	api := conditionalAPI(t, poster{etag: `W/"v1"`, media: "image/webp"})
	cases := []httpwiretest.Case{{Row: "poster.get", Request: request(t, http.MethodGet, "/api/poster", "")}}
	for _, inm := range []string{`W/"v1"`, `"v1"`, `"v0", W/"v1"`} {
		req := request(t, http.MethodGet, "/api/poster", "")
		req.Header.Set("If-None-Match", inm)
		cases = append(cases, httpwiretest.Case{Row: "poster.get", Request: req})
	}
	r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, cases) })
	for _, s := range r.failures {
		t.Errorf("Contract failed a correct answer: %s", s)
	}
}

// Contract reads a field under any key naming it, as a client does: a
// producer's lowercase ETag and Content-Type, and a request's lowercase
// If-None-Match.
func TestContractReadsAConditionalRowsFieldsInAnyCase(t *testing.T) {
	api := conditionalAPI(t, poster{etag: `"v1"`, media: "image/webp", lower: true})
	matching := request(t, http.MethodGet, "/api/poster", "")
	matching.Header["if-none-match"] = []string{`"v1"`}
	cases := []httpwiretest.Case{
		{Row: "poster.get", Request: request(t, http.MethodGet, "/api/poster", "")},
		{Row: "poster.get", Request: matching},
	}
	r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, cases) })
	for _, s := range r.failures {
		t.Errorf("Contract failed a correct answer: %s", s)
	}
}

// A request's If-None-Match under two keys reaches the handler as one
// field, every spelling merged, and Contract judges that same field: the
// documented matcher's answer, a 200 to a wildcard listed beside a tag
// (no wildcard alone, so no match) and a 304 to a list naming the current
// tag, is an answer Contract passes.
func TestContractAndTheHandlerReadOneIfNoneMatch(t *testing.T) {
	api := conditionalAPI(t, poster{etag: `"v1"`, media: "image/webp"})
	for name, c := range map[string]struct {
		spellings http.Header
		want      int
	}{
		"a wildcard beside a stale tag":     {http.Header{"If-None-Match": {"*"}, "if-none-match": {`"v0"`}}, http.StatusOK},
		"a stale tag beside a matching one": {http.Header{"If-None-Match": {`"v0"`}, "if-none-match": {`"v1"`}}, http.StatusNotModified},
	} {
		req := request(t, http.MethodGet, "/api/poster", "")
		maps.Copy(req.Header, c.spellings)
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req.Clone(req.Context()))
		if rec.Code != c.want {
			t.Errorf("%s: answered %d, want %d", name, rec.Code, c.want)
		}
		r := record(t, func(tb testing.TB) {
			httpwiretest.Contract(tb, api, []httpwiretest.Case{{Row: "poster.get", Request: req}})
		})
		for _, s := range r.failures {
			t.Errorf("%s: Contract failed the documented matcher's answer: %s", name, s)
		}
	}
}

func TestContractFailsAConditionalRowOffItsRule(t *testing.T) {
	for name, tc := range map[string]struct {
		p           poster
		row, path   string
		ifNoneMatch string
		want        []string
	}{
		"a 200 with no ETag":                    {p: poster{media: "image/webp"}, want: []string{"200", "no ETag"}},
		"an ETag that is no entity-tag":         {p: poster{etag: "v1", media: "image/webp"}, want: []string{`ETag "v1"`, "entity-tag"}},
		"a matching If-None-Match answered 200": {p: poster{etag: `"v1"`, media: "image/webp", ignoreINM: true}, want: []string{`If-None-Match "v1"`, "200", "want 304"}},
		"a 200 to the matching If-None-Match sent": {
			p: poster{etag: `"v1"`, media: "image/webp", ignoreINM: true}, ifNoneMatch: `"v0", "v1"`, want: []string{`If-None-Match "v0", "v1"`, "matches", "want 304"},
		},
		"a 200 with two ETag values": {p: poster{etag: `"v1"`, etag2: `"v2"`, media: "image/webp"}, want: []string{"2 ETag values"}},
		"a 304 beside a 200 with two ETag values": {
			p: poster{etag: `"v1"`, etag2: `"v2"`, media: "image/webp"}, ifNoneMatch: `"v1"`, want: []string{"304", "2 ETag values"},
		},
		"a 304 to * beside a 200 with no ETag":     {p: poster{media: "image/webp", wildcard: true}, ifNoneMatch: "*", want: []string{"304", "no ETag"}},
		"a 304 to a request with no If-None-Match": {p: poster{etag: `"v1"`, always304: true}, want: []string{"304", "no If-None-Match"}},
		"a 200 of a type outside the set":          {p: poster{etag: `"v1"`, media: "image/png"}, want: []string{"Content-Type", "image/png"}},
		"a 200 with two Content-Type values":       {p: poster{etag: `"v1"`, media: "image/webp", second: "image/jpeg"}, want: []string{"2 Content-Type values"}},
		"a 304 whose validator is stale": {
			p: poster{etag: `"v2"`, stale: `"v1"`, media: "image/webp"}, ifNoneMatch: `"v1"`, want: []string{"304", `"v2"`},
		},
		"a 304 without the 200's ETag": {p: poster{etag: `"v1"`, media: "image/webp", bare304: true}, want: []string{"304 with no ETag", `"v1"`}},
		"a 304 whose weak validator is stale": {
			p: poster{etag: `W/"v2"`, stale: `W/"v1"`, media: "image/webp"}, ifNoneMatch: `W/"v1"`, want: []string{"304", `W/"v2"`},
		},
		"a 304 on a row that is not Conditional": {
			p: poster{always304: true}, row: "poster.plain", path: "/api/plain", ifNoneMatch: `"v1"`, want: []string{"304", "not Conditional"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			api := conditionalAPI(t, tc.p)
			row, path := "poster.get", "/api/poster"
			if tc.row != "" {
				row, path = tc.row, tc.path
			}
			req := request(t, http.MethodGet, path, "")
			if tc.ifNoneMatch != "" {
				req.Header.Set("If-None-Match", tc.ifNoneMatch)
			}
			r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, []httpwiretest.Case{{Row: row, Request: req}}) })
			if !r.failed(append([]string{`row "` + row + `"`}, tc.want...)...) {
				t.Errorf("failures %q; want one naming row %q with %q", r.failures, row, tc.want)
			}
		})
	}
}
