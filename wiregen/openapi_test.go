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

	"github.com/cplieger/go/httpserver/v2"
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
// and a mapping.
func fullReg(t testing.TB) *testRegistry {
	params := typ[openapi.ItemParams]()
	tick := []httpwire.Event{{Name: "tick", Data: typ[openapi.Tick]()}}
	rows := []httpwire.Endpoint{
		{
			Name: "getItem", Method: "GET", Path: "/api/items/{id}", Params: params, Response: typ[openapi.Detail](),
			Summary: "Read an item.", Description: "The whole row.",
			Access: httpwire.Access{Class: httpwire.Scoped, Scope: "items:read", Schemes: []string{table.SchemeSession, table.SchemeKey}},
			Errors: []httpserver.ErrorCode{"not_found", "removed", "internal_error"},
		},
		{Name: "listItems", Method: "GET", Path: "/api/items", Query: typ[openapi.ListQuery](), Response: typ[[]openapi.Item]()},
		{
			Name: "createItem", Method: "POST", Path: "/api/items", Request: typ[openapi.Create](), Status: 202, Response: typ[openapi.Item](),
			Errors: []httpserver.ErrorCode{"bad_request", "internal_error"},
		},
		{Name: "deleteItem", Method: "DELETE", Path: "/api/items/{id}", Params: params},
		{Name: "retime", Method: "PUT", Path: "/api/items/{id}/timing", Params: params, Request: typ[openapi.Retime](), Response: typ[openapi.Stamped]()},
		{Name: "poster", Method: "GET", Path: "/api/items/{id}/poster", Kind: httpwire.Raw, Params: params, ContentTypes: []string{"image/jpeg"}},
		{Name: "events", Method: "GET", Path: "/api/events", Kind: httpwire.Stream, Events: tick},
		{Name: "signIn", Method: "GET", Path: "/api/sign-in", Kind: httpwire.Redirect, Status: 303},
		{
			Name: "register", Method: "POST", Path: "/api/register", Status: 201, Response: typ[openapi.Item](),
			Successes: []httpwire.Success{{Status: 200, Response: typ[openapi.Item]()}},
		},
		{Name: "waitTick", Method: "POST", Path: "/api/tick/wait", Response: typ[openapi.Tick](), Successes: []httpwire.Success{{Status: 204}}},
		{
			Name: "batch", Method: "POST", Path: "/api/batch", Response: typ[openapi.Detail](),
			Successes: []httpwire.Success{{Status: 202, Response: typ[[]openapi.Item]()}},
		},
		{
			Name: "thumb", Method: "GET", Path: "/api/items/{id}/thumb", Kind: httpwire.Raw, Params: params, ContentTypes: []string{"image/png"},
			Successes: []httpwire.Success{{Status: 204}},
		},
		{Name: "feed", Method: "GET", Path: "/api/feed", Kind: httpwire.Stream, Events: tick, Successes: []httpwire.Success{{Status: 204}}},
		{Name: "signOut", Method: "GET", Path: "/api/sign-out", Kind: httpwire.Redirect, Status: 303, Successes: []httpwire.Success{{Status: 307}}},
		{Name: "ping", Method: "POST", Path: "/api/ping", Successes: []httpwire.Success{{Status: 200, Response: typ[openapi.Item]()}}},
	}
	r := newEndpointRegistry(t, rows...)
	r.Types = []wiregen.Type{
		wiregen.TypeRef[openapi.Item](), wiregen.TypeRef[openapi.Shared](),
		wiregen.TypeRef[openapi.Detail](), wiregen.TypeRef[openapi.Create](),
	}
	r.Enums = []wiregen.EnumRef{wiregen.TextEnum[openapi.Level](), wiregen.StringEnum[openapi.ShiftKind]()}
	r.Unions = []wiregen.Union{{
		Type: wiregen.TypeRef[openapi.Shift](), Tag: "kind",
		Cases: map[string][]string{"none": {}, "shift": {"ms"}},
	}}
	r.Mappings = map[string]wiregen.Mapping{
		openapiPkg + ".Stamp": {TS: "number", Decoder: "reqNum", Schema: map[string]any{"type": "integer"}},
	}
	r.OpenAPI.Title, r.OpenAPI.Version, r.OpenAPI.Description = "Fixture API", "0", "The fixture."
	return r
}

