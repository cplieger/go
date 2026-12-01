//go:build integration

package wiregen_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sealed"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// transportTS is the recording transport the generated client imports.
func transportTS(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/client/api-client.ts")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const clientMain = `import { recorded, recordedOpts, respondWith } from "./api-client.js";
import {
  adminUsers, deleteItem, ENDPOINTS, eventsStreamEndpoint, getItem, listHolders, listItems, oidcCallbackEndpoint, poster,
  startJob, startJobEndpoint, thumbnail, usersRegister, waitEvents,
} from "./client.gen.js";
import type { StartJobError } from "./client.gen.js";
import { decodeEventFrame } from "./events.gen.js";

// The row shape @cplieger/httpwire/testing's fake server reads ENDPOINTS as.
interface GeneratedEndpoint<T> {
  readonly name: string;
  readonly method: string;
  readonly path: string;
  readonly decode: (v: unknown, status: number) => T;
  readonly codes: readonly string[];
  readonly statuses: readonly number[];
}
const rows: Readonly<Record<string, GeneratedEndpoint<unknown>>> = ENDPOINTS;

const log = (label: string, v: unknown): void => console.log(label + " " + JSON.stringify(v));
const last = () => recorded[recorded.length - 1];

respondWith((spec) => spec.path.startsWith("/api/items/") && spec.method === "GET"
  ? { status: 200, body: { id: "a/b", name: "n" } }
  : { status: 200, body: [{ id: "1", name: "x" }] });
log("getItem", await getItem({ id: "a/b" }, { timeoutMs: 5000 }));
log("getItem.spec", last());
log("getItem.opts", recordedOpts[recordedOpts.length - 1]);
log("listItems", await listItems({ kind: "movie", limit: 5 }));
log("listItems.spec", last());
await listItems();
log("listItems.bare", last().path);
respondWith(() => ({ status: 200, body: null }));
log("listItems.null", await listItems());
respondWith(() => ({ status: 200, body: [] }));
const holders: readonly string[] = ["a/b", "c"];
log("listHolders.spec", (await listHolders({ path: holders, kind: ["movie", "series"] }), last().path));

respondWith(() => ({ status: 202, body: { id: "job-1" } }));
log("startJob", await startJob({ body: { item: "a" }, idempotencyKey: "k" }));
log("startJob.spec", last());
await startJob({ body: { item: "a" } });
log("startJob.nokey", last().headers ?? null);

const codes: readonly StartJobError[] = startJobEndpoint.codes;
log("startJob.codes", codes);

respondWith(() => ({ status: 429, body: { code: "job_capacity", message: "busy" } }));
const busy = await startJob({ body: { item: "a" } });
log("startJob.429", busy);
if (!busy.ok && busy.failure === "http") {
  const code: StartJobError = busy.code;
  log("startJob.429.code", code);
}
respondWith(() => ({ status: 409, body: { code: "not_listed", message: "no" } }));
log("startJob.409", await startJob({ body: { item: "a" } }));

respondWith(() => ({ status: 204 }));
log("deleteItem", await deleteItem({ id: "x" }));
log("deleteItem.spec", last());
log("adminUsers.spec", (await adminUsers({ key: 7 }), last().path));

respondWith(() => ({ status: 200, body: "jpeg" }));
const p = await poster({ id: "r1" });
log("poster", p.ok && p.data instanceof Blob ? [p.data.type, await p.data.text()] : p);
log("poster.spec", last());

respondWith(() => ({ status: 201, body: { id: "j1" } }));
log("register.201", await usersRegister({ body: { item: "a" } }));
respondWith(() => ({ status: 200, body: { id: "j1" } }));
log("register.200", await usersRegister({ body: { item: "a" } }));
respondWith(() => ({ status: 202, body: { id: "j1" } }));
log("register.202", await usersRegister({ body: { item: "a" } }));
respondWith(() => ({ status: 200, body: { rev: 4 } }));
log("waitEvents.200", await waitEvents());
respondWith(() => ({ status: 204 }));
log("waitEvents.204", await waitEvents());
respondWith(() => ({ status: 200, body: { rev: "x" } }));
log("waitEvents.bad", await waitEvents());
respondWith(() => ({ status: 204 }));
log("thumbnail.204", await thumbnail({ id: "r1" }));
respondWith(() => ({ status: 200, body: "png" }));
const th = await thumbnail({ id: "r1" });
log("thumbnail.200", th.ok && th.data instanceof Blob ? await th.data.text() : th);
respondWith(() => ({ status: 201, body: { id: "1", name: "x" } }));
log("getItem.201", await getItem({ id: "1" }));

log("events.spec", eventsStreamEndpoint.request());
log("oidc.spec", oidcCallbackEndpoint.request());
log("rows", Object.values(rows).map((r) => [r.name, r.statuses]));
log("frame", decodeEventFrame("position", { rev: 3 }));
try {
  decodeEventFrame("nope", {});
} catch (e) {
  log("frame.unknown", (e as Error).message);
}
try {
  decodeEventFrame("tick", { at: "x" });
} catch (e) {
  log("frame.bad", (e as Error).message);
}
`

// clientRegistry is a registry over every kind, with params, a query, a
// query list, a body, a declared header, an array response, no-body
// responses, extra successes and events.
func clientRegistry() *testRegistry {
	r := newTestRegistry(wiregen.WithTransportImport("./api-client.js"))
	params := wiregen.TypeRef[client.ItemParams]()
	internal := wiregen.ErrorRef{Code: "internal_error", Status: 500}
	r.Endpoints = []wiregen.Endpoint{
		{
			Name: "getItem", Method: "GET", Path: "/api/items/{id}", Kind: wiregen.KindJSON,
			Params: params, Successes: []wiregen.Success{{Response: wiregen.TypeRef[client.Item]()}},
			Errors: []wiregen.ErrorRef{{Code: "item_unknown", Status: 404}, internal},
		},
		{
			Name: "listItems", Method: "GET", Path: "/api/items", Kind: wiregen.KindJSON,
			Query: wiregen.TypeRef[client.ListQuery](), Successes: []wiregen.Success{{Response: wiregen.TypeRef[client.Item](), Array: true}},
			Errors: []wiregen.ErrorRef{internal},
		},
		{
			Name: "startJob", Method: "POST", Path: "/api/jobs", Kind: wiregen.KindJSON,
			Request: wiregen.TypeRef[client.StartRequest](), Successes: []wiregen.Success{{Status: 202, Response: wiregen.TypeRef[client.Job]()}},
			Headers: []wiregen.Header{{Name: "Idempotency-Key", Arg: "idempotencyKey", MinBytes: 1, MaxBytes: 255}},
			Errors:  []wiregen.ErrorRef{{Code: "job_capacity", Status: 429}, internal},
		},
		{
			Name: "deleteItem", Method: "DELETE", Path: "/api/items/{id}", Kind: wiregen.KindJSON,
			Params: params, Errors: []wiregen.ErrorRef{internal},
		},
		{
			Name: "adminUsers", Method: "GET", Path: "/api/users", Kind: wiregen.KindJSON,
			Query: wiregen.TypeRef[client.RequiredQuery](), Successes: []wiregen.Success{{Response: wiregen.TypeRef[client.Item](), Array: true}},
		},
		{
			Name: "poster", Method: "GET", Path: "/api/items/{id}/poster", Kind: wiregen.KindRaw,
			Params: params, ContentTypes: []string{"image/jpeg"}, Errors: []wiregen.ErrorRef{internal},
		},
		{
			Name: "users.register", Method: "POST", Path: "/api/users", Kind: wiregen.KindJSON,
			Request:   wiregen.TypeRef[client.StartRequest](),
			Successes: []wiregen.Success{{Status: 201, Response: wiregen.TypeRef[client.Job]()}, {Status: 200, Response: wiregen.TypeRef[client.Job]()}},
			Errors:    []wiregen.ErrorRef{internal},
		},
		{
			Name: "waitEvents", Method: "POST", Path: "/api/events/wait", Kind: wiregen.KindJSON,
			Successes: []wiregen.Success{{Response: wiregen.TypeRef[client.Position]()}, {Status: 204}},
		},
		{
			Name: "thumbnail", Method: "GET", Path: "/api/items/{id}/thumbnail", Kind: wiregen.KindRaw,
			Params: params, ContentTypes: []string{"image/jpeg"}, Successes: []wiregen.Success{{}, {Status: 204}},
		},
		{Name: "events.stream", Method: "GET", Path: "/api/events", Kind: wiregen.KindEventStream},
		{Name: "oidcCallback", Method: "GET", Path: "/api/oidc/callback", Kind: wiregen.KindRedirect},
		{
			Name: "listHolders", Method: "GET", Path: "/api/holders", Kind: wiregen.KindJSON,
			Query: wiregen.TypeRef[client.PathsQuery](), Successes: []wiregen.Success{{Response: wiregen.TypeRef[client.Item](), Array: true}},
		},
	}
	r.Events = []wiregen.Event{
		{Name: "position", Data: wiregen.TypeRef[client.Position]()},
		{Name: "tick", Data: wiregen.TypeRef[client.Tick]()},
	}
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Kind]()}
	r.ErrorEnvelope = wiregen.TypeRef[client.ErrorBody]()
	return r
}

// TestClientAgainstTransport compiles the generated client against a
// transport exporting only clientRequest, EndpointSpec and ClientResult, and
// runs every endpoint kind through it under node.
func TestClientAgainstTransport(t *testing.T) {
	out := runTS(t, clientRegistry(), map[string]string{"api-client.ts": transportTS(t), "main.ts": clientMain})
	want := strings.Join([]string{
		`getItem {"ok":true,"status":200,"data":{"id":"a/b","name":"n"},"headers":{}}`,
		`getItem.spec {"method":"GET","path":"/api/items/a%2Fb","answers":{"200":{"body":"json"}},"codes":["item_unknown","internal_error"]}`,
		`getItem.opts {"timeoutMs":5000}`,
		`listItems {"ok":true,"status":200,"data":[{"id":"1","name":"x"}],"headers":{}}`,
		`listItems.spec {"method":"GET","path":"/api/items?kind=movie&limit=5","answers":{"200":{"body":"json"}},"codes":["internal_error"]}`,
		`listItems.bare "/api/items"`,
		`listItems.null {"ok":true,"status":200,"data":[],"headers":{}}`,
		`listHolders.spec "/api/holders?path=a%2Fb&path=c&kind=movie&kind=series"`,
		`startJob {"ok":true,"status":202,"data":{"id":"job-1"},"headers":{}}`,
		`startJob.spec {"method":"POST","path":"/api/jobs","headers":{"Idempotency-Key":"k"},"body":{"kind":"json","value":{"item":"a"}},"answers":{"202":{"body":"json"}},"codes":["job_capacity","internal_error"]}`,
		`startJob.nokey {}`,
		`startJob.codes ["job_capacity","internal_error"]`,
		`startJob.429 {"ok":false,"failure":"http","status":429,"code":"job_capacity","envelope":{"code":"job_capacity","message":"busy"},"headers":{}}`,
		`startJob.429.code "job_capacity"`,
		`startJob.409 {"ok":false,"failure":"decode","status":409,"envelope":{"code":"not_listed","message":"no"},"headers":{}}`,
		`deleteItem {"ok":true,"status":204,"headers":{}}`,
		`deleteItem.spec {"method":"DELETE","path":"/api/items/x","answers":{"204":{"body":"none"}},"codes":["internal_error"]}`,
		`adminUsers.spec "/api/users?key=7"`,
		`poster ["image/jpeg","jpeg"]`,
		`poster.spec {"method":"GET","path":"/api/items/r1/poster","answers":{"200":{"body":"bytes","types":["image/jpeg"]}},"codes":["internal_error"]}`,
		`register.201 {"ok":true,"status":201,"data":{"id":"j1"},"headers":{}}`,
		`register.200 {"ok":true,"status":200,"data":{"id":"j1"},"headers":{}}`,
		`register.202 {"ok":false,"failure":"decode","status":202,"headers":{}}`,
		`waitEvents.200 {"ok":true,"status":200,"data":{"rev":4},"headers":{}}`,
		`waitEvents.204 {"ok":true,"status":204,"headers":{}}`,
		`waitEvents.bad {"ok":false,"failure":"decode","status":200,"headers":{}}`,
		`thumbnail.204 {"ok":true,"status":204,"headers":{}}`,
		`thumbnail.200 "png"`,
		`getItem.201 {"ok":false,"failure":"decode","status":201,"headers":{}}`,
		`events.spec {"method":"GET","path":"/api/events","answers":{"200":{"body":"bytes","types":["text/event-stream"]}},"codes":[]}`,
		`oidc.spec {"method":"GET","path":"/api/oidc/callback","answers":{"302":{"body":"none"}},"codes":[]}`,
		`rows [["adminUsers",[200]],["deleteItem",[204]],["events.stream",[200]],["getItem",[200]],["listHolders",[200]],["listItems",[200]],` +
			`["oidcCallback",[302]],["poster",[200]],["startJob",[202]],["thumbnail",[200,204]],["users.register",[201,200]],["waitEvents",[200,204]]]`,
		`frame {"event":"position","data":{"rev":3}}`,
		`frame.unknown "unknown event \"nope\""`,
		`frame.bad "$.tick.at: expected number, got string"`,
		"",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
}

// TestClientRefusedByTypes pins what the generated types forbid: each
// fixture must fail tsc naming its cause.
func TestClientRefusedByTypes(t *testing.T) {
	importing := func(body string) string {
		return `import { getItem, listItems, startJob } from "./client.gen.js";
import type { StartJobError } from "./client.gen.js";
void getItem; void listItems; void startJob;
` + body
	}
	cases := []struct {
		name, main, want string
		transport        func(string) string
	}{
		{"header argument on an endpoint without it", importing(`void listItems({ idempotencyKey: "k" });`), "idempotencyKey", nil},
		{"code outside the union", importing(`const e: StartJobError = "item_unknown"; void e;`), `"item_unknown"`, nil},
		{"one value for a query list", `import { listHolders } from "./client.gen.js";
void listHolders({ path: "a" });
`, "readonly string[]", nil},
		{"a query list of another element type", `import { listHolders } from "./client.gen.js";
void listHolders({ kind: ["film"] });
`, `"film"`, nil},
		{"function for an event stream", `import { eventsStream } from "./client.gen.js"; void eventsStream;`, "eventsStream", nil},
		{"function for a redirect", `import { oidcCallback } from "./client.gen.js"; void oidcCallback;`, "oidcCallback", nil},
		{"required param missing", importing(`void getItem({});`), "id", nil},
		{"transport without codes", importing(""), "codes", func(ts string) string {
			return strings.Replace(ts, "  readonly codes: readonly string[];\n", "", 1)
		}},
		{"transport without answers", importing(""), "answers", func(ts string) string {
			return strings.Replace(ts, "  readonly answers: Readonly<Record<number, AnswerShape>>;\n", "", 1)
		}},
		{"transport without clientRequest", importing(""), "clientRequest", func(ts string) string {
			return strings.Replace(ts, "export function clientRequest<", "export function clientRequestV3<", 1)
		}},
		{"transport naming its result ApiResult", importing(""), "ClientResult", func(ts string) string {
			return strings.ReplaceAll(ts, "ClientResult", "ApiResult")
		}},
		{"transport whose decode takes no status", importing(""), "Target signature provides too few arguments", func(ts string) string {
			ts = strings.Replace(ts, "export type Decoder<T> = (v: unknown, status: number) => T;", "export type Decoder<T> = (v: unknown) => T;", 1)
			return strings.Replace(ts, "decode(body, answer.status)", "decode(body)", 1)
		}},
		{"a code read before narrowing to an http failure", importing(`const r = await startJob({ body: { item: "a" } });
if (!r.ok) {
  const c: StartJobError = r.code;
  void c;
}
`), "code", nil},
		{"ENDPOINTS keyed by the TS name", `import { ENDPOINTS } from "./client.gen.js";
void ENDPOINTS.usersRegister;
`, "usersRegister", nil},
		{"bodiless status in the union", `import { waitEvents } from "./client.gen.js";
import type { Position } from "./types.gen.js";
const r = await waitEvents();
if (r.ok) {
  const p: Position = r.data;
  void p;
}
`, "Position | undefined", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			transport := transportTS(t)
			if tc.transport != nil {
				transport = tc.transport(transport)
			}
			tscFails(t, clientRegistry(), map[string]string{"api-client.ts": transport, "main.ts": tc.main}, tc.want)
		})
	}
}

const unsafePathMain = `import { recorded } from "./api-client.js";
import { notesRead } from "./client.gen.js";

for (const id of ["..", ".", ""]) {
  const before = recorded.length;
  const r = await notesRead({ id });
  console.log(JSON.stringify([id, r, recorded.length - before]));
}
for (const id of ["a.b", "...", "%2E"]) {
  await notesRead({ id });
  console.log(JSON.stringify([id, recorded[recorded.length - 1]?.path]));
}
`

// TestUnsafePathArguments: a path argument the URL parser would drop or
// pop (WHATWG URL dot-segment removal) answers invalid before any request,
// and every other argument is sent as one percent-encoded segment.
func TestUnsafePathArguments(t *testing.T) {
	r := tableRegistry(t, derivedTable(t))
	r.opts = append(r.opts, wiregen.WithTransportImport("./api-client.js"))
	out := runHTTPWireTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": unsafePathMain})
	invalid := `{"ok":false,"failure":"invalid","status":0}`
	want := strings.Join([]string{
		`["..",` + invalid + `,0]`,
		`[".",` + invalid + `,0]`,
		`["",` + invalid + `,0]`,
		`["a.b","/api/notes/a.b"]`,
		`["...","/api/notes/..."]`,
		`["%2E","/api/notes/%252E"]`,
		"",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
}

const specShapeMain = `import {
  archiveExportEndpoint, authSsoEndpoint, coversGetEndpoint, eventsStreamEndpoint, filesGetEndpoint, jobsStartEndpoint,
  keysRotateEndpoint, notesListEndpoint, notesReadEndpoint, notesRecentEndpoint, notesRemoveEndpoint, notesSaveEndpoint,
  usersRegisterEndpoint,
} from "./client.gen.js";

console.log(JSON.stringify({
  "notes.list": notesListEndpoint.request({ limit: 2 }),
  "notes.read": notesReadEndpoint.request({ id: "n/1" }),
  "notes.save": notesSaveEndpoint.request({ id: "n1", body: { text: "t" }, ifMatch: "0000000000000000.1" }),
  "notes.remove": notesRemoveEndpoint.request({ id: "n1" }),
  "notes.recent": notesRecentEndpoint.request(),
  "jobs.start": jobsStartEndpoint.request({ body: { kind: "x" }, idempotencyKey: "k1" }),
  "users.register": usersRegisterEndpoint.request({ body: { name: "n" } }),
  "archive.export": archiveExportEndpoint.request(),
  "covers.get": coversGetEndpoint.request({ id: "c1", ifNoneMatch: "\"v1\"" }),
  "auth.sso": authSsoEndpoint.request(),
  "events.stream": eventsStreamEndpoint.request(),
  "keys.rotate": keysRotateEndpoint.request(),
  "files.get": filesGetEndpoint.request({ name: "a.txt" }),
}));
`

// TestEndpointSpecShape holds each fixture row's request() to the
// client contract's EndpointSpec (draft 2): exactly method, path, headers
// when any, a body only on a JSON-request row, answers per declared status
// from its kind and media types, ifNoneMatch when given, and codes.
func TestEndpointSpecShape(t *testing.T) {
	d := derivedTable(t)
	r := tableRegistry(t, d)
	r.opts = append(r.opts, wiregen.WithTransportImport("./api-client.js"))
	out := runHTTPWireTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": specShapeMain})
	var got map[string]map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("node output %q: %v", out, err)
	}
	codes := map[string][]any{}
	for _, ep := range tableRows(d) {
		for _, c := range ep.Errors {
			codes[ep.Name] = append(codes[ep.Name], string(c))
		}
	}
	json200 := `{"200": {"body": "json"}}`
	bytes200 := func(types string) string { return `{"200": {"body": "bytes", "types": ` + types + `}}` }
	want := map[string]string{
		"notes.list":     `{"method": "GET", "path": "/api/notes?limit=2", "answers": ` + json200 + `}`,
		"notes.read":     `{"method": "GET", "path": "/api/notes/n%2F1", "answers": ` + json200 + `}`,
		"notes.save":     `{"method": "PUT", "path": "/api/notes/n1", "headers": {"If-Match": "\"0000000000000000.1\""}, "body": {"kind": "json", "value": {"text": "t"}}, "answers": ` + json200 + `}`,
		"notes.remove":   `{"method": "DELETE", "path": "/api/notes/n1", "answers": {"204": {"body": "none"}}}`,
		"notes.recent":   `{"method": "GET", "path": "/api/notes/recent", "answers": {"200": {"body": "json"}, "204": {"body": "none"}}}`,
		"jobs.start":     `{"method": "POST", "path": "/api/jobs", "headers": {"Idempotency-Key": "\"k1\""}, "body": {"kind": "json", "value": {"kind": "x"}}, "answers": {"202": {"body": "json"}}}`,
		"users.register": `{"method": "POST", "path": "/api/users", "body": {"kind": "json", "value": {"name": "n"}}, "answers": {"201": {"body": "json"}, "200": {"body": "json"}}}`,
		"archive.export": `{"method": "GET", "path": "/api/archive", "answers": ` + bytes200(`["application/zip", "application/gzip"]`) + `}`,
		"covers.get":     `{"method": "GET", "path": "/api/covers/c1", "answers": ` + bytes200(`["image/jpeg", "image/png"]`) + `, "ifNoneMatch": "\"v1\""}`,
		"auth.sso":       `{"method": "GET", "path": "/api/auth/sso", "answers": {"303": {"body": "none"}}}`,
		"events.stream":  `{"method": "GET", "path": "/api/events", "answers": ` + bytes200(`["text/event-stream"]`) + `}`,
		"keys.rotate":    `{"method": "POST", "path": "/api/keys/rotate", "answers": ` + json200 + `}`,
		"files.get":      `{"method": "GET", "path": "/api/files/a.txt", "answers": ` + bytes200(`["application/octet-stream"]`) + `}`,
	}
	for name, spec := range want {
		t.Run(name, func(t *testing.T) {
			var w map[string]any
			if err := json.Unmarshal([]byte(spec), &w); err != nil {
				t.Fatal(err)
			}
			w["codes"] = codes[name]
			if w["codes"] == nil {
				w["codes"] = []any{}
			}
			if !reflect.DeepEqual(got[name], w) {
				t.Errorf("spec = %v\nwant   %v", got[name], w)
			}
		})
	}
}

// queryPathsMain prints the path notesList sends for each label list in
// CASES, with the cursor at the same index of CURSORS when one is given.
const queryPathsMain = `import { recorded, respondWith } from "./api-client.ts";
import { notesList } from "./client.gen.ts";
const cases: string[][] = JSON.parse(process.env.CASES ?? "[]");
const cursors: (string | null)[] = JSON.parse(process.env.CURSORS ?? "[]");
respondWith(() => ({ status: 200, body: { items: [], offset: 0, total: 0 } }));
for (const [i, label] of cases.entries()) {
  const cursor = cursors[i] ?? undefined;
  await notesList(cursor === undefined ? { label, limit: 1 } : { label, cursor, limit: 1 });
  console.log(recorded.at(-1)?.path);
}
`

// TestQueryStringsThroughBinder: the query the generated client builds
// decodes, in httpwire's binder at the pin, to the values the client was
// given, a list value holding a comma or non-ASCII text and a cursor
// WithSealer sealed among them.
func TestQueryStringsThroughBinder(t *testing.T) {
	cases := [][]string{
		{"a,b"},
		{""},
		{"größe", "日本"},
		{"a&b=c", "+ %20", "#x"},
		{"a", "a"},
	}
	var got struct {
		labels   []string
		position []byte
	}
	list := httpwire.Bind("notes.list", func(_ context.Context, c httpwire.Call[none, table.NotesQuery, none, none]) (httpwire.List[table.Note], error) {
		got.labels, got.position = labelStrings(c.Query.Labels), c.Position
		note := table.Note{ID: "n1", Text: "t"}
		if c.Position != nil {
			return httpwire.List[table.Note]{Items: []table.Note{note}, Total: 1}, nil
		}
		next, err := c.SealNext([]byte(positionOf(got.labels)))
		if err != nil {
			return httpwire.List[table.Note]{}, err
		}
		return httpwire.List[table.Note]{Items: []table.Note{note}, NextCursor: next, Total: 2}, nil
	})
	// productBindings binds notes.list first; New refuses the set if not.
	bindings := append([]httpwire.Binding{list}, productBindings()[1:]...)
	var key [32]byte
	key[0] = 1
	opts := append(productOptions(t), httpwire.WithSchema(generatedDoc(t, table.Table(), table.GuardCodes)), httpwire.WithSealer(sealed.New(key)))
	api, err := httpwire.New(table.Table(), bindings, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	casesJSON, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	paths := func(cursors []*string) []string {
		t.Helper()
		c, err := json.Marshal(cursors)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("CASES", string(casesJSON))
		t.Setenv("CURSORS", string(c))
		_, out := recordedClient(t, tableRegistry(t, derivedTable(t)), queryPathsMain)
		lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		if len(lines) != len(cases) {
			t.Fatalf("node printed %d paths for %d cases:\n%s", len(lines), len(cases), out)
		}
		return lines
	}
	serve := func(path string) []byte {
		t.Helper()
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, http.NoBody))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body)
		}
		return rec.Body.Bytes()
	}
	cursors := make([]*string, len(cases))
	for i, path := range paths(cursors) {
		var page struct {
			NextCursor string `json:"next_cursor"`
		}
		if err := json.Unmarshal(serve(path), &page); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.labels, cases[i]) || got.position != nil {
			t.Errorf("GET %s: the handler read labels %q at position %q, want %q on the first page", path, got.labels, got.position, cases[i])
		}
		if page.NextCursor == "" {
			t.Fatalf("GET %s answered no next_cursor", path)
		}
		cursors[i] = &page.NextCursor
	}
	for i, path := range paths(cursors) {
		serve(path)
		if want := positionOf(cases[i]); !slices.Equal(got.labels, cases[i]) || string(got.position) != want {
			t.Errorf("GET %s: the handler read labels %q at position %q, want %q at %q", path, got.labels, got.position, cases[i], want)
		}
	}
}

func labelStrings(l table.Labels) []string {
	out := make([]string, len(l))
	for i, v := range l {
		out[i] = string(v)
	}
	return out
}

// positionOf is the position the first page seals for labels, which the
// cursor's page must read back.
func positionOf(labels []string) string {
	b, _ := json.Marshal(labels)
	return "pos:" + string(b)
}
