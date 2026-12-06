package wiregen_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/clash"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
)

// unitHTTPWire stands in for @cplieger/httpwire, which the unit tests run
// without installing: no unit case answers an error envelope, so a call
// means the case belongs under the integration tag.
const unitHTTPWire = `export function decodeEnvelope(): never {
  throw new Error("decodeEnvelope needs the installed @cplieger/httpwire: run this case under the integration tag");
}
`

const unitHTTPWireHooks = `import { registerHooks } from "node:module";
registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === "@cplieger/httpwire") {
      return { url: new URL("./httpwire.ts", import.meta.url).href, shortCircuit: true };
    }
    return nextResolve(specifier, context);
  },
});
`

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
		"httpwire.ts":     unitHTTPWire,
		"hooks.mjs":       unitHTTPWireHooks,
		"main.ts":         main,
	})
	cmd := exec.CommandContext(t.Context(), nodeBin(t), append(slices.Clone(nodeArgs), "--import", "./hooks.mjs", "main.ts")...)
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
	r := newEndpointRegistry(t,
		httpwire.Endpoint{Name: "readNote", Method: "GET", Path: "/api/notes/{id}", Params: typ[client.ItemParams](), Response: typ[client.Item]()},
		httpwire.Endpoint{Name: "dropNote", Method: "DELETE", Path: "/api/notes"},
		httpwire.Endpoint{Name: "noteFeed", Method: "GET", Path: "/api/notes/feed", Kind: httpwire.Stream},
		httpwire.Endpoint{Name: "noteImage", Method: "GET", Path: "/api/notes/image", Kind: httpwire.Raw, ContentTypes: []string{"image/png"}},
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

// TestEndpointsExport: ENDPOINTS holds one entry per endpoint keyed by its
// name, sorted by name, each with the name, method, path template,
// decode, error codes and success statuses, the primary first: the shape
// a fake server answers from.
func TestEndpointsExport(t *testing.T) {
	job := typ[client.Job]()
	r := newEndpointRegistry(t,
		httpwire.Endpoint{
			Name: "notes.read", Method: "GET", Path: "/api/notes/{id}", Params: typ[client.ItemParams](), Response: typ[client.Item](),
			Errors: []httpserver.ErrorCode{"not_found", "rate_limited"},
		},
		httpwire.Endpoint{
			Name: "users.register", Method: "POST", Path: "/api/users", Request: typ[client.StartRequest](),
			Status: 201, Response: job, Successes: []httpwire.Success{{Status: 200, Response: job}},
			Errors: []httpserver.ErrorCode{"bad_request"},
		},
		httpwire.Endpoint{
			Name: "events.wait", Method: "GET", Path: "/api/events/wait", Response: typ[client.Position](),
			Successes: []httpwire.Success{{Status: 204}}, Errors: []httpserver.ErrorCode{"held_limit"},
		},
		httpwire.Endpoint{Name: "events.stream", Method: "GET", Path: "/api/events", Kind: httpwire.Stream},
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
		`["events.stream","events.wait","notes.read","users.register"]`,
		`{"name":"events.stream","method":"GET","path":"/api/events","codes":["internal_error"],"statuses":[200],"decode":"function"}`,
		`{"name":"events.wait","method":"GET","path":"/api/events/wait","codes":["held_limit"],"statuses":[200,204],"decode":"function"}`,
		`{"name":"notes.read","method":"GET","path":"/api/notes/{id}","codes":["not_found","rate_limited"],"statuses":[200],"decode":"function"}`,
		`{"name":"users.register","method":"POST","path":"/api/users","codes":["bad_request"],"statuses":[201,200],"decode":"function"}`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("ENDPOINTS:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	t.Run("a type named ENDPOINTS refused", func(t *testing.T) {
		r := newEndpointRegistry(t, get("getItem", "/api/item"))
		r.Types = append(r.Types, wiregen.TypeRef[clash.ENDPOINTS]())
		requireGenerateError(t, r, "the client module and type "+clashPkg+".ENDPOINTS both emit the TS identifier ENDPOINTS")
	})
}

// TestRowNameIsOperationID: an endpoint's name is its operationId as given,
// and its TS names come from the camel join of its dot-separated parts.
func TestRowNameIsOperationID(t *testing.T) {
	read := httpwire.Endpoint{
		Name: "notes.read", Method: "GET", Path: "/api/notes/{id}", Params: typ[client.ItemParams](), Response: typ[client.Item](),
	}
	r := newEndpointRegistry(t, read, httpwire.Endpoint{Name: "notes.delete", Method: "DELETE", Path: "/api/notes"})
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
			"const notesReadCodes = [\"internal_error\"] as const;",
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
		eps   []httpwire.Endpoint
		wants []string
	}{
		{"two names of one camel form", []httpwire.Endpoint{get("notes.read", "/api/a"), get("notesRead", "/api/b")}, []string{"notes.read", "notesRead", "both take the TS name notesRead"}},
		{"two names of one camel form apart", []httpwire.Endpoint{get("notes.read", "/api/a"), get("other", "/api/c"), get("notes.Read", "/api/b")}, []string{"notes.read", "notes.Read", "notesRead"}},
		{"an empty part", []httpwire.Endpoint{get("notes..read", "/api/a")}, []string{`"notes..read"`, "empty"}},
		{"a leading dot", []httpwire.Endpoint{get(".read", "/api/a")}, []string{`".read"`, "empty"}},
		{"a trailing dot", []httpwire.Endpoint{get("notes.", "/api/a")}, []string{`"notes."`, "empty"}},
		{"a camel form that is no identifier", []httpwire.Endpoint{get("notes.re-ad", "/api/a")}, []string{`"notes.re-ad"`, "notesRe-ad", "valid, unreserved TS identifier"}},
		{"a reserved camel form", []httpwire.Endpoint{get("delete", "/api/a")}, []string{`"delete"`, "valid, unreserved TS identifier"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireGenerateError(t, newEndpointRegistry(t, tc.eps...), tc.wants...)
		})
	}
}

