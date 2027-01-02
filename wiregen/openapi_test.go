package wiregen_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/openapi"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// docURL is where the tests load the emitted document from.
const docURL = "file:///openapi.json"

// fullReg is a registry using every part of the document: each kind, params,
// query, header parameters, errors, security, events, a union, enums, bounds
// and a mapping, with extra rows beside its own.
func fullReg(t testing.TB, extra ...httpwire.Endpoint) *testRegistry {
	params := typ[openapi.ItemParams]()
	tick := []httpwire.Event{{Name: "tick", Data: typ[openapi.Tick]()}}
	rows := []httpwire.Endpoint{
		{
			Name: "items.get", Method: "GET", Path: "/api/items/{id}", Params: params, Response: typ[openapi.Detail](),
			Summary: "Read an item.", Description: "The whole row.",
			Access: httpwire.Access{Class: httpwire.Scoped, Scope: "items_read", Schemes: []string{table.SchemeSession, table.SchemeKey}},
			Codes:  []errcode.Code{"item_unknown", "removed"},
		},
		{Name: "list.items", Method: "GET", Path: "/api/items", Query: typ[openapi.ListQuery](), Response: typ[[]openapi.Item]()},
		{
			Name: "create.item", Method: "POST", Path: "/api/create/item", Request: typ[openapi.Create](), Status: 202, Response: typ[openapi.Item](),
		},
		{Name: "items.delete", Method: "DELETE", Path: "/api/items/{id}", Params: params},
		{Name: "items.retime", Method: "POST", Path: "/api/items/{id}/retime", Params: params, Request: typ[openapi.Retime](), Response: typ[openapi.Stamped]()},
		{Name: "items.poster", Method: "GET", Path: "/api/items/{id}/poster", Kind: httpwire.Raw, Params: params, ContentTypes: []string{"image/jpeg"}},
		{Name: "events.stream", Method: "GET", Path: "/api/events", Kind: httpwire.Stream, Events: tick},
		{Name: "session.sign_in", Method: "GET", Path: "/api/sign-in", Kind: httpwire.Redirect, Status: 303},
		{
			Name: "users.register", Method: "POST", Path: "/api/register", Status: 201, Response: typ[openapi.Item](),
			Successes: []httpwire.Success{{Status: 200, Response: typ[openapi.Item]()}},
		},
		{Name: "tick.wait", Method: "POST", Path: "/api/tick/wait", Response: typ[openapi.Tick](), Successes: []httpwire.Success{{Status: 204}}},
		{
			Name: "items.batch", Method: "POST", Path: "/api/batch", Response: typ[[]openapi.Item](),
			Successes: []httpwire.Success{{Status: 202, Response: typ[[]openapi.Item]()}},
		},
		{
			Name: "items.thumb", Method: "GET", Path: "/api/items/{id}/thumb", Kind: httpwire.Raw, Params: params, ContentTypes: []string{"image/png"},
			Successes: []httpwire.Success{{Status: 204}},
		},
		{Name: "events.feed", Method: "GET", Path: "/api/feed", Kind: httpwire.Stream, Events: tick, Successes: []httpwire.Success{{Status: 204}}},
		{Name: "session.sign_out", Method: "GET", Path: "/api/sign-out", Kind: httpwire.Redirect, Status: 303, Successes: []httpwire.Success{{Status: 307}}},
		{Name: "ping.send", Method: "POST", Path: "/api/ping/send", Successes: []httpwire.Success{{Status: 200, Response: typ[openapi.Item]()}}},
	}
	r := newEndpointRegistry(t, append(rows, extra...)...)
	r.Types = []wiregen.Type{
		wiregen.TypeRef[openapi.Item](), wiregen.TypeRef[openapi.Shared](),
		wiregen.TypeRef[openapi.Detail](), wiregen.TypeRef[openapi.Create](),
	}
	r.Enums = []wiregen.EnumRef{wiregen.TextEnum[openapi.Level](), wiregen.StringEnum[openapi.ShiftKind]()}
	r.Unions = []wiregen.Union{{
		Type: wiregen.TypeRef[openapi.Shift](), Tag: "kind",
		Cases: map[string][]string{"none": {}, "shift": {"ms"}},
	}}
	r.OpenAPI.Title, r.OpenAPI.Description = "Fixture API", "The fixture."
	return r
}