// row is the row of r's table named name.
func row(t testing.TB, r *testRegistry, name string) *httpwire.Endpoint {
	t.Helper()
	for i := range r.Table.Endpoints {
		if r.Table.Endpoints[i].Name == name {
			return &r.Table.Endpoints[i]
		}
	}
	t.Fatalf("no row %s", name)
	return nil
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
// directions it crosses, the request form suffixed Input where the two differ.
func TestOpenAPIComponents(t *testing.T) {
	doc := mustGen(t, fullReg(t).openapiFile)
	got := componentNames(t, doc)
	want := []string{
		"CreateInput", "Detail", "Envelope", "FieldError", "FieldRange", "Item", "Level", "RangeUnit", "RetimeInput",
		"Shared", "SharedInput", "ShiftInput", "ShiftInput.none", "ShiftInput.shift", "ShiftKind", "Stamped", "Tick", "Upstream",
	}
	if !slices.Equal(got, want) {
		t.Errorf("components = %v, want %v", got, want)
	}
	if lv := component(t, doc, "Level"); mustJSON(t, lv) != `{"enum":["low","high"],"type":"string"}` {
		t.Errorf("Level = %v, want exactly the named members", lv)
	}
	t.Run("a type no endpoint reaches keeps its response form", func(t *testing.T) {
		if got := componentNames(t, mustGen(t, boundsReg().openapiFile)); !slices.Equal(got, []string{"Create", "Item", "Level", "Shared"}) {
			t.Errorf("components = %v, want the response forms only", got)
		}
	})
	t.Run("a later success's body is documented when its type is also a parameters type", func(t *testing.T) {
		r := fullReg(t)
		r.Table.Endpoints = append(r.Table.Endpoints, httpwire.Endpoint{
			Name: "touch", Method: "POST", Path: "/api/items/{id}/touch", Params: typ[openapi.ItemParams](), Response: typ[openapi.Item](),
			Successes: []httpwire.Success{{Status: 202, Response: typ[openapi.ItemParams]()}},
			Access:    httpwire.Access{Class: httpwire.Public}, Errors: []httpserver.ErrorCode{"internal_error"},
		})
		doc := mustGen(t, r.openapiFile)
		if !slices.Contains(componentNames(t, doc), "ItemParams") {
			t.Errorf("components = %v, want ItemParams among them", componentNames(t, doc))
		}
		want := `{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/ItemParams"}}},"description":"Accepted"}`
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
	create := compiled(t, doc, "#/components/schemas/CreateInput")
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
		if got := prop(t, component(t, doc, "CreateInput"), "shared"); got != `{"$ref":"#/components/schemas/SharedInput"}` {
			t.Errorf("CreateInput.shared = %s, want the Input form", got)
		}
	})
}

func TestUnionDiscriminator(t *testing.T) {
	doc := mustGen(t, fullReg(t).openapiFile)
	if got, want := mustJSON(t, component(t, doc, "ShiftInput")), `{"discriminator":{"mapping":{"none":"#/components/schemas/ShiftInput.none","shift":"#/components/schemas/ShiftInput.shift"},"propertyName":"kind"},"oneOf":[{"$ref":"#/components/schemas/ShiftInput.none"},{"$ref":"#/components/schemas/ShiftInput.shift"}]}`; got != want {
		t.Errorf("ShiftInput = %s, want %s", got, want)
	}
	s := compiled(t, doc, "#/components/schemas/ShiftInput")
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
	if got := mustJSON(t, get["security"]); got != `[{"session":["items:read"]},{"key":["items:read"]}]` {
		t.Errorf("a Scoped row's security = %s", got)
	}
	if got := mustJSON(t, get["x-access"]); got != `{"class":"scoped","scope":"items:read"}` {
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

func TestOpenAPIOperations(t *testing.T) {
	doc := mustGen(t, fullReg(t).openapiFile)
	for _, tc := range []struct {
		name, method, path, key, want string
	}{
		{"path and header parameters", "put", "/api/items/{id}/timing", "parameters", `[{"in":"path","name":"id","required":true,"schema":{"maximum":9007199254740991,"minimum":-9007199254740991,"type":"integer"}},{"in":"header","name":"Wire-Version","required":false,"schema":{"maxLength":16,"minLength":16,"pattern":"^[\\x20-\\x7E]*$","type":"string"}}]`},
		{"query parameters", "get", "/api/items", "parameters", `[{"in":"query","name":"limit","required":false,"schema":{"maximum":500,"minimum":1,"type":"integer"}},{"in":"query","name":"cursor","required":true,"schema":{"type":"string"}}]`},
		{"path parameter", "get", "/api/items/{id}", "parameters", `[{"in":"path","name":"id","required":true,"schema":{"maximum":9007199254740991,"minimum":-9007199254740991,"type":"integer"}}]`},
		{"request body", "post", "/api/items", "requestBody", `{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/CreateInput"}}},"required":true}`},
		{"declared success status", "post", "/api/items", "responses", `{"202":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}},"description":"Accepted"}}`},
		{"array response", "get", "/api/items", "responses", `{"200":{"content":{"application/json":{"schema":{"items":{"$ref":"#/components/schemas/Item"},"type":["array","null"]}}},"description":"OK"}}`},
		{"no body is 204", "delete", "/api/items/{id}", "responses", `{"204":{"description":"No Content"}}`},
		{"raw", "get", "/api/items/{id}/poster", "responses", `{"200":{"content":{"image/jpeg":{}},"description":"OK"}}`},
		{"event stream", "get", "/api/events", "responses", `{"200":{"content":{"text/event-stream":{"schema":{"type":"string"},"x-events":{"tick":{"$ref":"#/components/schemas/Tick"}}}},"description":"OK"}}`},
		{"redirect", "get", "/api/sign-in", "responses", `{"303":{"description":"See Other","headers":{"Location":{"required":true,"schema":{"format":"uri-reference","type":"string"}}}}}`},
		{"a later success with the primary's body", "post", "/api/register", "responses", `{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}},"description":"OK"},"201":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}},"description":"Created"}}`},
		{"a later success with no body", "post", "/api/tick/wait", "responses", `{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Tick"}}},"description":"OK"},"204":{"description":"No Content"}}`},
		{"a later success with an array body", "post", "/api/batch", "responses", `{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Detail"}}},"description":"OK"},"202":{"content":{"application/json":{"schema":{"items":{"$ref":"#/components/schemas/Item"},"type":["array","null"]}}},"description":"Accepted"}}`},
		{"a raw later success", "get", "/api/items/{id}/thumb", "responses", `{"200":{"content":{"image/png":{}},"description":"OK"},"204":{"description":"No Content"}}`},
		{"an event-stream later success", "get", "/api/feed", "responses", `{"200":{"content":{"text/event-stream":{"schema":{"type":"string"},"x-events":{"tick":{"$ref":"#/components/schemas/Tick"}}}},"description":"OK"},"204":{"description":"No Content"}}`},
		{"a redirect later success", "get", "/api/sign-out", "responses", `{"303":{"description":"See Other","headers":{"Location":{"required":true,"schema":{"format":"uri-reference","type":"string"}}}},"307":{"description":"Temporary Redirect","headers":{"Location":{"required":true,"schema":{"format":"uri-reference","type":"string"}}}}}`},
		{"a bodiless primary with a later body", "post", "/api/ping", "responses", `{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Item"}}},"description":"OK"},"204":{"description":"No Content"}}`},
		{"summary", "get", "/api/items/{id}", "summary", `"Read an item."`},
		{"operation id", "get", "/api/items/{id}", "operationId", `"getItem"`},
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
	t.Run("errors grouped by status with their catalog entries", func(t *testing.T) {
		c := rowsCatalog(t)
		entry := func(code httpserver.ErrorCode) map[string]any {
			spec, ok := c.Lookup(code)
			if !ok {
				t.Fatalf("catalog lacks %s", code)
			}
			e := map[string]any{"status": spec.Status, "no_effect": spec.NoEffect, "remediation": spec.Remediation}
			if c.PreLookup(code) {
				e["pre_lookup"] = true
			}
			return e
		}
		envelope := map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Envelope"}}}
		want := map[string]any{
			"404": map[string]any{
				"content": envelope, "description": "Not Found: not_found, removed",
				"x-error-codes": map[string]any{"not_found": entry("not_found"), "removed": entry("removed")},
			},
			"500": map[string]any{
				"content": envelope, "description": "Internal Server Error: internal_error",
				"x-error-codes": map[string]any{"internal_error": entry("internal_error")},
			},
		}
		got := map[string]any{}
		for st, r := range operation(t, doc, "get", "/api/items/{id}")["responses"].(map[string]any) {
			if st >= "400" {
				got[st] = r
			}
		}
		if mustJSON(t, got) != mustJSON(t, want) {
			t.Errorf("error responses = %s\nwant %s", mustJSON(t, got), mustJSON(t, want))
		}
	})
	if got := prop(t, component(t, doc, "Stamped"), "at"); got != `{"type":"integer"}` {
		t.Errorf("a mapped field's schema = %s, want the mapping's", got)
	}
}

func TestOpenAPIRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*testRegistry)
		want string
	}{
		{"no title", func(r *testRegistry) { r.OpenAPI.Title = "" }, "needs Registry.OpenAPI's Title and Version"},
		{"mapping without a schema", func(r *testRegistry) {
			r.Mappings[openapiPkg+".Stamp"] = wiregen.Mapping{TS: "number"}
		}, "mapping " + openapiPkg + ".Stamp has no Schema"},
		{"one route twice", func(r *testRegistry) { row(t, r, "listItems").Path = "/api/events" }, "endpoints events and listItems are both GET /api/events"},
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
	probe := fullReg(t)
	probe.Types = append(probe.Types, wiregen.TypeRef[openapi.Wrapper]())
	probe.Table.Endpoints = append(probe.Table.Endpoints, httpwire.Endpoint{
		Name: "putInner", Method: "PUT", Path: "/api/inner/{id}", Params: typ[openapi.ItemParams](), Request: typ[openapi.Inner](),
		Response: typ[openapi.Item](), Access: httpwire.Access{Class: httpwire.Public}, Errors: []httpserver.ErrorCode{"internal_error"},
	})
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

// A Mappings Schema's $ref that is not a string or names no schema under
// #/components/schemas/ is refused before any file is written; one naming
// an emitted component passes. The binder reads a schema's $ref only as such
// a name.
func TestOpenAPI_refusesDanglingRef(t *testing.T) {
	const notASchema = "names no schema under #/components/schemas/"
	const at = "/components/schemas/Stamped/properties/at"
	cases := map[string]struct {
		ref  any
		want string
	}{
		"a missing component":          {"#/components/schemas/Missing", `$ref "#/components/schemas/Missing" at ` + at},
		"another document":             {"https://example.com/stamp.json", `$ref "https://example.com/stamp.json"`},
		"a number":                     {1, `the $ref at ` + at + ` is not a string`},
		"an index with a leading zero": {"#/components/schemas/ShiftInput/oneOf/01", `$ref "#/components/schemas/ShiftInput/oneOf/01"`},
		"an index with a sign":         {"#/components/schemas/ShiftInput/oneOf/+0", `$ref "#/components/schemas/ShiftInput/oneOf/+0"`},
		"the index past the end":       {"#/components/schemas/ShiftInput/oneOf/-", `$ref "#/components/schemas/ShiftInput/oneOf/-"`},
		"a tilde escaping nothing":     {"#/paths/~1api~1items~1{id}/get/x-a~b", `$ref "#/paths/~1api~1items~1{id}/get/x-a~b"`},
		"an emitted component":         {"#/components/schemas/Item", ""},
		"an array element":             {"#/components/schemas/ShiftInput/oneOf/0", notASchema},
		"a path item":                  {"#/paths/~1api~1items~1{id}", notASchema},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := fullReg(t)
			r.Mappings = map[string]wiregen.Mapping{
				openapiPkg + ".Stamp": {TS: "number", Decoder: "reqNum", Schema: map[string]any{"$ref": tc.ref}},
			}
			dir := t.TempDir()
			tsDir := filepath.Join(dir, "ts")
			err := r.Generate(t.Context(), append(r.opts, wiregen.WithTSDir(tsDir), wiregen.WithOpenAPIFiles(filepath.Join(dir, "openapi.json")))...)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("Generate refused a $ref naming a value: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Generate = %v, want a refusal naming %s", err, tc.want)
			}
			if entries, _ := os.ReadDir(dir); len(entries) > 0 {
				t.Errorf("a refused Generate wrote %d entries", len(entries))
			}
		})
	}
}

