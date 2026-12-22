package wiregen_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
	"github.com/cplieger/go/wiregen/v3/testdata/openapi"
)

// A list type declaring Set() bool (true) is a set: its schema states uniqueItems, the decoder refuses a repeated item and
// the arbitraries draw distinct ones. An ordered list states none of them.
func TestSetList(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[openapi.Tagged]()}
	r.OpenAPI = wiregen.OpenAPIInfo{Title: "t", Version: "0"}
	doc := mustGen(t, r.openapiFile)
	t.Run("schema", func(t *testing.T) {
		tagged := component(t, doc, "Tagged")
		for name, want := range map[string]string{
			"tags":  `{"items":{"maxLength":510,"type":"string","x-max-bytes":510},"maxItems":3,"minItems":1,"type":"array","uniqueItems":true}`,
			"order": `{"items":{"maxLength":510,"type":"string","x-max-bytes":510},"maxItems":3,"minItems":1,"type":"array"}`,
		} {
			if got := prop(t, tagged, name); got != want {
				t.Errorf("%s schema = %s, want %s", name, got, want)
			}
		}
	})
	t.Run("arbitraries", func(t *testing.T) {
		out := mustGen(t, r.arbitrariesFile)
		for _, want := range []string{"tags: fc.tuple(fc.integer(", "distinctItems(k, drawn, (r) => utf8Unrank(0, r))", "order: fc.array("} {
			if !strings.Contains(out, want) {
				t.Errorf("arbitraries missing %q:\n%s", want, out)
			}
		}
	})
	t.Run("decoder", func(t *testing.T) {
		cases := []struct{ name, body, want string }{
			{"distinct tags", `{"tags":["a","b"],"order":["a"]}`, "ok"},
			{"a repeated tag", `{"tags":["a","b","a"],"order":["a"]}`, "tags[2]: repeats an earlier item of a set"},
			{"a repeated order item", `{"tags":["a"],"order":["a","a"]}`, "ok"},
		}
		bodies := make([]string, 0, len(cases))
		for _, c := range cases {
			bodies = append(bodies, c.body)
		}
		got := decodeVerdicts(t, r, "decodeTagged", bodies)
		for i, c := range cases {
			if ok := c.want == "ok"; ok && got[i] != "ok" || !ok && !strings.Contains(got[i], c.want) {
				t.Errorf("%s: verdict %q, want %q", c.name, got[i], c.want)
			}
		}
	})
	t.Run("query parameter", func(t *testing.T) {
		e := get("genres.get", "/api/genres")
		e.Query = typ[client.GenreSetQuery]()
		q := newEndpointRegistry(t, e)
		q.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Genre]()}
		schema, _ := queryParams(t, mustGen(t, q.openapiFile), "get", "/api/genres")["kind"].(map[string]any)["schema"].(map[string]any)
		if schema["uniqueItems"] != true {
			t.Errorf("kind schema %v, want uniqueItems true", schema)
		}
	})
}
