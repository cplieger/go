//go:build integration

package wiregen_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3/testdata/wide"
)

// TestRequestForms: a request may send null for a nil slice or map, which
// encoding/json decodes to nil, and leave out a pointer with no omit option,
// but not send it null, which httpwire's binder refuses,
// so the TS argument types admit what the binder does, and the answer types
// keep what encoding/json writes.
func TestRequestForms(t *testing.T) {
	bodies := []struct{ row, method, path, ts, json string }{
		{"itemsPutEndpoint", http.MethodPost, "/api/items/put", `{ name: "a", tags: null }`, `{"name":"a","tags":null}`},
		{"ordersPlaceEndpoint", http.MethodPost, "/api/orders/place", `{ note: "n", tag: { label: "x" } }`, `{"note":"n","tag":{"label":"x"}}`},
		{"slotsPutEndpoint", http.MethodPost, "/api/slots/put", `null`, `null`},
	}
	r := wideRegistry(t)
	doc := mustGen(t, r.openapiFile)
	api := startAPI(t, wide.Table(), wideBindings(wide.Counter{}), []byte(doc))
	var main strings.Builder
	main.WriteString("import { itemsPutEndpoint, ordersPlaceEndpoint, slotsPutEndpoint } from \"./client.gen.js\";\n")
	main.WriteString("import type { Item } from \"./types.gen.js\";\n")
	// An answer's slice is never null, as the binder answers what
	// encoding/json writes for a non-nil one.
	main.WriteString("const answered: Item = { name: \"a\", tags: [] };\nvoid answered;\n")
	for _, b := range bodies {
		main.WriteString("console.log(" + b.row + ".request({ body: " + b.ts + " }) === undefined ? \"refused\" : \"sent\");\n")
	}
	out := runHTTPWireTS(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": main.String()})
	if want := strings.Repeat("sent\n", len(bodies)); out != want {
		t.Errorf("node printed %q, want %q", out, want)
	}
	for _, b := range bodies {
		t.Run(b.row+" "+b.json, func(t *testing.T) {
			if w := send(t, api, b.method, b.path, b.json); w.Code != http.StatusOK {
				t.Errorf("the binder answered %d %s", w.Code, w.Body)
			}
		})
	}
	t.Run("a pointer member is never null", func(t *testing.T) {
		if w := send(t, api, http.MethodPost, "/api/orders/place", `{"ref":null,"note":"n","tag":{"label":"x"}}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"invalid_body"`) {
			t.Errorf("the binder answered %d %s, want 400 invalid_body", w.Code, w.Body)
		}
		main := "import { ordersPlaceEndpoint } from \"./client.gen.js\";\nordersPlaceEndpoint.request({ body: { ref: null, note: \"n\", tag: { label: \"x\" } } });\n"
		tscRefuses(t, httpwireProject(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": main}), "TS2322")
	})
	t.Run("an answer's types keep what encoding/json writes", func(t *testing.T) {
		main := "import type { Item } from \"./types.gen.js\";\nconst a: Item = { name: \"a\", tags: null };\nvoid a;\n"
		tscRefuses(t, httpwireProject(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": main}), "TS2322")
	})
}