// TestRefPropertyName: the keys of a schema's properties are payload names
// (JSON Schema 2020-12, 10.3.2.1), so a member named "$ref" is no reference,
// while a $ref inside a property's schema is still checked.
func TestRefPropertyName(t *testing.T) {
	t.Run("a member named $ref generates", func(t *testing.T) {
		r := newTestRegistry()
		r.Types = []wiregen.Type{wiregen.TypeRef[openapi.RefNamed]()}
		r.OpenAPI = wiregen.OpenAPIInfo{Title: "t", Version: "0"}
		doc := mustGen(t, r.openapiFile)
		if got := prop(t, component(t, doc, "RefNamed"), "$ref"); got != `{"type":"string"}` {
			t.Errorf("RefNamed.$ref = %s, want a string schema", got)
		}
	})
	t.Run("a component named properties generates", func(t *testing.T) {
		r := newTestRegistry()
		r.Types = []wiregen.Type{wiregen.TypeRef[openapi.RefNamed]()}
		r.TSNameOverride = map[string]string{"RefNamed": "properties"}
		r.OpenAPI = wiregen.OpenAPIInfo{Title: "t", Version: "0"}
		doc := mustGen(t, r.openapiFile)
		if got := prop(t, component(t, doc, "properties"), "$ref"); got != `{"type":"string"}` {
			t.Errorf("properties.$ref = %s, want a string schema", got)
		}
	})
	t.Run("a server variable named $ref generates", func(t *testing.T) {
		r := tableRegistry(t, derivedTable(t))
		r.opts = append(r.opts, wiregen.WithServers(wiregen.Server{URL: "http://{$ref}/", Variables: map[string]wiregen.ServerVariable{"$ref": {Default: "h"}}}))
		doc := decodeDoc(t, mustGen(t, r.openapiFile))
		if got := mustJSON(t, doc["servers"]); got != `[{"url":"http://{$ref}/","variables":{"$ref":{"default":"h"}}}]` {
			t.Errorf("servers = %s", got)
		}
	})
	t.Run("a dangling $ref under properties is refused", func(t *testing.T) {
		r := fullReg(t)
		r.Mappings = map[string]wiregen.Mapping{openapiPkg + ".Stamp": {TS: "number", Decoder: "reqNum", Schema: map[string]any{
			"type": "object", "properties": map[string]any{"ms": map[string]any{"$ref": "#/components/schemas/Missing"}},
		}}}
		requireGenerateError(t, r, `$ref "#/components/schemas/Missing" at /components/schemas/Stamped/properties/at/properties/ms names nothing in the document; a Mappings Schema gives every $ref wiregen does not write`)
	})
}

