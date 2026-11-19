package wiregen_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
)

// listRegistry is two GET endpoints taking query lists: listHolders with an
// optional path list and kind list, needPaths with a required path list.
func listRegistry() *testRegistry {
	optional := get("listHolders", "/api/holders")
	optional.Query = wiregen.TypeRef[client.PathsQuery]()
	required := get("needPaths", "/api/needs")
	required.Query = wiregen.TypeRef[client.RequiredPathsQuery]()
	r := newEndpointRegistry(optional, required)
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Kind]()}
	r.OpenAPI = wiregen.OpenAPIInfo{Title: "Lists", Version: "0"}
	return r
}

// queryParams returns the query parameters of the operation at method and
// path of doc, by name.
func queryParams(t *testing.T, doc, method, path string) map[string]any {
	t.Helper()
	params, _ := operation(t, doc, method, path)["parameters"].([]any)
	out := map[string]any{}
	for _, p := range params {
		m, _ := p.(map[string]any)
		if m["in"] == "query" {
			out[m["name"].(string)] = m
		}
	}
	return out
}

// TestRepeatedQueryParameter: a query list field is one array parameter
// whose maxItems is its type's MaxItems, sent once per value (style form,
// explode true), with no minItems, which is the parameter httpwire.New
// matches a list field with (httpwire docs/binder.md "Building the API").
func TestRepeatedQueryParameter(t *testing.T) {
	doc := mustGen(t, listRegistry().openapiFile)
	decode := func(s string) any {
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		name, method, path, param, want string
	}{
		{
			"an optional string list", "get", "/api/holders", "path",
			`{"name":"path","in":"query","required":false,"style":"form","explode":true,
			  "schema":{"type":"array","items":{"type":"string","maxLength":512,"x-max-bytes":512},"maxItems":8}}`,
		},
		{
			"an optional enum list", "get", "/api/holders", "kind",
			`{"name":"kind","in":"query","required":false,"style":"form","explode":true,
			  "schema":{"type":"array","items":{"$ref":"#/components/schemas/Kind"},"maxItems":2}}`,
		},
		{
			"a required list", "get", "/api/needs", "path",
			`{"name":"path","in":"query","required":true,"style":"form","explode":true,
			  "schema":{"type":"array","items":{"type":"string","maxLength":512,"x-max-bytes":512},"maxItems":8}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := queryParams(t, doc, tc.method, tc.path)[tc.param]
			if want := decode(tc.want); !reflect.DeepEqual(got, want) {
				t.Errorf("parameter %s =\n  %v\nwant\n  %v", tc.param, got, want)
			}
		})
	}
	t.Run("a single-value parameter states no style", func(t *testing.T) {
		e := get("listItems", "/api/items")
		e.Query = wiregen.TypeRef[client.ListQuery]()
		r := newEndpointRegistry(e)
		r.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Kind]()}
		r.OpenAPI = wiregen.OpenAPIInfo{Title: "Lists", Version: "0"}
		for name, p := range queryParams(t, mustGen(t, r.openapiFile), "get", "/api/items") {
			m := p.(map[string]any)
			if _, ok := m["style"]; ok {
				t.Errorf("parameter %s has style %v", name, m["style"])
			}
			if _, ok := m["explode"]; ok {
				t.Errorf("parameter %s has explode %v", name, m["explode"])
			}
		}
	})
}

// TestRepeatedQuerySendsEachValue: the client's argument for a query list is
// a readonly array, and request() writes one name=value per element in
// order, percent-encoded, and nothing for an empty or absent list.
func TestRepeatedQuerySendsEachValue(t *testing.T) {
	r := listRegistry()
	out := mustGen(t, r.clientFile)
	for _, want := range []string{
		"export interface ListHoldersArgs {\n  /** Path names a path to match; each value is one parameter. */\n  readonly path?: readonly string[];\n  readonly kind?: readonly Kind[];\n}",
		"export interface NeedPathsArgs {\n  readonly path: readonly string[];\n}",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("client missing %q:\n%s", want, out)
		}
	}
	main := `import { listHoldersEndpoint, needPathsEndpoint } from "./client.gen.ts";
console.log(listHoldersEndpoint.request({ path: ["a/b", "c"] }).path);
console.log(listHoldersEndpoint.request({ path: [] }).path);
console.log(listHoldersEndpoint.request({}).path);
console.log(listHoldersEndpoint.request({ path: ["x"], kind: ["movie", "series"] }).path);
console.log(listHoldersEndpoint.request({ path: ["a b", "é&="] }).path);
console.log(needPathsEndpoint.request({ path: ["only"] }).path);
`
	got := runClient(t, r, main)
	want := []string{
		"/api/holders?path=a%2Fb&path=c",
		"/api/holders",
		"/api/holders",
		"/api/holders?path=x&kind=movie&kind=series",
		"/api/holders?path=a+b&path=%C3%A9%26%3D",
		"/api/needs?path=only",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("request paths =\n  %q\nwant\n  %q", got, want)
	}
}

// TestRepeatedQueryRefusals: a list crosses a URL only as a Query field of a
// slice type with MaxItems of at least 1, not behind a pointer, of one
// URL scalar per element; MaxItems bounds nothing else.
func TestRepeatedQueryRefusals(t *testing.T) {
	query := func(wt wiregen.Type) wiregen.Endpoint {
		e := get("x", "/api/x")
		e.Query = wt
		return e
	}
	cases := []struct {
		name    string
		e       wiregen.Endpoint
		types   []wiregen.Type
		wantErr string
	}{
		{
			"a list with no MaxItems", query(wiregen.TypeRef[client.UnboundListQuery]()), nil,
			"endpoint x Query field UnboundListQuery.Tags is a list with no MaxItems",
		},
		{"a list in Params", func() wiregen.Endpoint {
			e := get("x", "/api/{ids}")
			e.Params = wiregen.TypeRef[client.ListParams]()
			return e
		}(), nil, "endpoint x Params field ListParams.IDs is a list; a path segment holds one value"},
		{
			"a list behind a pointer", query(wiregen.TypeRef[client.PointerListQuery]()), nil,
			"endpoint x Query field PointerListQuery.Path is a list behind a pointer; omitempty makes a query list optional",
		},
		{"MaxItems 0", query(wiregen.TypeRef[client.NoItemsQuery]()), nil, "MaxItems 0 is below 1"},
		{
			"Count beside MaxItems", query(wiregen.TypeRef[client.CountedQuery]()), nil,
			"declares both Count and MaxItems",
		},
		{
			"a list of lists", query(wiregen.TypeRef[client.NestedListQuery]()), nil,
			"endpoint x Query field NestedListQuery.Groups is a list of string[]; a query list's element is a string, number, boolean, enum or time",
		},
		{
			"a list of pointers", query(wiregen.TypeRef[client.PointerElemQuery]()), nil,
			"endpoint x Query field PointerElemQuery.Path is a list of pointers; a query list's element is one value",
		},
		{
			"MaxItems on a scalar", query(wiregen.TypeRef[client.LimitQuery]()), nil,
			"declares MaxItems, which bounds a query list",
		},
		{"a query list type in a request body", wiregen.Endpoint{
			Name: "x", Method: "POST", Path: "/api/x", Kind: wiregen.KindJSON, Request: wiregen.TypeRef[client.PathsBody](),
		}, nil, "PathsBody.Path: is a query list, but a JSON body carries it; a JSON array takes Count"},
		{
			"a query list type in a registered type", get("x", "/api/x"),
			[]wiregen.Type{wiregen.TypeRef[client.PathsBody]()},
			"PathsBody.Path: is a query list, but a JSON body carries it",
		},
		{"a Query type a response also carries", func() wiregen.Endpoint {
			e := query(wiregen.TypeRef[client.PathsQuery]())
			e.Successes = []wiregen.Success{{Response: wiregen.TypeRef[client.PathsQuery]()}}
			return e
		}(), nil, "PathsQuery.Path: is a query list, but a JSON body carries it"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newEndpointRegistry(tc.e)
			r.Types = append(r.Types, tc.types...)
			r.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Kind]()}
			requireGenerateError(t, r, tc.wantErr)
		})
	}
}
