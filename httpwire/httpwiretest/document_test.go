package httpwiretest_test

import (
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
)

const documentDoc = `{"openapi": "3.1.0", "info": {"title": "document fixture", "version": "1"}, "paths": {
  "/openapi.json": {"get": {"operationId": "meta.document", "summary": "Read the API document",
    "description": "Answers the OpenAPI document this API checks its requests and answers against.",
    "responses": {"200": {"description": "OK", "content": {"application/json": {"schema": {}}}}}}}}}`

// The document row's answer, on a root table, is within its row's shapes.
func TestContractCoversTheDocumentRow(t *testing.T) {
	tb := &httpwire.Table{Catalog: httpwire.NewCatalog(), Endpoints: []httpwire.Endpoint{
		httpwire.DocumentEndpoint("meta.document", httpwire.Access{Class: httpwire.Public}),
	}}
	api, err := httpwire.New(tb, []httpwire.Binding{httpwire.DocumentBinding("meta.document")}, httpwire.WithSchema([]byte(documentDoc)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	cases := []httpwiretest.Case{
		{Row: "meta.document", Request: request(t, http.MethodGet, "/openapi.json", "")},
		{Row: "meta.document", Request: request(t, http.MethodHead, "/openapi.json", "")},
	}
	r := record(t, func(tb testing.TB) { httpwiretest.Contract(tb, api, cases) })
	for _, s := range r.failures {
		t.Errorf("Contract failed the document row: %s", s)
	}
}