// TestDocumentRefsByRole: references are read by OpenAPI object role (OAS
// 3.1.0 section 4.8) and, inside a Schema Object, only under keywords whose
// values are schemas (JSON Schema 2020-12 section 10), so a value elsewhere
// spelled "$ref" is data.
func TestDocumentRefsByRole(t *testing.T) {
	str := map[string]any{"type": "string"}
	dangling := map[string]any{"$ref": "#/components/schemas/Missing"}
	doc := func(op, schemas map[string]any) map[string]any {
		return map[string]any{
			"openapi":    "3.1.0",
			"paths":      map[string]any{"/a": map[string]any{"post": op}},
			"components": map[string]any{"schemas": schemas},
		}
	}
	media := func(schema any) map[string]any {
		return map[string]any{"application/json": map[string]any{"schema": schema}}
	}
	for _, tc := range []struct {
		name string
		doc  map[string]any
		want string
	}{
		{"a parameter's schema", doc(map[string]any{"parameters": []any{map[string]any{"name": "q", "in": "query", "schema": dangling}}}, nil), "/paths/~1a/post/parameters/0/schema"},
		{"a request body's schema", doc(map[string]any{"requestBody": map[string]any{"content": media(dangling)}}, nil), "/paths/~1a/post/requestBody/content/application~1json/schema"},
		{"a response header's schema", doc(map[string]any{"responses": map[string]any{"200": map[string]any{"headers": map[string]any{"Location": map[string]any{"schema": dangling}}}}}, nil), "/paths/~1a/post/responses/200/headers/Location/schema"},
		{"an event's schema", doc(map[string]any{"responses": map[string]any{"200": map[string]any{"content": map[string]any{"text/event-stream": map[string]any{"x-events": map[string]any{"tick": dangling}}}}}}, nil), "/paths/~1a/post/responses/200/content/text~1event-stream/x-events/tick"},
		{"an array item", doc(nil, map[string]any{"A": map[string]any{"type": "array", "items": dangling}}), "/components/schemas/A/items"},
		{"a oneOf branch", doc(nil, map[string]any{"A": map[string]any{"oneOf": []any{str, dangling}}}), "/components/schemas/A/oneOf/1"},
		{"a map's values", doc(nil, map[string]any{"A": map[string]any{"type": "object", "additionalProperties": dangling}}), "/components/schemas/A/additionalProperties"},
		{"a property named properties", doc(nil, map[string]any{"A": map[string]any{"properties": map[string]any{"properties": dangling}}}), "/components/schemas/A/properties/properties"},
	} {
		t.Run("a dangling $ref in "+tc.name+" is refused", func(t *testing.T) {
			err := wiregen.CheckDocumentRefs(tc.doc)
			if err == nil || !strings.Contains(err.Error(), "at "+tc.want+" names nothing") {
				t.Errorf("err = %v, want the dangling $ref at %s", err, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name string
		doc  map[string]any
	}{
		{"a component named properties", doc(nil, map[string]any{"properties": map[string]any{"type": "object", "properties": map[string]any{"$ref": str}}})},
		{"a component named $defs", doc(nil, map[string]any{"$defs": map[string]any{"type": "object", "properties": map[string]any{"$ref": str}}})},
		{"an enum and a const holding $ref", doc(nil, map[string]any{"A": map[string]any{"enum": []any{map[string]any{"$ref": 1}}, "const": map[string]any{"$ref": true}}})},
		{"an example and a default holding $ref", doc(nil, map[string]any{"A": map[string]any{"default": map[string]any{"$ref": "nowhere"}, "examples": []any{map[string]any{"$ref": "#/x"}}}})},
		{"an operation extension holding $ref", doc(map[string]any{"x-access": map[string]any{"$ref": 1}, "responses": map[string]any{}}, nil)},
		{"an error-code entry holding $ref", doc(map[string]any{"responses": map[string]any{"409": map[string]any{"x-error-codes": map[string]any{"$ref": map[string]any{}}}}}, nil)},
		{"a server variable named $ref", map[string]any{"servers": []any{map[string]any{"url": "http://{$ref}/", "variables": map[string]any{"$ref": map[string]any{"default": "h"}}}}}},
		{"a resolving $ref", doc(map[string]any{"requestBody": map[string]any{"content": media(map[string]any{"$ref": "#/components/schemas/A"})}}, map[string]any{"A": str})},
	} {
		t.Run(tc.name+" passes", func(t *testing.T) {
			if err := wiregen.CheckDocumentRefs(tc.doc); err != nil {
				t.Errorf("err = %v, want none", err)
			}
		})
	}
	t.Run("a $ref that is no string is refused", func(t *testing.T) {
		err := wiregen.CheckDocumentRefs(doc(nil, map[string]any{"A": map[string]any{"$ref": 1}}))
		if err == nil || !strings.Contains(err.Error(), "the $ref at /components/schemas/A is not a string") {
			t.Errorf("err = %v", err)
		}
	})
}

// TestClosedObjects holds every struct component closed and a map open, and
// the document's validator to the verdict httpwire's binder gives an unknown
// member (objectSchema says why they must agree).
func TestClosedObjects(t *testing.T) {
	docs := map[string]string{
		"table":          string(generatedDoc(t, servedTable(), table.GuardCodes)),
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
			case isStruct && addl != false:
				t.Errorf("%s: component %s is a struct with additionalProperties %v, want false", doc, name, addl)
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
	doc := generatedDoc(t, servedTable(), table.GuardCodes)
	s, err := httpwire.ParseSchema(doc)
	if err != nil {
		t.Fatal(err)
	}
	api, err := httpwire.New(servedTable(), productBindings(), append(productOptions(t), httpwire.WithSchema(doc))...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, c := range bodies {
		refused := s.CheckBody("users.register", 0, []byte(c.body))
		if c.ok != (len(refused) == 0) {
			t.Errorf("%s: the document's CheckBody = %v, want ok %v", c.name, refused, c.ok)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/users", strings.NewReader(c.body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		if served := rec.Code < 300; served != c.ok {
			t.Errorf("%s: the binder answered %d %s, want ok %v", c.name, rec.Code, rec.Body, c.ok)
		}
	}
}
