package httpwiretest_test

import (
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

const documentDoc = `{"openapi": "3.1.0", "info": {"title": "document fixture", "version": "1"}, "paths": {
  "/openapi.json": {"get": {"operationId": "document.get", "summary": "Read the API document",
    "description": "Answers this API's committed OpenAPI document.",
    "responses": {"200": {"description": "OK", "content": {"application/json": {"schema": {}}}}}}}}}`

// The document's and the version's answers, on a root table, are within
// their rows' shapes.
func TestContractCoversTheDescriptionRows(t *testing.T) {
	d := httpwire.DescriptionAdapter()
	tb := &httpwire.Table{Catalog: newCatalog(t), Adapters: []httpwire.AdapterUse{{
		Adapter: &d, Mount: []string{httpwire.DocumentRow, httpwire.VersionRow}, Skip: []string{httpwire.ReferenceRow, httpwire.APICatalogRow},
	}}}
	api, err := httpwire.New(described(tb), nil, httpwire.WithSchema([]byte(documentDoc)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cases := []httpwiretest.Case{
		{Row: "document.get", Request: request(t, http.MethodGet, "/openapi.json", "")},
		{Row: "document.get", Request: request(t, http.MethodHead, "/openapi.json", "")},
		{Row: "document.version", Request: request(t, http.MethodGet, "/version", "")},
	}
	r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, cases) })
	for _, s := range r.failures {
		t.Errorf("Contract failed a description row: %s", s)
	}
}
