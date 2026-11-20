package wiregen_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
)

// runClient generates r's client against the recording transport
// (testdata/client/api-client.ts) and runs main beside it under node,
// returning its output lines.
func runClient(t *testing.T, r *testRegistry, main string) []string {
	t.Helper()
	transport, err := os.ReadFile("testdata/client/api-client.ts")
	if err != nil {
		t.Fatal(err)
	}
	r.opts = append(slices.Clone(r.opts), wiregen.WithTransportImport("./api-client.ts"))
	dir := nodeModules(t, t.Context(), r, map[string]string{
		"api-client.ts": string(transport),
		// The client imports its decoders by their .js name, which node does
		// not resolve to the .ts file.
		"decoders.gen.js": "export * from \"./decoders.gen.ts\";\n",
		"main.ts":         main,
	})
	cmd := exec.CommandContext(t.Context(), nodeBin(t), append(nodeArgs, "main.ts")...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
}

// TestDescriptorDecodeTakesStatus: every descriptor's decode takes the
// answer's status beside its body and throws a TypeError naming a status
// the endpoint does not declare, a one-status endpoint included, which the
// transport reports as a decode failure.
func TestDescriptorDecodeTakesStatus(t *testing.T) {
	r := newEndpointRegistry(
		wiregen.Endpoint{
			Name: "readNote", Method: "GET", Path: "/api/notes/{id}", Kind: wiregen.KindJSON,
			Params: wiregen.TypeRef[client.ItemParams](), Successes: []wiregen.Success{{Response: wiregen.TypeRef[client.Item]()}},
		},
		wiregen.Endpoint{Name: "dropNote", Method: "DELETE", Path: "/api/notes", Kind: wiregen.KindJSON},
		wiregen.Endpoint{Name: "noteFeed", Method: "GET", Path: "/api/notes/feed", Kind: wiregen.KindEventStream},
		wiregen.Endpoint{Name: "noteImage", Method: "GET", Path: "/api/notes/image", Kind: wiregen.KindRaw, ContentTypes: []string{"image/png"}},
	)
	main := `import { dropNoteEndpoint, noteFeedEndpoint, noteImageEndpoint, readNoteEndpoint } from "./client.gen.ts";
const tries: [string, (v: unknown, status: number) => unknown, unknown, number][] = [
  ["read 200", readNoteEndpoint.decode, { id: "1", name: "n" }, 200],
  ["read 201", readNoteEndpoint.decode, { id: "1", name: "n" }, 201],
  ["drop 204", dropNoteEndpoint.decode, undefined, 204],
  ["drop 200", dropNoteEndpoint.decode, undefined, 200],
  ["feed 200", noteFeedEndpoint.decode, undefined, 200],
  ["feed 204", noteFeedEndpoint.decode, undefined, 204],
  ["image 200", noteImageEndpoint.decode, new Blob(["x"]), 200],
  ["image 206", noteImageEndpoint.decode, new Blob(["x"]), 206],
];
for (const [label, decode, v, status] of tries) {
  try {
    const d = decode(v, status);
    console.log(JSON.stringify({ label, ok: d instanceof Blob ? "blob" : JSON.stringify(d ?? null) }));
  } catch (e) {
    console.log(JSON.stringify({ label, threw: e instanceof TypeError ? "TypeError" : String(e), message: (e as Error).message }));
  }
}
`
	type verdict struct{ Label, OK, Threw, Message string }
	got := map[string]verdict{}
	for _, line := range runClient(t, r, main) {
		var v verdict
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("node printed %q: %v", line, err)
		}
		got[v.Label] = v
	}
	for label, want := range map[string]string{
		"read 200": `{"id":"1","name":"n"}`, "drop 204": "null", "feed 200": "null", "image 200": "blob",
	} {
		t.Run(label, func(t *testing.T) {
			if v := got[label]; v.OK != want || v.Threw != "" {
				t.Errorf("decode = %+v, want %s", v, want)
			}
		})
	}
	for label, status := range map[string]string{"read 201": "201", "drop 200": "200", "feed 204": "204", "image 206": "206"} {
		t.Run(label, func(t *testing.T) {
			v := got[label]
			if v.Threw != "TypeError" || !strings.Contains(v.Message, status) {
				t.Errorf("decode = %+v, want a TypeError naming status %s", v, status)
			}
		})
	}
}