// compiled compiles the schema at ref in doc, the emitted document.
func compiled(t testing.TB, doc, ref string) *jsonschema.Schema {
	t.Helper()
	v, err := jsonschema.UnmarshalJSON(strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(docURL, v); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile(docURL + ref)
	if err != nil {
		t.Fatalf("compile %s: %v", ref, err)
	}
	return s
}

// validates returns why the JSON body fails s, or nil.
func validates(t testing.TB, s *jsonschema.Schema, body string) error {
	t.Helper()
	return s.Validate(instance(t, body))
}

// instance decodes body as jsonschema reads an instance.
func instance(t testing.TB, body string) any {
	t.Helper()
	v, err := jsonschema.UnmarshalJSON(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// mustJSON encodes v as encoding/json does.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestOpenAPIDocumentValidatesAgainstOAS31(t *testing.T) {
	doc := mustGen(t, fullReg(t).openapiFile)
	oas, err := os.ReadFile(filepath.Join("testdata", "openapi", "oas-3.1-schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	ov, err := jsonschema.UnmarshalJSON(bytes.NewReader(oas))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	const oasURL = "https://spec.openapis.org/oas/3.1/schema/2022-10-07"
	if err := c.AddResource(oasURL, ov); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile(oasURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := validates(t, s, doc); err != nil {
		t.Errorf("document fails the OAS 3.1 schema: %v\n%s", err, doc)
	}
	var d struct {
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		t.Fatal(err)
	}
	for name := range d.Components.Schemas {
		compiled(t, doc, "#/components/schemas/"+name) // a 2020-12 schema, checked by its metaschema
	}
}

// TestOpenAPIComponents pins which components exist: each type in the
// directions it crosses, the request form suffixed Input where a type crosses
// both ways and the two differ.
func TestOpenAPIComponents(t *testing.T) {
	doc := mustGen(t, fullReg(t).openapiFile)
	got := componentNames(t, doc)
	want := []string{
		"Create", "Detail", "Envelope", "EnvelopeField", "EnvelopeRange", "Item", "ItemInput", "Level", "RangeUnit", "Retime",
		"Shared", "SharedInput", "Shift", "Shift.none", "Shift.shift", "ShiftKind", "Stamped", "Tick", "Upstream",
	}
	if !slices.Equal(got, want) {
		t.Errorf("components = %v, want %v", got, want)
	}
	if lv := component(t, doc, "Level"); mustJSON(t, lv) != `{"enum":["low","high"],"type":"string"}` {
		t.Errorf("Level = %v, want exactly the named members", lv)
	}
	t.Run("a type no endpoint reaches keeps its response form", func(t *testing.T) {
		if got := componentNames(t, mustGen(t, boundsReg().openapiFile)); !slices.Equal(got, []string{"Coded", "Create", "Item", "Level", "Shared"}) {
			t.Errorf("components = %v, want the response forms only", got)
		}
	})
	t.Run("a later success's body is documented when its type is also a parameters type", func(t *testing.T) {
		r := fullReg(t, httpwire.Endpoint{
			Name: "items.touch", Method: "POST", Path: "/api/items/{id}/touch", Params: typ[openapi.ItemParams](), Status: http.StatusAccepted, Response: typ[openapi.ItemParams](),
		})
		doc := mustGen(t, r.openapiFile)
		if !slices.Contains(componentNames(t, doc), "ItemParams") {
			t.Errorf("components = %v, want ItemParams among them", componentNames(t, doc))
		}
		want := `{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/ItemParams"}}},"description":"Accepted",` + statusHeadersJSON + `}`
		if got := mustJSON(t, operation(t, doc, "post", "/api/items/{id}/touch")["responses"].(map[string]any)["202"]); got != want {
			t.Errorf("202 = %s\nwant %s", got, want)
		}
	})
}

// componentNames returns doc's component schema names, sorted.
func componentNames(t *testing.T, doc string) []string {
	t.Helper()
	var d struct {
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		t.Fatal(err)
	}
	var names []string
	for name := range d.Components.Schemas {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// TestNullabilityByDirection holds the schemas to encoding/json in each
// direction, validating what the encoder writes and the decoder admits.
func TestNullabilityByDirection(t *testing.T) {
	doc := mustGen(t, fullReg(t).openapiFile)
	detail := compiled(t, doc, "#/components/schemas/Detail")
	create := compiled(t, doc, "#/components/schemas/Create")
	full := openapi.Detail{Level: openapi.LevelHigh, Raw: json.RawMessage(`{"a":1}`)}
	validCreate := map[string]any{"labels": map[string]string{}, "files": []string{"a"}, "shared": map[string]any{}, "limit": 1, "level": "low"}
	with := func(k string, v any) string {
		m := maps.Clone(validCreate)
		m[k] = v
		return mustJSON(t, m)
	}
	t.Run("a response nil pointer is required and null", func(t *testing.T) {
		if err := validates(t, detail, mustJSON(t, full)); err != nil {
			t.Errorf("the encoding of a zero Detail fails: %v", err)
		}
		if !slices.Contains(component(t, doc, "Detail")["required"].([]any), any("item")) {
			t.Error("Detail.item is not required, but the encoder always writes it")
		}
		if err := validates(t, detail, strings.Replace(mustJSON(t, full), `"item":null,`, "", 1)); err == nil {
			t.Error("a Detail without item validates")
		}
	})
	t.Run("a request pointer is optional", func(t *testing.T) {
		if err := validates(t, create, mustJSON(t, validCreate)); err != nil {
			t.Errorf("a Create without item fails: %v", err)
		}
	})
	// httpwire's binder refuses null on a pointer request member, so the
	// request form leaves it out instead.
	t.Run("a request pointer is not nullable", func(t *testing.T) {
		for k, v := range map[string]any{"item": nil, "shared": map[string]any{"hint": nil}} {
			if err := validates(t, create, with(k, v)); err == nil {
				t.Errorf("%s validates", with(k, v))
			}
		}
	})
	t.Run("a response slice is null or empty", func(t *testing.T) {
		empty := full
		empty.Items = []openapi.Item{}
		for _, v := range []openapi.Detail{full, empty} {
			if err := validates(t, detail, mustJSON(t, v)); err != nil {
				t.Errorf("%s fails: %v", mustJSON(t, v), err)
			}
		}
	})
	t.Run("an array response admits the null a nil slice is written as", func(t *testing.T) {
		list := compiled(t, doc, "#/paths/~1api~1items/get/responses/200/content/application~1json/schema")
		var none []openapi.Item
		for _, v := range [][]openapi.Item{none, {}, {{Name: "n", ID: 1}}} {
			if err := validates(t, list, mustJSON(t, v)); err != nil {
				t.Errorf("%s fails the listItems response: %v", mustJSON(t, v), err)
			}
		}
	})
	t.Run("a request slice with a lower Count bound refuses null", func(t *testing.T) {
		if err := validates(t, create, with("files", nil)); err == nil {
			t.Error(`{"files": null} validates`)
		}
		sent := maps.Clone(validCreate)
		sent["item"], sent["files"], sent["shared"] = nil, nil, map[string]any{"hint": nil}
		if got := decodeVerdicts(t, boundsReg(), "decodeCreate", []string{mustJSON(t, sent)}); !strings.Contains(got[0], "expected array, got null") {
			t.Errorf("the generated validator answered %q to null files", got[0])
		}
	})
	t.Run("a request map is nullable", func(t *testing.T) {
		if err := validates(t, create, with("labels", nil)); err != nil {
			t.Errorf(`{"labels": null} fails: %v`, err)
		}
	})
	t.Run("a omitempty response field is not nullable", func(t *testing.T) {
		if err := validates(t, detail, strings.Replace(mustJSON(t, full), `"item":null`, `"item":null,"note":null`, 1)); err == nil {
			t.Error("a null note validates, but the encoder omits a nil one")
		}
	})
	t.Run("differing schemas get an Input component", func(t *testing.T) {
		shared, input := component(t, doc, "Shared"), component(t, doc, "SharedInput")
		if !slices.Contains(shared["required"].([]any), any("hint")) || input["required"] != nil {
			t.Errorf("Shared required %v, SharedInput required %v; want hint only in the response form", shared["required"], input["required"])
		}
		if got := prop(t, component(t, doc, "Create"), "shared"); got != `{"$ref":"#/components/schemas/SharedInput"}` {
			t.Errorf("Create.shared = %s, want the Input form", got)
		}
	})
}

func TestUnionDiscriminator(t *testing.T) {
	doc := mustGen(t, fullReg(t).openapiFile)
	if got, want := mustJSON(t, component(t, doc, "Shift")), `{"discriminator":{"mapping":{"none":"#/components/schemas/Shift.none","shift":"#/components/schemas/Shift.shift"},"propertyName":"kind"},"oneOf":[{"$ref":"#/components/schemas/Shift.none"},{"$ref":"#/components/schemas/Shift.shift"}]}`; got != want {
		t.Errorf("Shift = %s, want %s", got, want)
	}
	s := compiled(t, doc, "#/components/schemas/Shift")
	for body, ok := range map[string]bool{
		`{"kind":"none"}`:           true,
		`{"kind":"shift","ms":3}`:   true,
		`{"kind":"shift"}`:          true,
		`{"kind":"none","ms":3}`:    false,
		`{"kind":"other"}`:          false,
		`{"ms":3}`:                  false,
		`{"kind":"shift","x":1}`:    false,
		`{"kind":"shift","ms":"3"}`: false,
	} {
		if err := validates(t, s, body); (err == nil) != ok {
			t.Errorf("%s: valid = %v, want %v (%v)", body, err == nil, ok, err)
		}
	}
}

// operation returns the operation at method and path of doc.
func operation(t *testing.T, doc, method, path string) map[string]any {
	t.Helper()
	var d struct {
		Paths map[string]map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		t.Fatal(err)
	}
	op, ok := d.Paths[path][method]
	if !ok {
		t.Fatalf("no %s %s in:\n%s", method, path, doc)
	}
	return op
}

// TestSecurityFromAccess: a row's admission class gives its security, one
// alternative per scheme it admits, over the table's declared schemes.
func TestSecurityFromAccess(t *testing.T) {
	doc := mustGen(t, fullReg(t).openapiFile)
	get := operation(t, doc, "get", "/api/items/{id}")
	if got := mustJSON(t, get["security"]); got != `[{"session":["items_read"]},{"key":["items_read"]}]` {
		t.Errorf("a Scoped row's security = %s", got)
	}
	if got := mustJSON(t, get["x-access"]); got != `{"class":"scoped","scope":"items_read"}` {
		t.Errorf("a Scoped row's x-access = %s", got)
	}
	if got := mustJSON(t, operation(t, doc, "get", "/api/items")["security"]); got != `[]` {
		t.Errorf("a public operation's security = %s, want []", got)
	}
	var d struct {
		Components struct {
			SecuritySchemes map[string]any `json:"securitySchemes"`
		} `json:"components"`
	}
	if err := json.Unmarshal([]byte(doc), &d); err != nil {
		t.Fatal(err)
	}
	if got := mustJSON(t, d.Components.SecuritySchemes); got != `{"key":{"scheme":"bearer","type":"http"},"session":{"in":"cookie","name":"fixture_session","type":"apiKey"}}` {
		t.Errorf("securitySchemes = %s", got)
	}
}

// successesOf is a responses object's success entries, below 400.
func successesOf(v any) map[string]any {
	out := map[string]any{}
	for st, r := range v.(map[string]any) {
		if st < "400" {
			out[st] = r
		}
	}
	return out
}

// statusHeadersJSON is a JSON success's headers: Location and ETag, each
// optional, as httpwire's Status[T] may set them.
const statusHeadersJSON = `"headers":{"ETag":{"schema":{"type":"string"}},"Location":{"schema":{"format":"uri-reference","type":"string"}}}`

func TestOpenAPIOperations(t *testing.T) {
	doc := mustGen(t, fullReg(t).openapiFile)
	for _, tc := range []struct {
		name, method, path, key, want string
	}{
		{"path and header parameters", "post", "/api/items/{id}/retime", "parameters", `[{"in":"path","name":"id","required":true,"schema":{"maximum":9007199254740991,"minimum":-9007199254740991,"type":"integer"}},{"in":"header","name":"Wire-Version","required":false,"schema":{"maxLength":13,"minLength":3,"pattern":"^[1-9][0-9]{0,5}\\.(?:0|[1-9][0-9]{0,5})$","type":"string"}},{"description":"The account the request was built for, as an RFC 9651 String: the Account-Hint of the answer the screen was built from, \"\" signed out. Required on a write by a signed-in session; a write with no principal may omit it. A request authenticated by anything but a session must omit it. A malformed value, or one naming another account, is refused account_mismatch.","in":"header","name":"Account-Expect","required":false,"schema":{"minLength":2,"pattern":"^[\\x20-\\x7E]*$","type":"string"}}]`},
		{"query parameters", "get", "/api/items", "parameters", `[{"in":"query","name":"limit","required":false,"schema":{"maximum":500,"minimum":1,"type":"integer"}},{"in":"query","name":"cursor","required":true,"schema":{"maxLength":64,"type":"string","x-max-bytes":64}}]`},
		{"path parameter", "get", "/api/items/{id}", "parameters", `[{"in":"path","name":"id","required":true,"schema":{"maximum":9007199254740991,"minimum":-9007199254740991,"type":"integer"}}]`},
		{"request body", "post", "/api/create/item", "requestBody", `{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Create"}}},"required":true}`},
		{"declared success status", "post", "/api/create/item", "responses", `{"202":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}},"description":"Accepted",` + statusHeadersJSON + `}}`},
		{"array response", "get", "/api/items", "responses", `{"200":{"content":{"application/json":{"schema":{"items":{"$ref":"#/components/schemas/Item"},"type":["array","null"]}}},"description":"OK",` + statusHeadersJSON + `}}`},
		{"no body is 204", "delete", "/api/items/{id}", "responses", `{"204":{"description":"No Content",` + statusHeadersJSON + `}}`},
		{"raw", "get", "/api/items/{id}/poster", "responses", `{"200":{"content":{"image/jpeg":{}},"description":"OK"}}`},
		{"event stream", "get", "/api/events", "responses", `{"200":{"content":{"text/event-stream":{"schema":{"type":"string"},"x-events":{"tick":{"$ref":"#/components/schemas/Tick"}}}},"description":"OK"}}`},
		{"redirect", "get", "/api/sign-in", "responses", `{"303":{"description":"See Other","headers":{"Location":{"required":true,"schema":{"format":"uri-reference","type":"string"}}}}}`},
		{"a later success with the primary's body", "post", "/api/register", "responses", `{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}},"description":"OK",` + statusHeadersJSON + `},"201":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}},"description":"Created",` + statusHeadersJSON + `}}`},
		{"a later success with no body", "post", "/api/tick/wait", "responses", `{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Tick"}}},"description":"OK",` + statusHeadersJSON + `},"204":{"description":"No Content",` + statusHeadersJSON + `}}`},
		{"a later success with an array body", "post", "/api/batch", "responses", `{"200":{"content":{"application/json":{"schema":{"items":{"$ref":"#/components/schemas/Item"},"type":["array","null"]}}},"description":"OK",` + statusHeadersJSON + `},"202":{"content":{"application/json":{"schema":{"items":{"$ref":"#/components/schemas/Item"},"type":["array","null"]}}},"description":"Accepted",` + statusHeadersJSON + `}}`},
		{"a raw later success", "get", "/api/items/{id}/thumb", "responses", `{"200":{"content":{"image/png":{}},"description":"OK"},"204":{"description":"No Content"}}`},
		{"an event-stream later success", "get", "/api/feed", "responses", `{"200":{"content":{"text/event-stream":{"schema":{"type":"string"},"x-events":{"tick":{"$ref":"#/components/schemas/Tick"}}}},"description":"OK"},"204":{"description":"No Content"}}`},
		{"a redirect later success", "get", "/api/sign-out", "responses", `{"303":{"description":"See Other","headers":{"Location":{"required":true,"schema":{"format":"uri-reference","type":"string"}}}},"307":{"description":"Temporary Redirect","headers":{"Location":{"required":true,"schema":{"format":"uri-reference","type":"string"}}}}}`},
		{"a bodiless primary with a later body", "post", "/api/ping/send", "responses", `{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}},"description":"OK",` + statusHeadersJSON + `},"204":{"description":"No Content",` + statusHeadersJSON + `}}`},
		{"summary", "get", "/api/items/{id}", "summary", `"Read an item."`},
		{"operation id", "get", "/api/items/{id}", "operationId", `"items.get"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := operation(t, doc, tc.method, tc.path)[tc.key]
			if tc.key == "responses" {
				v = successesOf(v)
			}
			if got := mustJSON(t, v); got != tc.want {
				t.Errorf("%s = %s\nwant %s", tc.key, got, tc.want)
			}
		})
	}
	t.Run("errors grouped by status, each code explained once", func(t *testing.T) {
		root := decodeDoc(t, doc)
		c := rowsCatalog(t)
		// The row's own codes, then the path's and the router's, in the
		// row's union order (httpwire's Union).
		codes := []any{"item_unknown", "removed", "invalid_path", "not_found"}
		want := map[string]any{
			"description": "Not Found", "x-error-codes": codes,
			"content": map[string]any{"application/json": map[string]any{"schema": map[string]any{
				"$ref": "#/components/schemas/Envelope", "properties": map[string]any{"code": map[string]any{"enum": codes}, "detail": map[string]any{"not": map[string]any{}}},
			}}},
		}
		got := operation(t, doc, "get", "/api/items/{id}")["responses"].(map[string]any)["404"]
		if mustJSON(t, got) != mustJSON(t, want) {
			t.Errorf("error responses = %s\nwant %s", mustJSON(t, got), mustJSON(t, want))
		}
		for _, code := range codes {
			name := errcode.Code(code.(string))
			spec, ok := c.Lookup(name)
			entry := map[string]any{"status": spec.Status, "no_effect": spec.NoEffect, "remediation": spec.Remediation}
			if c.PreLookup(name) {
				entry["pre_lookup"] = true
			}
			if got := mustJSON(t, obj(root["x-error-codes"])[string(name)]); !ok || got != mustJSON(t, entry) {
				t.Errorf("%s is explained as %s, want %s", name, got, mustJSON(t, entry))
			}
		}
	})
}

func TestOpenAPIRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*testRegistry)
		want string
	}{
		{"no title", func(r *testRegistry) { r.OpenAPI.Title = "" }, "needs Registry.OpenAPI's Title"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := fullReg(t)
			tc.edit(r)
			_, err := r.openapiFile(t.Context())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestGenerateAtomicPass: the TS files and the OpenAPI documents are staged
// together, so an OpenAPI path that cannot be written leaves every target as
// it was and no staged temp behind.
func TestGenerateAtomicPass(t *testing.T) {
	root := t.TempDir()
	tsDir := filepath.Join(root, "wire")
	if err := os.Mkdir(tsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(tsDir, "types.gen.ts")
	if err := os.WriteFile(old, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(root, "docs")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	good := filepath.Join(root, "openapi.json")
	r := fullReg(t)
	err := r.Generate(t.Context(), append(r.opts, wiregen.WithTSDir(tsDir),
		wiregen.WithOpenAPIFiles(good, filepath.Join(blocker, "openapi.json")))...)
	if err == nil {
		t.Fatal("Generate wrote through a path whose parent is a file")
	}
	if b, _ := os.ReadFile(old); string(b) != "old" {
		t.Errorf("types.gen.ts = %q, want it untouched", b)
	}
	for _, dir := range []string{root, tsDir} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if n := e.Name(); n != "wire" && n != "docs" && n != "types.gen.ts" {
				t.Errorf("%s left behind in %s", n, dir)
			}
		}
	}
	t.Run("a good pass writes every output", func(t *testing.T) {
		second := filepath.Join(root, "copy.json")
		if err := r.Generate(t.Context(), append(r.opts, wiregen.WithTSDir(tsDir), wiregen.WithOpenAPIFiles(good, second))...); err != nil {
			t.Fatal(err)
		}
		a, errA := os.ReadFile(good)
		b, errB := os.ReadFile(second)
		if errA != nil || errB != nil || !bytes.Equal(a, b) || !json.Valid(a) {
			t.Errorf("the two documents differ or are not JSON (%v, %v)", errA, errB)
		}
	})
}

// Every $ref the document writes resolves to a component, including from a
// type reached from no endpoint that names a request-only or a
// parameters-only type.
func TestOpenAPIRefsResolve(t *testing.T) {
	probe := fullReg(t, httpwire.Endpoint{
		Name: "put.inner", Method: "POST", Path: "/api/inner/{id}/inner", Params: typ[openapi.ItemParams](), Request: typ[openapi.Inner](), Response: typ[openapi.Item](),
	})
	probe.Types = append(probe.Types, wiregen.TypeRef[openapi.Wrapper]())
	for name, r := range map[string]*testRegistry{"full": fullReg(t), "unreached": probe} {
		t.Run(name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal([]byte(mustGen(t, r.openapiFile)), &doc); err != nil {
				t.Fatal(err)
			}
			schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
			for _, ref := range collectRefs(doc) {
				if _, ok := schemas[strings.TrimPrefix(ref, "#/components/schemas/")]; !ok {
					t.Errorf("$ref %s resolves to no component", ref)
				}
			}
			if _, ok := schemas["Wrapper"]; name == "unreached" && !ok {
				t.Error("a registered type reached from no endpoint is not documented")
			}
		})
	}
}

// collectRefs returns every $ref value under v.
func collectRefs(v any) []string {
	var out []string
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			if s, ok := child.(string); ok && k == "$ref" {
				out = append(out, s)
				continue
			}
			out = append(out, collectRefs(child)...)
		}
	case []any:
		for _, child := range x {
			out = append(out, collectRefs(child)...)
		}
	}
	return out
}

// TestRefPropertyName: the keys of a schema's properties are payload names
// (JSON Schema 2020-12, 10.3.2.1), so a member named "$ref" is no reference.
func TestRefPropertyName(t *testing.T) {
	t.Run("a member named $ref generates", func(t *testing.T) {
		r := newTestRegistry()
		r.Types = []wiregen.Type{wiregen.TypeRef[openapi.RefNamed]()}
		r.OpenAPI = wiregen.OpenAPIInfo{Title: "t"}
		doc := mustGen(t, r.openapiFile)
		if got := prop(t, component(t, doc, "RefNamed"), "$ref"); got != `{"type":"string"}` {
			t.Errorf("RefNamed.$ref = %s, want a string schema", got)
		}
	})
}

// TestClosedObjects holds every struct component to a stated
// additionalProperties and a map open, and a request's validator to the
// verdict httpwire's binder gives an unknown member (objectSchema says why
// they must agree; TestDirectionalObjects holds which form is closed).
func TestClosedObjects(t *testing.T) {
	docs := map[string]string{
		"table":          string(generatedDoc(t, table.Table(), table.GuardCodes)),
		"generics":       mustGen(t, genericsReg(t).openapiFile),
		"generic-embed":  mustGen(t, embedReg().openapiFile),
		"union-required": mustGen(t, checkedReg().openapiFile),
		"maps":           mustGen(t, mapReg(t).openapiFile),
	}
	for doc, text := range docs {
		for name, s := range obj(decodeDoc(t, text)["components"])["schemas"].(map[string]any) {
			m := obj(s)
			_, isStruct := m["properties"]
			addl, stated := m["additionalProperties"]
			switch {
			case isStruct && addl != false && addl != true:
				t.Errorf("%s: component %s is a struct with additionalProperties %v, want it stated", doc, name, addl)
			case !isStruct && stated && addl == false:
				t.Errorf("%s: component %s has no properties and is closed", doc, name)
			}
		}
	}

	bodies := []struct {
		name, body string
		ok         bool
	}{
		{"the type's members", `{"name":"a"}`, true},
		{"an unknown member", `{"name":"a","extra":1}`, false},
		{"a member spelt in another case", `{"Name":"a"}`, false},
	}
	doc := generatedDoc(t, table.Table(), table.GuardCodes)
	p := newProduct()
	api, err := httpwire.New(table.Table(), p.bindings(), append(p.options(t), httpwire.WithSchema(doc))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, c := range bodies {
		req := httptest.NewRequest(http.MethodPost, "/api/users/register", strings.NewReader(c.body))
		req = req.WithContext(httpserver.WithTestAuthorityCovering(req.Context(), "example.com", httpserver.CredentialNames{EveryWrite: true}))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		if served := rec.Code < 300; served != c.ok {
			t.Errorf("%s: the binder answered %d %s, want ok %v", c.name, rec.Code, rec.Body, c.ok)
		}
	}
}

// adapterTable is the fixture table listing two adapters: toasthttp with a
// mounted row, a code and a per-receiver family, and jobhttp with a fixed
// family and no row.
func adapterTable(t *testing.T) *httpwire.Table {
	t.Helper()
	return derivedTable(t, func(tbl *httpwire.Table) {
		toasts := &httpwire.Adapter{
			Name: "toasthttp",
			Specs: map[errcode.Code]httpwire.Spec{
				"toast_gone":    {Status: http.StatusNotFound, Remediation: "Read the toasts again."},
				"toast_unknown": {Finding: true, Remediation: "Name a toast of the list."},
			},
			Endpoints: []httpwire.Endpoint{{
				Name: "toasts.mark_seen", Method: http.MethodPost, Path: "/toasts/mark-seen", Summary: "Mark seen", Description: "Marks the toasts seen.",
				Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{table.SchemeSession}}, Codes: []errcode.Code{"toast_gone", "toast_unknown", "invalid_body"}, Adapter: "toasthttp",
			}},
			Bindings: []httpwire.Binding{httpwire.BindProducer("toasts.mark_seen", func(http.ResponseWriter, *http.Request, httpwire.NoParts) error { return nil })},
			Topics:   []httpwire.Topic{{Name: "toasts", PerReceiver: true}},
			Areas:    []httpwire.Area{{Name: "toasts", Description: "The signed-in user's toasts."}},
		}
		jobs := &httpwire.Adapter{Name: "jobhttp", Topics: []httpwire.Topic{{Name: "jobs"}}}
		tbl.Adapters = []httpwire.AdapterUse{{Adapter: toasts, Mount: []string{"toasts.mark_seen"}}, {Adapter: jobs}}
	})
}

// The document records each adapter's provenance: x-adapter on the
// operations it brought, adapter on each x-error-codes entry it gave, and
// a root x-topics of every declared family, name:{receiver} for a
// per-receiver one.
func TestDocumentTopics(t *testing.T) {
	d := adapterTable(t)
	doc := tableDoc(t, d)
	want := []any{
		map[string]any{"name": "toasts:{receiver}", "adapter": "toasthttp"},
		map[string]any{"name": "jobs", "adapter": "jobhttp"},
	}
	if got := doc["x-topics"]; !reflectEqualJSON(got, want) {
		t.Errorf("x-topics = %v, want %v", got, want)
	}
	for i := range d.Endpoints {
		ep := &d.Endpoints[i]
		op := operationOf(doc, ep)
		got, has := op["x-adapter"]
		switch {
		case ep.Name == "toasts.mark_seen" && got != "toasthttp":
			t.Errorf("%s: x-adapter = %v, want toasthttp", ep.Name, got)
		case ep.Name != "toasts.mark_seen" && has:
			t.Errorf("%s: x-adapter = %v, want none on the app's row", ep.Name, got)
		}
	}
	seen := &httpwire.Endpoint{Name: "toasts.mark_seen", Method: http.MethodPost}
	codes := obj(doc["x-error-codes"])
	if errorCodesOf(operationOf(doc, seen))["toast_gone"] != http.StatusNotFound {
		t.Error("toasts.mark_seen lists no toast_gone at 404")
	}
	if got := obj(codes["toast_gone"])["adapter"]; got != "toasthttp" {
		t.Errorf("toast_gone's x-error-codes adapter = %v, want toasthttp", got)
	}
	if got := jsonOf(t, doc["x-findings"]); !strings.Contains(got, `"toast_unknown":{"adapter":"toasthttp","remediation":"Name a toast of the list."}`) || !strings.Contains(got, `"kind_unknown":{"remediation":`) {
		t.Errorf("x-findings = %s", got)
	}
	if got, has := obj(codes["not_found"])["adapter"]; has {
		t.Errorf("not_found's x-error-codes adapter = %v, want none", got)
	}
	if plain := tableDoc(t, derivedTable(t)); plain["x-topics"] != nil {
		t.Errorf("a table without adapters writes x-topics %v", plain["x-topics"])
	}
}

// reflectEqualJSON compares a decoded JSON value to want by their encodings.
func reflectEqualJSON(got, want any) bool {
	a, errA := json.Marshal(got)
	b, errB := json.Marshal(want)
	return errA == nil && errB == nil && bytes.Equal(a, b)
}

// Each operation is in the tag of its row's area, and the root tags are the
// derived table's areas, adapters' included, in name order with the
// descriptions the table wrote in Go.
func TestDocumentTags(t *testing.T) {
	d := adapterTable(t)
	doc := tableDoc(t, d)
	for i := range d.Endpoints {
		ep := &d.Endpoints[i]
		area, _, _ := strings.Cut(ep.Name, ".")
		if got := jsonOf(t, operationOf(doc, ep)["tags"]); got != jsonOf(t, []string{area}) {
			t.Errorf("%s tags = %s, want [%q]", ep.Name, got, area)
		}
	}
	areas := slices.SortedFunc(slices.Values(d.Areas), func(a, b httpwire.Area) int { return strings.Compare(a.Name, b.Name) })
	want := make([]map[string]string, 0, len(areas))
	for _, a := range areas {
		want = append(want, map[string]string{"name": a.Name, "description": a.Description})
	}
	if !slices.ContainsFunc(areas, func(a httpwire.Area) bool { return a.Name == "toasts" }) {
		t.Fatalf("the derived areas %v lack the adapter's toasts", areas)
	}
	if got := jsonOf(t, doc["tags"]); got != jsonOf(t, want) {
		t.Errorf("tags = %s,\nwant %s", got, jsonOf(t, want))
	}
}

// The document carries httpwire's concepts for its table, then wiregen's
// client-answers, each body byte for byte as its library embeds it; a table
// with a row of each feature gets every concept, so Generate holds each
// concept file to the subset.
func TestDocumentConcepts(t *testing.T) {
	answers, err := os.ReadFile("docs/concepts/client-answers.md")
	if err != nil {
		t.Fatal(err)
	}
	every := derivedTable(t, func(tbl *httpwire.Table) {
		for _, ep := range extraRows() {
			if ep.List || ep.IfMatch {
				tbl.Endpoints = append(tbl.Endpoints, ep)
			}
		}
	})
	for _, tc := range []struct {
		name string
		d    *httpwire.Table
		ids  []string
	}{
		{"the fixture table", derivedTable(t), nil},
		{"one plain row", derive(t, rowsTable(t, get("items.get", "/items"))), []string{"envelope", "wire-version", "request-id", "transport", "client-answers"}},
		{"a row of each feature", every, []string{
			"envelope", "wire-version", "request-id", "accounts", "bodies", "paging", "searching", "idempotency",
			"if-match", "resend", "conditional", "streams", "transport", "client-answers",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want []docConcept
			for _, c := range httpwire.Concepts(tc.d) {
				want = append(want, docConcept{c.ID, c.Title, c.Description})
			}
			want = append(want, docConcept{"client-answers", "How the TypeScript client reads an answer", string(answers)})
			var got []docConcept
			raw, err := json.Marshal(tableDoc(t, tc.d)["x-concepts"])
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("x-concepts %s: %v", raw, err)
			}
			if !slices.Equal(got, want) {
				t.Errorf("x-concepts ids %v, want %v (or a body differs)", conceptIDs(got), conceptIDs(want))
			}
			if tc.ids != nil && !slices.Equal(conceptIDs(got), tc.ids) {
				t.Errorf("x-concepts ids %v, want %v", conceptIDs(got), tc.ids)
			}
		})
	}
}

type docConcept struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

func conceptIDs(cs []docConcept) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

// Every Generate that writes a document holds its Markdown fields to the
// subset, naming the field, before it writes anything.
func TestDocumentProseSubset(t *testing.T) {
	bare := "See https://x.example for more."
	for _, c := range []struct {
		name, field string
		edit        func(*testRegistry)
	}{
		{"info", "OpenAPIInfo Description", func(r *testRegistry) { r.OpenAPI.Description = bare }},
		{"area", "area items Description", func(r *testRegistry) {
			r.Table = derive(t, rowsTable(t, get("items.get", "/items")))
			r.Table.Areas[0].Description = bare
		}},
		{"row", "row items.get Description", func(r *testRegistry) {
			r.Table = derive(t, rowsTable(t, httpwire.Endpoint{Name: "items.get", Method: http.MethodGet, Path: "/items", Description: "# Detail\n\nA heading in a row."}))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := tableRegistry(t, derive(t, rowsTable(t, get("items.get", "/items"))))
			c.edit(r)
			err := generateErr(t, r)
			if err == nil || !strings.Contains(err.Error(), "wiregen: "+c.field+", line 1 column ") {
				t.Errorf("Generate = %v, want the subset refusal naming %s", err, c.field)
			}
		})
	}
}
