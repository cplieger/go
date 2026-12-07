package httpwire_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// hostTable is one listener whose rows are admitted differently: an
// enrolment token sent in the body, which OpenAPI has no scheme for, and a
// pinned client certificate (OpenAPI 3.1 section 4.8.27.1, mutualTLS).
func hostTable(t *testing.T) *httpwire.Table {
	t.Helper()
	return &httpwire.Table{
		Prefix: "/v1", Catalog: fixtureCatalog(t),
		Schemes: []httpwire.Scheme{
			{Name: "enrol_token", Kind: httpwire.SchemeNone},
			{Name: "host_cert", Kind: httpwire.SchemeMutualTLS},
		},
		Endpoints: []httpwire.Endpoint{
			{
				Name: "host.enrol", Method: http.MethodPost, Path: "/enrol", Summary: "Enrol a host", Description: "Enrol a host.",
				Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"enrol_token"}},
			},
			{
				Name: "host.renew", Method: http.MethodPost, Path: "/renew", Summary: "Renew a host", Description: "Renew a host.",
				Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"host_cert"}},
			},
		},
	}
}

// hostDoc is hostTable's document as a generator writes it, after edit
// changes its decoded form: the enrolment row names no requirement, the
// renewal row requires the certificate.
func hostDoc(t *testing.T, edit func(doc map[string]any)) []byte {
	t.Helper()
	op := func(id, summary string, security []any) map[string]any {
		return map[string]any{
			"operationId": id, "summary": summary, "description": summary + ".", "security": security,
			"responses": map[string]any{"204": map[string]any{"description": "No Content"}},
		}
	}
	doc := map[string]any{
		"openapi": "3.1.0", "info": map[string]any{"title": "host", "version": "1"},
		"components": map[string]any{"securitySchemes": map[string]any{"host_cert": map[string]any{"type": "mutualTLS"}}},
		"paths": map[string]any{
			"/v1/enrol": map[string]any{"post": op("host.enrol", "Enrol a host", []any{})},
			"/v1/renew": map[string]any{"post": op("host.renew", "Renew a host", []any{map[string]any{"host_cert": []any{}}})},
		},
	}
	if edit != nil {
		edit(doc)
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func hostOp(doc map[string]any, path string) map[string]any {
	return doc["paths"].(map[string]any)[path].(map[string]any)["post"].(map[string]any)
}

func newHost(tb *httpwire.Table, doc []byte) (*httpwire.API, error) {
	none := func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.None, error) {
		return httpwire.None{}, nil
	}
	principal := func(*http.Request) string { return "host:a" }
	return httpwire.New(tb, []httpwire.Binding{httpwire.Bind("host.enrol", none), httpwire.Bind("host.renew", none)},
		httpwire.WithSchema(doc), httpwire.WithGuard(fixtureGuard{}),
		httpwire.WithCredential(principal), httpwire.WithCursorOwner(principal))
}

func TestRowSchemes(t *testing.T) {
	api, err := newHost(hostTable(t), hostDoc(t, nil))
	if err != nil {
		t.Fatalf("New of a listener whose rows accept different schemes: %v", err)
	}
	for path, scheme := range map[string]string{"/v1/enrol": "enrol_token", "/v1/renew": "host_cert"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, http.NoBody)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Scheme", scheme)
		api.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Errorf("POST %s = %d %s, want 204", path, rec.Code, rec.Body)
		}
	}
	got := api.Table()
	if s := row(got, "host.renew").Access.Schemes; !slices.Equal(s, []string{"host_cert"}) {
		t.Errorf("host.renew accepts %v, want [host_cert]", s)
	}
	row(got, "host.renew").Access.Schemes[0] = "changed"
	got.Schemes[0].Name = "changed"
	again := api.Table()
	if row(again, "host.renew").Access.Schemes[0] != "host_cert" || again.Schemes[0].Name != "enrol_token" {
		t.Error("an edit of Table's schemes reached the API")
	}
}

func TestRowSchemesInherited(t *testing.T) {
	doc := hostDoc(t, func(doc map[string]any) {
		doc["security"] = []any{map[string]any{"host_cert": []any{}}}
		delete(hostOp(doc, "/v1/renew"), "security")
	})
	if _, err := newHost(hostTable(t), doc); err != nil {
		t.Fatalf("New of a document whose renewal inherits the document's requirement: %v", err)
	}
}

