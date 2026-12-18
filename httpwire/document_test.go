package httpwire_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// documentDoc is a document for documentTable under prefix, its layout
// uneven on purpose so a re-encoded answer would not be byte-equal.
func documentDoc(prefix string) []byte {
	return fmt.Appendf(nil, `{"openapi": "3.1.0",
  "info": {"title": "document fixture",   "version": "1"},
  "paths": {
    %[1]q: {"get": {"operationId": "health.get", "summary": "Read the health", "description": "Answers ok while the server runs.",
      "responses": {"200": {"description": "OK", "content": {"text/plain": {"schema": {}}}}}}},
    %[2]q: {"get": {"operationId": "document.get", "summary": "Read the API document",
      "description": "Answers the OpenAPI document this API checks its requests and answers against.",
      "responses": {"200": {"description": "OK", "content": {"application/json": {"schema": {}}}}}}}
  }
}
`, prefix+"/healthz", prefix+"/openapi.json")
}

// documentTable holds a health row and mounts the document row under
// prefix.
func documentTable(prefix string) *httpwire.Table {
	return &httpwire.Table{Prefix: prefix, Catalog: builtins, Endpoints: []httpwire.Endpoint{
		{
			Name: "health.get", Method: http.MethodGet, Path: "/healthz", Summary: "Read the health",
			Description: "Answers ok while the server runs.", Kind: httpwire.Raw, ContentTypes: []string{"text/plain"}, Access: public,
		},
	}, Adapters: []httpwire.AdapterUse{descriptionUse(httpwire.DocumentRow)}}
}

// descriptionUse lists a fresh DescriptionAdapter, mounting rows and
// skipping its others.
func descriptionUse(rows ...string) httpwire.AdapterUse {
	d := httpwire.DescriptionAdapter()
	var skip []string
	for _, ep := range d.Endpoints {
		if !slices.Contains(rows, ep.Name) {
			skip = append(skip, ep.Name)
		}
	}
	return httpwire.AdapterUse{Adapter: &d, Mount: rows, Skip: skip}
}

// descriptionRow is the mounted description row named name of tb's first
// adapter, for a test to edit.
func descriptionRow(t *testing.T, tb *httpwire.Table, name string) *httpwire.Endpoint {
	t.Helper()
	eps := tb.Adapters[0].Adapter.Endpoints
	i := slices.IndexFunc(eps, func(ep httpwire.Endpoint) bool { return ep.Name == name })
	if i < 0 {
		t.Fatalf("no description row %q", name)
	}
	return &eps[i]
}

func documentBindings() []httpwire.Binding {
	return []httpwire.Binding{
		bindHandler("health.get", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "ok")
		})),
	}
}

func documentAPI(t *testing.T, prefix string, doc []byte) *httpwire.API {
	t.Helper()
	api, err := httpwire.New(described(documentTable(prefix)), documentBindings(), httpwire.WithSchema(doc))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

// A table with an empty Prefix serves its rows at the root, and another
// API's table does not see them.
func TestRootTable(t *testing.T) {
	if _, err := httpwire.Derive(described(documentTable("")), nil); err != nil {
		t.Fatalf("Derive of a root table: %v", err)
	}
	root := documentAPI(t, "", documentDoc(""))
	if rec := serve(root, http.MethodGet, "/healthz", ""); rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Errorf("GET /healthz on the root table = %d %q, want 200 ok", rec.Code, rec.Body)
	}
	other, err := httpwire.New(described(prefixTable()), prefixBindings(), httpwire.WithSchema(prefixDoc(t)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if rec := serve(other, http.MethodGet, "/healthz", ""); rec.Code != http.StatusNotFound {
		t.Errorf("GET /healthz on another API = %d, want 404", rec.Code)
	}
	if rec := serve(root, http.MethodGet, "/api/notes", ""); rec.Code != http.StatusNotFound {
		t.Errorf("GET /api/notes, the other table's row, on the root table = %d, want 404", rec.Code)
	}
}

// The document row answers exactly WithSchema's bytes at /openapi.json under
// its table's Prefix.
func TestDocumentRowBytes(t *testing.T) {
	for _, tc := range []struct{ prefix, path, other string }{
		{"", "/openapi.json", "/api/openapi.json"},
		{"/api", "/api/openapi.json", "/openapi.json"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			doc := documentDoc(tc.prefix)
			want := bytes.Clone(doc)
			api := documentAPI(t, tc.prefix, doc)
			doc[0] = ' ' // the caller's slice changing after New
			rec := serve(api, http.MethodGet, tc.path, "")
			if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), want) {
				t.Errorf("GET %s = %d %q, want 200 and WithSchema's bytes", tc.path, rec.Code, rec.Body)
			}
			for name, v := range map[string]string{"Content-Type": "application/json", "Cache-Control": "no-store"} {
				if got := rec.Header().Get(name); got != v {
					t.Errorf("GET %s: %s %q, want %q", tc.path, name, got, v)
				}
			}
			if rec := serve(api, http.MethodGet, tc.other, ""); rec.Code != http.StatusNotFound {
				t.Errorf("GET %s = %d, want 404", tc.other, rec.Code)
			}
		})
	}
}

// The document row, edited to another shape, is refused: its binding
// serves only the shape DescriptionAdapter writes.
func TestTheDocumentRowRefusesOtherShapes(t *testing.T) {
	for name, edit := range map[string]func(*httpwire.Endpoint){
		"a JSON row":      func(ep *httpwire.Endpoint) { ep.Kind, ep.ContentTypes = httpwire.JSON, nil },
		"a text row":      func(ep *httpwire.Endpoint) { ep.ContentTypes = []string{"text/plain"} },
		"two media types": func(ep *httpwire.Endpoint) { ep.ContentTypes = append(ep.ContentTypes, "text/plain") },
		"a 201":           func(ep *httpwire.Endpoint) { ep.Status = http.StatusCreated },
		"another path":    func(ep *httpwire.Endpoint) { ep.Path = "/spec.json" },
	} {
		t.Run(name, func(t *testing.T) {
			tb := documentTable("")
			edit(descriptionRow(t, tb, httpwire.DocumentRow))
			_, err := httpwire.New(described(tb), documentBindings(), httpwire.WithSchema(documentDoc("")))
			want := `row "document.get" serves the API document, which only a Raw GET row at /openapi.json answering application/json at 200 alone, not Conditional, serves`
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("New = %v, want %q", err, want)
			}
		})
	}
}
