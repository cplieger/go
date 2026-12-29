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

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/clash"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
)

// unitHTTPWire stands in for @cplieger/httpwire, which the unit tests run
// without installing: no unit case answers an error envelope, so a call of
// decodeEnvelope means the case belongs under the integration tag.
const unitHTTPWire = `export function decodeEnvelope(): never {
  throw new Error("decodeEnvelope needs the installed @cplieger/httpwire: run this case under the integration tag");
}
type Version = { readonly major: number; readonly minor: number };
export function parseApiVersion(text: string): Version | undefined {
  const m = /^([0-9]+)\.([0-9]+)$/.exec(text);
  return m === null ? undefined : { major: Number(m[1]), minor: Number(m[2]) };
}
export function apiVersionServes(server: Version, built: Version): boolean {
  return server.major === built.major && server.minor >= built.minor;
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
	dir := nodeModules(t, t.Context(), r, map[string]string{
		"api-client.ts":      string(transport),
		"httpwire.ts":        unitHTTPWire,
		"httpwire-hooks.mjs": unitHTTPWireHooks,
		"main.ts":            main,
	})
	cmd := exec.CommandContext(t.Context(), nodeBin(t), append(slices.Clone(nodeArgs), "--import", "./httpwire-hooks.mjs", "main.ts")...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
}

// TestDescriptorDecodeTakesStatus: every descriptor's decode takes the
// answer's status beside its body and throws a TypeError on a status the
// endpoint does not declare, a one-status endpoint included, which the
// transport reports as a decode failure. The error names the statuses the
// endpoint declares, never the one it got, a value read from the answer.
func TestDescriptorDecodeTakesStatus(t *testing.T) {
	r := newEndpointRegistry(t,
		httpwire.Endpoint{Name: "notes.get", Method: "GET", Path: "/api/notes/{id}", Params: typ[client.ItemParams](), Response: typ[client.Item]()},
		httpwire.Endpoint{Name: "notes.delete", Method: "DELETE", Path: "/api/notes"},
		httpwire.Endpoint{Name: "note.feed", Method: "GET", Path: "/api/feed", Kind: httpwire.Stream},
		httpwire.Endpoint{Name: "note.image", Method: "GET", Path: "/api/image", Kind: httpwire.Raw, ContentTypes: []string{"image/png"}},
	)
	main := `import { notesDeleteEndpoint, noteFeedEndpoint, noteImageEndpoint, notesGetEndpoint } from "./client.gen.ts";
const tries: [string, (v: unknown, status: number) => unknown, unknown, number][] = [
  ["read 200", notesGetEndpoint.decode, { id: "1", name: "n" }, 200],
  ["read 201", notesGetEndpoint.decode, { id: "1", name: "n" }, 201],
  ["drop 204", notesDeleteEndpoint.decode, undefined, 204],
  ["drop 200", notesDeleteEndpoint.decode, undefined, 200],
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
	for _, c := range []struct{ label, declared string }{{"read 201", "200"}, {"drop 200", "204"}, {"feed 204", "200"}, {"image 206", "200"}} {
		t.Run(c.label, func(t *testing.T) {
			if v, want := got[c.label], "$: expected status "+c.declared; v.Threw != "TypeError" || v.Message != want {
				t.Errorf("decode = %+v, want a TypeError %q", v, want)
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
			Name: "notes.get", Method: "GET", Path: "/api/notes/{id}", Params: typ[client.ItemParams](), Response: typ[client.Item](),
			Codes: []errcode.Code{"item_unknown"},
		},
		httpwire.Endpoint{
			Name: "users.register", Method: "POST", Path: "/api/users/register", Request: typ[client.StartRequest](),
			Status: 201, Response: job, Successes: []httpwire.Success{{Status: 200, Response: job}},
			Codes: []errcode.Code{"job_capacity"},
		},
		httpwire.Endpoint{
			Name: "events.wait", Method: "GET", Path: "/api/events/wait", Response: typ[client.Position](),
			Successes: []httpwire.Success{{Status: 204}},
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
	// codes is each row's union as Derive filled its Errors.
	codes := func(name string) string {
		i := slices.IndexFunc(r.Table.Endpoints, func(e httpwire.Endpoint) bool { return e.Name == name })
		return jsonOf(t, r.Table.Endpoints[i].Errors)
	}
	want := []string{
		`["events.stream","events.wait","notes.get","users.register"]`,
		`{"name":"events.stream","method":"GET","path":"/api/events","codes":` + codes("events.stream") + `,"statuses":[200],"decode":"function"}`,
		`{"name":"events.wait","method":"GET","path":"/api/events/wait","codes":` + codes("events.wait") + `,"statuses":[200,204],"decode":"function"}`,
		`{"name":"notes.get","method":"GET","path":"/api/notes/{id}","codes":` + codes("notes.get") + `,"statuses":[200],"decode":"function"}`,
		`{"name":"users.register","method":"POST","path":"/api/users/register","codes":` + codes("users.register") + `,"statuses":[201,200],"decode":"function"}`,
	}
	if !strings.HasPrefix(codes("notes.get"), `["item_unknown",`) || !strings.HasPrefix(codes("users.register"), `["job_capacity",`) {
		t.Errorf("a row's union does not lead with its own code: %s, %s", codes("notes.get"), codes("users.register"))
	}
	if !slices.Equal(got, want) {
		t.Errorf("ENDPOINTS:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	t.Run("a type named ENDPOINTS refused", func(t *testing.T) {
		r := newEndpointRegistry(t, get("items.get", "/api/item"))
		r.Types = append(r.Types, wiregen.TypeRef[clash.ENDPOINTS]())
		requireGenerateError(t, r, "the client module and type "+clashPkg+".ENDPOINTS both emit the TS identifier ENDPOINTS")
	})
}

// TestRowNameIsOperationID: an endpoint's name is its operationId as given,
// and its TS names come from the camel join of its dot-separated parts.
func TestRowNameIsOperationID(t *testing.T) {
	read := httpwire.Endpoint{
		Name: "notes.get", Method: "GET", Path: "/api/notes/{id}", Params: typ[client.ItemParams](), Response: typ[client.Item](),
	}
	r := newEndpointRegistry(t, read, httpwire.Endpoint{Name: "notes.delete", Method: "DELETE", Path: "/api/notes"})
	t.Run("operationId", func(t *testing.T) {
		doc := mustGen(t, r.openapiFile)
		if got := operation(t, doc, "get", "/api/notes/{id}")["operationId"]; got != "notes.get" {
			t.Errorf("operationId = %v, want notes.get", got)
		}
		if got := operation(t, doc, "delete", "/api/notes")["operationId"]; got != "notes.delete" {
			t.Errorf("operationId = %v, want notes.delete", got)
		}
	})
	t.Run("TS names", func(t *testing.T) {
		out := mustGen(t, r.clientFile)
		for _, want := range []string{
			"export interface NotesGetArgs {",
			"const notesGetCodes = [\"invalid_path\", ",
			"export type NotesGetError = (typeof notesGetCodes)[number];",
			"export const notesGetEndpoint = {\n  name: \"notes.get\",\n",
			"export function notesGet(args: NotesGetArgs, opts?: ClientOpts)",
			"export function notesDelete(opts?: ClientOpts)",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("client missing %q:\n%s", want, out)
			}
		}
	})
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