func TestDeriveRefusesSchemes(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(tb *httpwire.Table)
		want []string
	}{
		"a scheme the table does not offer": {func(tb *httpwire.Table) {
			row(tb, "host.renew").Access.Schemes = []string{"bearer"}
		}, []string{`row "host.renew"`, `"bearer"`, "Schemes"}},
		"a non-Public row naming none": {func(tb *httpwire.Table) {
			row(tb, "host.renew").Access.Schemes = nil
		}, []string{`row "host.renew"`, "names no scheme"}},
		"a Public row naming one": {func(tb *httpwire.Table) {
			row(tb, "host.enrol").Access = httpwire.Access{Class: httpwire.Public, Schemes: []string{"enrol_token"}}
		}, []string{`row "host.enrol"`, "Public"}},
		"a row naming a scheme twice": {func(tb *httpwire.Table) {
			row(tb, "host.renew").Access.Schemes = []string{"host_cert", "host_cert"}
		}, []string{`row "host.renew"`, "twice"}},
		"a scheme declared twice": {func(tb *httpwire.Table) {
			tb.Schemes = append(tb.Schemes, httpwire.Scheme{Name: "host_cert", Kind: httpwire.SchemeBearer})
		}, []string{`scheme "host_cert"`, "twice"}},
		"a scheme name outside the grammar": {func(tb *httpwire.Table) {
			tb.Schemes = append(tb.Schemes, httpwire.Scheme{Name: "Host Cert", Kind: httpwire.SchemeBearer})
		}, []string{`scheme "Host Cert"`, "grammar"}},
		"a scheme with no kind": {func(tb *httpwire.Table) {
			tb.Schemes = append(tb.Schemes, httpwire.Scheme{Name: "other"})
		}, []string{`scheme "other"`, "Kind"}},
		"a cookie key with no cookie": {func(tb *httpwire.Table) {
			tb.Schemes = append(tb.Schemes, httpwire.Scheme{Name: "session", Kind: httpwire.SchemeAPIKeyCookie})
		}, []string{`scheme "session"`, "Param"}},
		"a header key whose header is no name": {func(tb *httpwire.Table) {
			tb.Schemes = append(tb.Schemes, httpwire.Scheme{Name: "key", Kind: httpwire.SchemeAPIKeyHeader, Param: "x key"})
		}, []string{`scheme "key"`, "Param"}},
		"a certificate with a Param": {func(tb *httpwire.Table) {
			tb.Schemes[1].Param = "X-Cert"
		}, []string{`scheme "host_cert"`, "Param"}},
		"an event's Readers naming a scheme": {func(tb *httpwire.Table) {
			tb.Endpoints = append(tb.Endpoints, httpwire.Endpoint{
				Name: "host.events", Method: http.MethodGet, Path: "/events", Summary: "Stream events", Description: "Stream events.",
				Kind: httpwire.Stream, Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"host_cert"}},
				Events: []httpwire.Event{{Name: "renewed", Data: reflect.TypeFor[job](), Readers: httpwire.Access{Class: httpwire.Session, Schemes: []string{"host_cert"}}}},
			})
		}, []string{`event "renewed"`, "Readers", "Schemes"}},
	} {
		t.Run(name, func(t *testing.T) {
			tb := hostTable(t)
			tc.edit(tb)
			_, err := httpwire.Derive(tb, guardCodes)
			if err == nil {
				t.Fatal("Derive accepted the table")
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("Derive's error %q does not name %s", err, w)
				}
			}
		})
	}
}

// typedSchemes are one scheme of each kind OpenAPI has a type for, as the
// table declares them and as OpenAPI 3.1 section 4.8.27 writes them.
func typedSchemes() ([]httpwire.Scheme, map[string]any) {
	return []httpwire.Scheme{
		{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"},
		{Name: "key", Kind: httpwire.SchemeAPIKeyHeader, Param: "Api-Key"},
		{Name: "bearer", Kind: httpwire.SchemeBearer},
		{Name: "host_cert", Kind: httpwire.SchemeMutualTLS},
	}, map[string]any{
		"session":   map[string]any{"type": "apiKey", "in": "cookie", "name": "sid"},
		"key":       map[string]any{"type": "apiKey", "in": "header", "name": "api-key"},
		"bearer":    map[string]any{"type": "http", "scheme": "Bearer", "description": "An API key."},
		"host_cert": map[string]any{"type": "mutualTLS"},
	}
}

// Derive refuses a table scheme no row accepts, typed or SchemeNone, so
// the document declares exactly the schemes rows use.
func TestDeriveRefusesASchemeNoRowAccepts(t *testing.T) {
	for name, extra := range map[string]httpwire.Scheme{
		"a typed scheme":   {Name: "spare_key", Kind: httpwire.SchemeAPIKeyHeader, Param: "X-Spare"},
		"a SchemeNone one": {Name: "spare_peer", Kind: httpwire.SchemeNone},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			tb.Schemes = append(tb.Schemes, extra)
			if _, err := httpwire.Derive(tb, guardCodes); err == nil || !strings.Contains(err.Error(), "scheme \""+extra.Name+"\" is accepted by no row") {
				t.Errorf("Derive = %v, want the unused scheme %s refused", err, extra.Name)
			}
		})
	}
}