// TestWriteFlag: request() marks every method but GET as a write, the
// requests the transport sends Wire-Version on.
func TestWriteFlag(t *testing.T) {
	r := newEndpointRegistry(
		get("readX", "/api/x"),
		wiregen.Endpoint{Name: "createX", Method: "POST", Path: "/api/x", Kind: wiregen.KindJSON},
		wiregen.Endpoint{Name: "putX", Method: "PUT", Path: "/api/x", Kind: wiregen.KindJSON},
		wiregen.Endpoint{Name: "patchX", Method: "PATCH", Path: "/api/x", Kind: wiregen.KindJSON},
		wiregen.Endpoint{Name: "deleteX", Method: "DELETE", Path: "/api/x", Kind: wiregen.KindJSON},
		wiregen.Endpoint{Name: "feedX", Method: "GET", Path: "/api/x/feed", Kind: wiregen.KindEventStream},
		wiregen.Endpoint{Name: "goX", Method: "GET", Path: "/api/x/go", Kind: wiregen.KindRedirect},
	)
	main := `import * as c from "./client.gen.ts";
for (const d of [c.readXEndpoint, c.createXEndpoint, c.putXEndpoint, c.patchXEndpoint, c.deleteXEndpoint, c.feedXEndpoint, c.goXEndpoint]) {
  const spec = d.request();
  console.log(spec.method + " " + spec.path + " " + JSON.stringify(spec.write));
}
`
	want := []string{
		"GET /api/x false", "POST /api/x true", "PUT /api/x true", "PATCH /api/x true", "DELETE /api/x true",
		"GET /api/x/feed false", "GET /api/x/go false",
	}
	if got := runClient(t, r, main); !slices.Equal(got, want) {
		t.Errorf("write flags:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestEndpointsExport: ENDPOINTS holds one entry per endpoint keyed by its
// name, in registry order, each with the name, method, path template,
// decode, error codes and success statuses, the primary first: the shape
// a fake server answers from.
func TestEndpointsExport(t *testing.T) {
	job := wiregen.TypeRef[client.Job]()
	r := newEndpointRegistry(
		wiregen.Endpoint{
			Name: "notes.read", Method: "GET", Path: "/api/notes/{id}", Kind: wiregen.KindJSON,
			Params: wiregen.TypeRef[client.ItemParams](), Successes: []wiregen.Success{{Response: wiregen.TypeRef[client.Item]()}},
			Errors: []wiregen.ErrorRef{{Code: "not_found", Status: 404}, {Code: "rate_limited", Status: 429}},
		},
		wiregen.Endpoint{
			Name: "users.register", Method: "POST", Path: "/api/users", Kind: wiregen.KindJSON,
			Request:   wiregen.TypeRef[client.StartRequest](),
			Successes: []wiregen.Success{{Status: 201, Response: job}, {Status: 200, Response: job}},
			Errors:    []wiregen.ErrorRef{{Code: "bad_body", Status: 400}},
		},
		wiregen.Endpoint{
			Name: "events.wait", Method: "GET", Path: "/api/events/wait", Kind: wiregen.KindJSON,
			Successes: []wiregen.Success{{Response: wiregen.TypeRef[client.Position]()}, {Status: 204}},
			Errors:    []wiregen.ErrorRef{{Code: "held_limit", Status: 429}},
		},
		wiregen.Endpoint{Name: "events.stream", Method: "GET", Path: "/api/events", Kind: wiregen.KindEventStream},
	)
	main := `import { ENDPOINTS } from "./client.gen.ts";
console.log(JSON.stringify(Object.keys(ENDPOINTS)));
for (const ep of Object.values(ENDPOINTS)) {
  const { name, method, path, codes, statuses } = ep;
  console.log(JSON.stringify({ name, method, path, codes, statuses, decode: typeof ep.decode }));
}
`
	got := runClient(t, r, main)
	want := []string{
		`["notes.read","users.register","events.wait","events.stream"]`,
		`{"name":"notes.read","method":"GET","path":"/api/notes/{id}","codes":["not_found","rate_limited"],"statuses":[200],"decode":"function"}`,
		`{"name":"users.register","method":"POST","path":"/api/users","codes":["bad_body"],"statuses":[201,200],"decode":"function"}`,
		`{"name":"events.wait","method":"GET","path":"/api/events/wait","codes":["held_limit"],"statuses":[200,204],"decode":"function"}`,
		`{"name":"events.stream","method":"GET","path":"/api/events","codes":[],"statuses":[200],"decode":"function"}`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("ENDPOINTS:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	t.Run("a type named ENDPOINTS refused", func(t *testing.T) {
		r := newEndpointRegistry(get("getItem", "/api/item"))
		r.TSNameOverride = map[string]string{"Item": "ENDPOINTS"}
		requireGenerateError(t, r, "the client module and type github.com/cplieger/go/wiregen/v3/testdata/client.Item both emit the TS identifier ENDPOINTS")
	})
}

// TestRowNameIsOperationID: an endpoint's name is its operationId as given,
// and its TS names come from the camel join of its dot-separated parts.
func TestRowNameIsOperationID(t *testing.T) {
	read := wiregen.Endpoint{
		Name: "notes.read", Method: "GET", Path: "/api/notes/{id}", Kind: wiregen.KindJSON,
		Params: wiregen.TypeRef[client.ItemParams](), Successes: []wiregen.Success{{Response: wiregen.TypeRef[client.Item]()}},
	}
	r := newEndpointRegistry(read, wiregen.Endpoint{Name: "notes.delete", Method: "DELETE", Path: "/api/notes", Kind: wiregen.KindJSON})
	r.OpenAPI = wiregen.OpenAPIInfo{Title: "Fixture API", Version: "0"}
	t.Run("operationId", func(t *testing.T) {
		doc := mustGen(t, r.openapiFile)
		if got := operation(t, doc, "get", "/api/notes/{id}")["operationId"]; got != "notes.read" {
			t.Errorf("operationId = %v, want notes.read", got)
		}
		if got := operation(t, doc, "delete", "/api/notes")["operationId"]; got != "notes.delete" {
			t.Errorf("operationId = %v, want notes.delete", got)
		}
	})
	t.Run("TS names", func(t *testing.T) {
		out := mustGen(t, r.clientFile)
		for _, want := range []string{
			"export interface NotesReadArgs {",
			"const notesReadCodes = [] as const;",
			"export type NotesReadError = (typeof notesReadCodes)[number];",
			"export const notesReadEndpoint = {\n  name: \"notes.read\",\n",
			"export function notesRead(args: NotesReadArgs, opts?: ClientOpts)",
			"export function notesDelete(opts?: ClientOpts)",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("client missing %q:\n%s", want, out)
			}
		}
	})
	for _, tc := range []struct {
		name  string
		eps   []wiregen.Endpoint
		wants []string
	}{
		{"two names of one camel form", []wiregen.Endpoint{get("notes.read", "/api/a"), get("notesRead", "/api/b")}, []string{"notes.read", "notesRead", "both take the TS name notesRead"}},
		{"two names of one camel form apart", []wiregen.Endpoint{get("notes.read", "/api/a"), get("other", "/api/c"), get("notes.Read", "/api/b")}, []string{"notes.read", "notes.Read", "notesRead"}},
		{"an empty part", []wiregen.Endpoint{get("notes..read", "/api/a")}, []string{`"notes..read"`, "empty"}},
		{"a leading dot", []wiregen.Endpoint{get(".read", "/api/a")}, []string{`".read"`, "empty"}},
		{"a trailing dot", []wiregen.Endpoint{get("notes.", "/api/a")}, []string{`"notes."`, "empty"}},
		{"a camel form that is no identifier", []wiregen.Endpoint{get("notes.re-ad", "/api/a")}, []string{`"notes.re-ad"`, "notesRe-ad", "valid, unreserved TS identifier"}},
		{"a reserved camel form", []wiregen.Endpoint{get("delete", "/api/a")}, []string{`"delete"`, "valid, unreserved TS identifier"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireGenerateError(t, newEndpointRegistry(tc.eps...), tc.wants...)
		})
	}
}

// TestDefaultTransportImport: the client calls @cplieger/reactive/fetch
// unless WithTransportImport names another module.
func TestDefaultTransportImport(t *testing.T) {
	r := newTestRegistry()
	r.Endpoints = []wiregen.Endpoint{get("getItem", "/api/item")}
	out := mustGen(t, r.clientFile)
	want := "import { clientRequest } from \"@cplieger/reactive/fetch\";\n" +
		"import type { ClientResult, EndpointSpec } from \"@cplieger/reactive/fetch\";\n"
	if !strings.Contains(out, want) {
		t.Errorf("client without WithTransportImport does not import %q:\n%s", want, out)
	}
	r.opts = []wiregen.Option{wiregen.WithTransportImport("./transport.js")}
	if out := mustGen(t, r.clientFile); !strings.Contains(out, "import { clientRequest } from \"./transport.js\";\n") || strings.Contains(out, "@cplieger/reactive/fetch") {
		t.Errorf("client with WithTransportImport(./transport.js) imports another module:\n%s", out)
	}
}
