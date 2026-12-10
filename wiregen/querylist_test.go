package wiregen_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
)

// listRegistry is two GET endpoints taking query lists: listHolders with an
// optional path list and kind list, needPaths with a required path list.
func listRegistry(t testing.TB) *testRegistry {
	optional := get("listHolders", "/api/holders")
	optional.Query = typ[client.PathsQuery]()
	required := get("needPaths", "/api/needs")
	required.Query = typ[client.RequiredPathsQuery]()
	r := newEndpointRegistry(t, optional, required)
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Genre]()}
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
// whose minItems and maxItems are its type's Count, sent once per value
// (style form, explode true), which is the parameter httpwire.New
// matches a list field with (httpwire docs/binder.md "Building the API").
func TestRepeatedQueryParameter(t *testing.T) {
	doc := mustGen(t, listRegistry(t).openapiFile)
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
			  "schema":{"type":"array","items":{"type":"string","maxLength":512,"x-max-bytes":512},"maxItems":8,"minItems":1}}`,
		},
		{
			"an optional enum list", "get", "/api/holders", "kind",
			`{"name":"kind","in":"query","required":false,"style":"form","explode":true,
			  "schema":{"type":"array","items":{"$ref":"#/components/schemas/Genre"},"maxItems":2,"minItems":1}}`,
		},
		{
			"a required list", "get", "/api/needs", "path",
			`{"name":"path","in":"query","required":true,"style":"form","explode":true,
			  "schema":{"type":"array","items":{"type":"string","maxLength":512,"x-max-bytes":512},"maxItems":8,"minItems":1}}`,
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
		e.Query = typ[client.ListQuery]()
		r := newEndpointRegistry(t, e)
		r.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Genre]()}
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
	r := listRegistry(t)
	out := mustGen(t, r.clientFile)
	for _, want := range []string{
		"export interface ListHoldersArgs {\n  /** Path names a path to match; each value is one parameter. */\n  readonly path?: readonly string[];\n  readonly kind?: readonly Genre[];\n}",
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

// TestQueryListCountCheckedBeforeSend: request() holds a present query
// list to its type's Count and sends nothing outside it, as the binder
// would refuse it; an optional list left empty sends nothing and is not
// counted, as the binder counts no absent list.
func TestQueryListCountCheckedBeforeSend(t *testing.T) {
	r := listRegistry(t)
	main := `import { listHoldersEndpoint, needPathsEndpoint } from "./client.gen.ts";
console.log(listHoldersEndpoint.request({ path: ["1", "2", "3", "4", "5", "6", "7", "8", "9"] }) === undefined);
console.log(listHoldersEndpoint.request({ kind: ["movie", "series", "movie"] }) === undefined);
console.log(listHoldersEndpoint.request({ path: [] }) === undefined);
console.log(needPathsEndpoint.request({ path: [] }) === undefined);
console.log(needPathsEndpoint.request({ path: ["1", "2", "3", "4", "5", "6", "7", "8"] }) === undefined);
`
	got := runClient(t, r, main)
	if want := []string{"true", "true", "false", "true", "false"}; !reflect.DeepEqual(got, want) {
		t.Errorf("refused = %q, want %q (too long, too long, empty optional sent, empty required refused, at the top sent)", got, want)
	}
}

// TestRepeatedQueryRefusals: a list crosses a URL only as a Query field of a
// slice type with a Count, not behind a pointer, of one URL scalar per
// element; Count bounds nothing but a slice.
// TestCountedListInABody: one Count bounds a list in a query and in a JSON
// body alike, so a Query type a response also carries generates.
func TestCountedListInABody(t *testing.T) {
	e := get("x", "/api/x")
	e.Query = typ[client.PathsQuery]()
	e.Response = typ[client.PathsQuery]()
	r := newEndpointRegistry(t, e)
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Genre]()}
	doc := mustGen(t, r.openapiFile)
	if got, want := prop(t, component(t, doc, "PathsQuery"), "path"), `{"items":{"maxLength":512,"type":"string","x-max-bytes":512},"maxItems":8,"minItems":1,"type":"array"}`; got != want {
		t.Errorf("path schema = %s, want %s", got, want)
	}
}

func TestRepeatedQueryRefusals(t *testing.T) {
	query := func(wt reflect.Type) httpwire.Endpoint {
		e := get("x", "/api/x")
		e.Query = wt
		return e
	}
	cases := []struct {
		name    string
		e       httpwire.Endpoint
		types   []wiregen.Type
		wantErr string
	}{
		{
			"a list with no Count", query(typ[client.UnboundListQuery]()), nil,
			"endpoint x Query field UnboundListQuery.Tags is a list with no Count",
		},
		{"a list in Params", func() httpwire.Endpoint {
			e := get("x", "/api/{ids}")
			e.Params = typ[client.ListParams]()
			return e
		}(), nil, "endpoint x Params field ListParams.IDs is a list; a path segment holds one value"},
		{
			"a list behind a pointer", query(typ[client.PointerListQuery]()), nil,
			"endpoint x Query field PointerListQuery.Path is a list behind a pointer; omitempty makes a query list optional",
		},
		{"Count ending at 0", query(typ[client.NoItemsQuery]()), nil, "Count 0 to 0 is not 0 <= lo <= hi with hi >= 1"},
		{
			"a list of lists", query(typ[client.NestedListQuery]()), nil,
			"endpoint x Query field NestedListQuery.Groups is a list of string[]; a query list's element is a string, number, boolean, enum or time",
		},
		{
			"a list of pointers", query(typ[client.PointerElemQuery]()), nil,
			"endpoint x Query field PointerElemQuery.Path is a list of pointers; a query list's element is one value",
		},
		{
			"Count on a scalar", query(typ[client.LimitQuery]()), nil,
			"declares Count, which bounds a slice type",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newEndpointRegistry(t, tc.e)
			r.Types = append(r.Types, tc.types...)
			r.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Genre]()}
			requireGenerateError(t, r, tc.wantErr)
		})
	}
}
