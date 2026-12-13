package httpwire_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

const (
	descLink = `</api/openapi.json>; rel="service-desc"; type="application/json"`
	docLink  = `</api/reference>; rel="service-doc"; type="text/html"`
)

// linkTable is conditionalTable with whichever description rows are asked
// for, its plain row's handler writing a Link of its own.
func linkTable(t *testing.T, document, reference bool) (*httpwire.API, error) {
	t.Helper()
	tb := conditionalTable()
	bs := []httpwire.Binding{
		bindHandler("poster.get", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Want") == "" {
				r.Header.Set("Want", `200 "v1"`)
			}
			answers(w, r)
		})),
		bindHandler("poster.plain", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Link", `</api/plain?page=2>; rel="next"`)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("png"))
		})),
	}
	doc := conditionalDoc(t)
	opts := []httpwire.Option{httpwire.WithSchema(doc)}
	if document {
		tb.Endpoints = append(tb.Endpoints, httpwire.DocumentEndpoint("meta.document"))
		bs = append(bs, httpwire.DocumentBinding("meta.document"))
	}
	if reference {
		tb.Endpoints = append(tb.Endpoints, httpwire.ReferenceEndpoint("meta.reference"))
		bs = append(bs, httpwire.ReferenceBinding("meta.reference"))
		opts = append(opts, httpwire.WithReference(referencePage(httpwire.WireVersion(doc), referenceStyle)))
	}
	return httpwire.New(described(tb), bs, opts...)
}

func do(h http.Handler, method, target string, header ...string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request(method, target, "", header...))
	return rec
}

