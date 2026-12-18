package httpwiretest_test

import (
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

const documentDoc = `{"openapi": "3.1.0", "info": {"title": "document fixture", "version": "1"}, "paths": {
  "/openapi.json": {"get": {"operationId": "document.get", "summary": "Read the API document",
    "description": "Answers the OpenAPI document this API checks its requests and answers against.",
    "responses": {"200": {"description": "OK", "content": {"application/json": {"schema": {}}}}}}}}}`

// The document row's answer, on a root table, is within its row's shapes.
func TestContractCoversTheDocumentRow(t *testing.T) {
	d := httpwire.DescriptionAdapter()
	tb := &httpwire.Table{Catalog: newCatalog(t), Adapters: []httpwire.AdapterUse{{
		Adapter: &d, Mount: []string{httpwire.DocumentRow}, Skip: []string{httpwire.ReferenceRow, httpwire.APICatalogRow},
	}}}
	api, err := httpwire.New(described(tb), nil, httpwire.WithSchema([]byte(documentDoc)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cases := []httpwiretest.Case{
		{Row: "document.get", Request: request(t, http.MethodGet, "/openapi.json", "")},
		{Row: "document.get", Request: request(t, http.MethodHead, "/openapi.json", "")},
	}
	r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, cases) })
	for _, s := range r.failures {
		t.Errorf("Contract failed the document row: %s", s)
	}
}