// TestDefaultTransportImport: the client calls @cplieger/reactive/fetch
// unless WithTransportImport names another module.
func TestDefaultTransportImport(t *testing.T) {
	r := newEndpointRegistry(t, get("getItem", "/api/item"))
	r.opts = r.opts[:len(r.opts)-1]
	out := mustGen(t, r.clientFile)
	want := "import { clientRequest } from \"@cplieger/reactive/fetch\";\n" +
		"import type { ClientResult, EndpointSpec, Expect } from \"@cplieger/reactive/fetch\";\n"
	if !strings.Contains(out, want) {
		t.Errorf("client without WithTransportImport does not import %q:\n%s", want, out)
	}
	r.opts = append(r.opts, wiregen.WithTransportImport("./transport.js"))
	if out := mustGen(t, r.clientFile); !strings.Contains(out, "import { clientRequest } from \"./transport.js\";\n") || strings.Contains(out, "@cplieger/reactive/fetch") {
		t.Errorf("client with WithTransportImport(./transport.js) imports another module:\n%s", out)
	}
}

// TestOneRouteModel: routes come from a Table alone, the document lists
// only its paths (OAS 3.1 "OpenAPI Object": with no servers, a path is
// relative to where the document is served), and a types-only registry
// writes no client.
func TestOneRouteModel(t *testing.T) {
	t.Run("the Registry holds no route list", func(t *testing.T) {
		if _, ok := reflect.TypeFor[wiregen.Registry]().FieldByName("Endpoints"); ok {
			t.Error("Registry still has an Endpoints field")
		}
	})
	t.Run("a table document has no servers", func(t *testing.T) {
		doc := decodeDoc(t, mustGen(t, tableRegistry(t, derivedTable(t)).openapiFile))
		if _, ok := doc["servers"]; ok {
			t.Errorf("the document writes root servers %v", doc["servers"])
		}
		for path, item := range obj(doc["paths"]) {
			for method, op := range obj(item) {
				if _, ok := obj(op)["servers"]; ok {
					t.Errorf("%s %s carries operation servers", method, path)
				}
			}
		}
	})
	t.Run("a types-only registry writes no client", func(t *testing.T) {
		r := newTestRegistry()
		r.Types = []wiregen.Type{wiregen.TypeRef[client.Item]()}
		r.Events = []wiregen.Event{{Name: "tick", Data: wiregen.TypeRef[client.Tick]()}}
		dir := t.TempDir()
		if err := r.generate(t.Context(), dir); err != nil {
			t.Fatalf("Generate() = %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "client.gen.ts")); !os.IsNotExist(err) {
			t.Errorf("a types-only registry wrote client.gen.ts (stat err %v)", err)
		}
		if _, err := os.Stat(filepath.Join(dir, "events.gen.ts")); err != nil {
			t.Errorf("events.gen.ts not written: %v", err)
		}
	})
}