// Every answer of a table mounting a description row carries one Link
// line naming each mounted row, built from the Prefix, after any Link the
// row's own handler wrote.
func TestDescriptionLinks(t *testing.T) {
	both := descLink + ", " + docLink
	api, err := linkTable(t, true, true)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for name, tc := range map[string]struct {
		method, target string
		header         []string
		status         int
		want           []string
	}{
		"a 200":           {http.MethodGet, "/api/poster", nil, http.StatusOK, []string{both}},
		"a 304":           {http.MethodGet, "/api/poster", []string{"Want", `304 "v1"`, "If-None-Match", `"v1"`}, http.StatusNotModified, []string{both}},
		"a refusal":       {http.MethodPost, "/api/poster", nil, http.StatusMethodNotAllowed, []string{both}},
		"not_found":       {http.MethodGet, "/api/nope", nil, http.StatusNotFound, []string{both}},
		"the document":    {http.MethodGet, "/api/openapi.json", nil, http.StatusOK, []string{both}},
		"the reference":   {http.MethodHead, "/api/reference", nil, http.StatusOK, []string{both}},
		"a handler's own": {http.MethodGet, "/api/plain", nil, http.StatusOK, []string{`</api/plain?page=2>; rel="next"`, both}},
		"a forged host": {
			http.MethodGet, "http://evil.example/api/poster",
			[]string{"X-Forwarded-Host", "evil.example", "X-Forwarded-Proto", "http"},
			http.StatusOK,
			[]string{both},
		},
	} {
		t.Run(name, func(t *testing.T) {
			rec := do(api, tc.method, tc.target, tc.header...)
			if rec.Code != tc.status || !slices.Equal(rec.Header().Values("Link"), tc.want) {
				t.Errorf("%s %s = %d with Link %q, want %d with %q", tc.method, tc.target, rec.Code, rec.Header().Values("Link"), tc.status, tc.want)
			}
		})
	}

	for name, tc := range map[string]struct {
		document, reference bool
		want                []string
	}{
		"only the document":  {true, false, []string{descLink}},
		"only the reference": {false, true, []string{docLink}},
		"neither":            {false, false, nil},
	} {
		api, err := linkTable(t, tc.document, tc.reference)
		if err != nil {
			t.Fatalf("%s: New: %v", name, err)
		}
		if got := do(api, http.MethodGet, "/api/poster").Header().Values("Link"); !slices.Equal(got, tc.want) {
			t.Errorf("%s: Link %q, want %q", name, got, tc.want)
		}
	}

	doc, err := os.ReadFile("testdata/openapi/keyed.json")
	if err != nil {
		t.Fatal(err)
	}
	add := func(tb *httpwire.Table) {
		tb.Endpoints = append(tb.Endpoints, httpwire.DocumentEndpoint("meta.document"))
	}
	keyed, kf, err := buildKeyedDoc(t, httpwire.IdempotencyOptions{}, add, doc, httpwire.DocumentBinding("meta.document"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	kf.api = keyed
	first := kf.do(http.MethodPost, "/api/users", `{"name":"ada"}`, testKey("one"))
	replay := kf.do(http.MethodPost, "/api/users", `{"name":"ada"}`, testKey("one"))
	if got := kf.outcomes(); len(got) != 1 || got[0].Outcome != httpwire.OutcomeReplayed {
		t.Fatalf("observer saw %+v, want one replay", got)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{"first": first, "replay": replay} {
		if got := rec.Header().Values("Link"); rec.Code != http.StatusCreated || !slices.Equal(got, []string{descLink}) {
			t.Errorf("%s: %d with Link %q, want 201 with %q", name, rec.Code, got, descLink)
		}
	}
}

// A row bound with a description binding is Public, whatever its Access.
func TestDescriptionRowsPublic(t *testing.T) {
	for _, row := range []string{"meta.document", "meta.reference", "meta.catalog"} {
		tb, bs := catalogTable("/api", true, true)
		for i := range tb.Endpoints {
			if tb.Endpoints[i].Name == row {
				tb.Endpoints[i].Access = session
			}
		}
		doc := documentDoc("/api")
		_, err := referenceNew(tb, bs, doc, referencePage(httpwire.WireVersion(doc), referenceStyle))
		if want := "httpwire: row \"" + row + "\" serves the API's description, which is Public"; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("New with %s a Session row = %v, want %q", row, err, want)
		}
	}
}

// catalogTable holds a health row, the description rows asked for and the
// API catalog row, with their bindings.
func catalogTable(prefix string, document, reference bool) (*httpwire.Table, []httpwire.Binding) {
	tb := documentTable(prefix)
	bs := documentBindings()
	if !document {
		tb.Endpoints, bs = tb.Endpoints[:1], bs[:1]
	}
	if reference {
		tb.Endpoints = append(tb.Endpoints, httpwire.ReferenceEndpoint("meta.reference"))
		bs = append(bs, httpwire.ReferenceBinding("meta.reference"))
	}
	tb.Endpoints = append(tb.Endpoints, httpwire.APICatalogEndpoint("meta.catalog"))
	return tb, append(bs, httpwire.APICatalogBinding("meta.catalog"))
}

func catalogNew(t *testing.T, prefix string, document, reference bool) (*httpwire.API, error) {
	t.Helper()
	tb, bs := catalogTable(prefix, document, reference)
	doc := documentDoc(prefix)
	var page []byte
	if reference {
		page = referencePage(httpwire.WireVersion(doc), referenceStyle)
	}
	return referenceNew(tb, bs, doc, page)
}

// The catalog row answers RFC 9727's linkset at /.well-known/api-catalog,
// outside the Prefix, naming only the description rows the table mounts.
func TestAPICatalog(t *testing.T) {
	const media = `application/linkset+json; profile="https://www.rfc-editor.org/info/rfc9727"`
	for name, tc := range map[string]struct {
		prefix              string
		document, reference bool
		body                string
	}{
		"both rows": {
			"/api", true, true,
			`{"linkset":[{"anchor":"/api/","service-desc":[{"href":"/api/openapi.json","type":"application/json"}],"service-doc":[{"href":"/api/reference","type":"text/html"}]}]}`,
		},
		"only the document": {
			"/api", true, false, `{"linkset":[{"anchor":"/api/","service-desc":[{"href":"/api/openapi.json","type":"application/json"}]}]}`,
		},
		"only the reference": {
			"/api", false, true, `{"linkset":[{"anchor":"/api/","service-doc":[{"href":"/api/reference","type":"text/html"}]}]}`,
		},
		"a root table": {
			"", true, true,
			`{"linkset":[{"anchor":"/","service-desc":[{"href":"/openapi.json","type":"application/json"}],"service-doc":[{"href":"/reference","type":"text/html"}]}]}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			api, err := catalogNew(t, tc.prefix, tc.document, tc.reference)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			get := do(api, http.MethodGet, "http://evil.example"+httpwire.APICatalogPath, "X-Forwarded-Host", "evil.example")
			if get.Code != http.StatusOK || get.Body.String() != tc.body {
				t.Fatalf("GET %s = %d %q, want 200 %q", httpwire.APICatalogPath, get.Code, get.Body, tc.body)
			}
			for field, v := range map[string]string{
				"Content-Type": media, "Content-Length": strconv.Itoa(len(tc.body)),
				"X-Content-Type-Options": "nosniff", "Cache-Control": "no-store",
			} {
				if got := get.Header().Values(field); len(got) != 1 || got[0] != v {
					t.Errorf("GET: %s %q, want exactly %q", field, got, v)
				}
			}
			for _, l := range get.Header().Values("Link") {
				if strings.Contains(l, "api-catalog") {
					t.Errorf("GET: Link %q names the catalog, which only HEAD's does", l)
				}
			}
			head := do(api, http.MethodHead, httpwire.APICatalogPath)
			if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Content-Type") != media {
				t.Errorf("HEAD = %d with %d body bytes and %q, want 200, none and %q", head.Code, head.Body.Len(), head.Header().Get("Content-Type"), media)
			}
			if links := head.Header().Values("Link"); len(links) == 0 || links[0] != `</.well-known/api-catalog>; rel="api-catalog"` {
				t.Errorf("HEAD: Link %q, want its first naming the catalog", links)
			}
			post := do(api, http.MethodPost, httpwire.APICatalogPath)
			if post.Code != http.StatusMethodNotAllowed || post.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("POST = %d with Allow %q, want 405 with GET, HEAD", post.Code, post.Header().Get("Allow"))
			}
			if tc.prefix != "" {
				if rec := do(api, http.MethodGet, tc.prefix+httpwire.APICatalogPath); rec.Code != http.StatusNotFound {
					t.Errorf("GET %s = %d, want 404: the catalog is outside the Prefix", tc.prefix+httpwire.APICatalogPath, rec.Code)
				}
			}
		})
	}

	_, err := catalogNew(t, "/api", false, false)
	if want := `httpwire: row "meta.catalog" is bound with APICatalogBinding, which needs a row bound with DocumentBinding or ReferenceBinding`; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("New with neither description row = %v, want %q", err, want)
	}
	tb, bs := catalogTable("/api", true, false)
	tb.Endpoints[len(tb.Endpoints)-1].Path = "/.well-known/other"
	_, err = referenceNew(tb, bs, documentDoc("/api"), nil)
	if want := `row "meta.catalog" is bound with APICatalogBinding, which serves only a Raw GET row at /.well-known/api-catalog answering application/linkset+json at 200 alone, not Conditional, as APICatalogEndpoint writes it`; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("New with the catalog row elsewhere = %v, want %q", err, want)
	}
	ep := httpwire.APICatalogEndpoint("meta.catalog")
	if ep.Path != httpwire.APICatalogPath || ep.Method != http.MethodGet || ep.Kind != httpwire.Raw || ep.Access.Class != httpwire.Public ||
		!slices.Equal(ep.ContentTypes, []string{"application/linkset+json"}) || ep.Summary == "" {
		t.Errorf("APICatalogEndpoint = %+v", ep)
	}
	if d := httpwire.DocumentEndpoint("meta.document"); d.Access.Class != httpwire.Public {
		t.Errorf("DocumentEndpoint's access %+v, want Public", d.Access)
	}
}
