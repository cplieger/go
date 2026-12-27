package wiregen_test

import (
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/openlist"
)

// openListRegistry is a table whose one write sends and answers an open
// enum, and takes one in its query.
func openListRegistry(t *testing.T) *testRegistry {
	t.Helper()
	return openListRegistryOf(t, reflect.TypeFor[openlist.Run]())
}

// openListRegistryOf is openListRegistry's table with the body req.
func openListRegistryOf(t *testing.T, req reflect.Type) *testRegistry {
	t.Helper()
	d := docTable(t, reflect.TypeFor[openlist.Run](), "Write the doc.", func(ep *httpwire.Endpoint) {
		ep.Name, ep.Method, ep.Path = "docs.put", http.MethodPost, "/docs/put"
		ep.Request, ep.Query = req, reflect.TypeFor[openlist.Asked]()
	})
	r := tableRegistry(t, d)
	r.Enums = append(r.Enums, wiregen.StringEnum[openlist.Why]())
	return r
}

// An answer's type takes any text beside the listed values, and a request's
// the listed values alone.
func TestAnOpenListInTheClientsTypes(t *testing.T) {
	r := openListRegistry(t)
	types := mustGen(t, r.typesFile)
	for _, want := range []string{
		`export type WhyListed = "stopped" | "failed";`,
		"export type Why = WhyListed | (string & {});",
		"  why: Why;",
		"  why: WhyListed;",
		"  past: WhyListed[] | null;",
		"  maybe?: WhyListed;",
		"  known: WhyListed[];",
		`  Why: ["stopped", "failed"],`,
	} {
		if !strings.Contains(types, want) {
			t.Errorf("the types lack %q:\n%s", want, types)
		}
	}
	if client := mustGen(t, r.clientFile); !strings.Contains(client, "why?: WhyListed;") {
		t.Errorf("the query's argument is no listed value:\n%s", client)
	}
	if arbs := mustGen(t, r.arbitrariesFile); !strings.Contains(arbs, `fc.constantFrom("stopped", "failed", "z")`) {
		t.Errorf("no arbitrary draws a value the list lacks:\n%s", arbs)
	}
}

// The document marks the list open where an answer carries it and closed
// where a request does.
func TestAnOpenListInTheDocument(t *testing.T) {
	doc := decodeDoc(t, mustGen(t, openListRegistry(t).openapiFile))
	schemas := obj(obj(doc["components"])["schemas"])
	open := jsonOf(t, map[string]any{"type": "string", "x-extensible-enum": []string{"stopped", "failed"}, "maxLength": 12, "x-max-bytes": 12, "x-min-bytes": 1})
	if got := jsonOf(t, schemas["Why"]); got != open {
		t.Errorf("Why = %s, want %s", got, open)
	}
	closed := jsonOf(t, map[string]any{"type": "string", "enum": []string{"stopped", "failed"}})
	if got := jsonOf(t, obj(obj(schemas["RunInput"])["properties"])["why"]); got != closed {
		t.Errorf("the request's why = %s, want %s", got, closed)
	}
	if got := jsonOf(t, obj(obj(schemas["Run"])["properties"])["why"]); got != jsonOf(t, map[string]any{"$ref": "#/components/schemas/Why"}) {
		t.Errorf("the answer's why = %s, want a reference to Why", got)
	}
	root := t.TempDir()
	page := filepath.Join(root, "api-reference.md")
	err := openListRegistry(t).Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(root, "openapi.json")),
		wiregen.WithReferenceFiles(filepath.Join(root, "api-reference.html"), page))
	if err != nil {
		t.Fatal(err)
	}
	if md, err := os.ReadFile(page); err != nil || !strings.Contains(string(md), "or a value a later version adds") {
		t.Errorf("the reference page does not say that the list may grow (%v)", err)
	}
}
