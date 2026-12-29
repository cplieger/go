//go:build integration

package wiregen_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpwire"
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

var clientMain = `import { json, marked, recorded, recordedOpts, respondWith, type StorableSpec } from "./api-client.js";
import {
  adminUsers, itemsDelete, ENDPOINTS, eventsStreamEndpoint, itemsGet, listHolders, listItems, oidcCallbackEndpoint, itemsPoster,
  startJob, startJobEndpoint, itemsThumbnail, usersRegister, eventsWait,
} from "./client.gen.js";
import type { StartJobError } from "./client.gen.js";
import { decodeEventFrame } from "./events.gen.js";

// The row shape @cplieger/httpwire/testing's fake server reads ENDPOINTS as,
// with the request() a caller stores specs from.
interface GeneratedEndpoint<T> {
  readonly name: string;
  readonly method: string;
  readonly path: string;
  readonly request: (...args: never[]) => StorableSpec | undefined;
  readonly decode: (v: unknown, status: number) => T;
  readonly codes: readonly string[];
  readonly statuses: readonly number[];
}
const rows: Readonly<Record<string, GeneratedEndpoint<unknown>>> = ENDPOINTS;

` + specProjectionTS() + `const log = (label: string, v: unknown): void => console.log(label + " " + JSON.stringify(v));
const last = () => {
  const spec = recorded.at(-1);
  if (spec === undefined) throw new Error("no request recorded");
  return spec;
};

respondWith((spec) => marked(json(spec.path.startsWith("/api/items/") && spec.method === "GET"
  ? { status: 200, body: { id: "a?b", name: "n" } }
  : { status: 200, body: [{ id: "1", name: "x" }] })));
log("itemsGet", await itemsGet({ id: "a?b" }, { timeoutMs: 5000 }));
log("itemsGet.spec", owned(last()));
log("itemsGet.added", owned({ ...last(), later: 1 }));
log("itemsGet.removed", owned({ ...last(), raw: true }));
log("itemsGet.opts", recordedOpts[recordedOpts.length - 1]);
log("listItems", await listItems({ kind: "movie", limit: 5 }));
log("listItems.spec", owned(last()));
await listItems();
log("listItems.bare", last().path);
respondWith(() => marked(json({ status: 200, body: null })));
log("listItems.null", await listItems());
respondWith(() => marked(json({ status: 200, body: [] })));
const holders: readonly string[] = ["a/b", "c"];
log("listHolders.spec", (await listHolders({ path: holders, kind: ["movie", "series"] }), last().path));

respondWith(() => marked(json({ status: 202, body: { id: "job-1" } })));
log("startJob", await startJob({ body: { item: "a" } }));
log("startJob.spec", owned(last()));

const codes: readonly StartJobError[] = startJobEndpoint.codes;
log("startJob.codes", codes);

respondWith(() => marked(json({ status: 429, body: { code: "job_capacity", message: "busy", remediation: "Wait for a job to finish.", request_id: "req-1" } })));
const busy = await startJob({ body: { item: "a" } });
log("startJob.429", busy);
if (!busy.ok && busy.failure === "http") {
  const code: StartJobError = busy.code;
  log("startJob.429.code", code);
}
respondWith(() => marked(json({ status: 409, body: { code: "not_listed", message: "no", remediation: "Ask an admin.", request_id: "req-2" } })));
log("startJob.409", await startJob({ body: { item: "a" } }));
respondWith(() => marked(json({ status: 429, body: { code: "job_capacity", message: "busy", remediation: "Wait.", request_id: "req-3", retry_after_ms: -1 } })));
log("startJob.429.malformed", await startJob({ body: { item: "a" } }));

respondWith(() => marked({ status: 204 }));
log("itemsDelete", await itemsDelete({ id: "x" }));
log("itemsDelete.spec", owned(last()));
respondWith(() => marked({ status: 204, body: "x" }));
log("itemsDelete.body", await itemsDelete({ id: "x" }));
log("adminUsers.spec", (await adminUsers({ key: 7 }), last().path));

respondWith(() => marked({ status: 200, body: "jpeg", headers: [["Content-Type", "image/jpeg"]] }));
const p = await itemsPoster({ id: "r1" });
log("poster", p.ok && p.data instanceof Blob ? [p.data.type, await p.data.text()] : p);
log("poster.spec", owned(last()));

respondWith(() => marked(json({ status: 201, body: { id: "j1" } })));
log("register.201", await usersRegister({ body: { item: "a" } }));
respondWith(() => marked(json({ status: 200, body: { id: "j1" } })));
log("register.200", await usersRegister({ body: { item: "a" } }));
respondWith(() => marked(json({ status: 202, body: { id: "j1" } })));
log("register.202", await usersRegister({ body: { item: "a" } }));
respondWith(() => marked(json({ status: 200, body: { rev: 4 } })));
log("eventsWait.200", await eventsWait());
respondWith(() => marked({ status: 204 }));
log("eventsWait.204", await eventsWait());
respondWith(() => marked(json({ status: 200, body: { rev: "x" } })));
log("eventsWait.bad", await eventsWait());
respondWith(() => marked({ status: 204 }));
log("thumbnail.204", await itemsThumbnail({ id: "r1" }));
respondWith(() => marked({ status: 200, body: "png", headers: [["Content-Type", "image/jpeg"]] }));
const th = await itemsThumbnail({ id: "r1" });
log("thumbnail.200", th.ok && th.data instanceof Blob ? await th.data.text() : th);
respondWith(() => marked(json({ status: 201, body: { id: "1", name: "x" } })));
log("itemsGet.201", await itemsGet({ id: "1" }));

log("events.spec", owned(eventsStreamEndpoint.request()));
log("oidc.spec", owned(oidcCallbackEndpoint.request()));
log("rows", Object.values(rows).map((r) => [r.name, r.statuses]));
log("frame", decodeEventFrame("position", { rev: 3 }));
log("frame.unknown", decodeEventFrame("nope", {}) === undefined);
try {
  decodeEventFrame("tick", { at: "x" });
} catch (e) {
  log("frame.bad", (e as Error).message);
}
`

// clientRegistry is a registry over every kind, with params, a query, a
// query list, a body, an array response, no-body responses, extra successes
// and events.
func clientRegistry(t testing.TB) *testRegistry {
	params := typ[client.ItemParams]()
	r := newEndpointRegistry(t,
		httpwire.Endpoint{
			Name: "items.get", Method: "GET", Path: "/api/items/{id}", Params: params, Response: typ[client.Item](),
			Codes: []errcode.Code{"item_unknown"},
		},
		httpwire.Endpoint{Name: "list.items", Method: "GET", Path: "/api/items", Query: typ[client.ListQuery](), Response: typ[[]client.Item]()},
		httpwire.Endpoint{
			Name: "start.job", Method: "POST", Path: "/api/start/job", Request: typ[client.StartRequest](), Status: 202, Response: typ[client.Job](),
			Codes: []errcode.Code{"job_capacity"},
		},
		httpwire.Endpoint{Name: "items.delete", Method: "DELETE", Path: "/api/items/{id}", Params: params},
		httpwire.Endpoint{Name: "admin.users", Method: "GET", Path: "/api/users", Query: typ[client.RequiredQuery](), Response: typ[[]client.Item]()},
		httpwire.Endpoint{Name: "items.poster", Method: "GET", Path: "/api/items/{id}/poster", Kind: httpwire.Raw, Params: params, ContentTypes: []string{"image/jpeg"}},
		httpwire.Endpoint{
			Name: "users.register", Method: "POST", Path: "/api/users/register", Request: typ[client.StartRequest](), Status: 201, Response: typ[client.Job](),
			Successes: []httpwire.Success{{Status: 200, Response: typ[client.Job]()}},
		},
		httpwire.Endpoint{Name: "events.wait", Method: "POST", Path: "/api/events/wait", Response: typ[client.Position](), Successes: []httpwire.Success{{Status: 204}}},
		httpwire.Endpoint{
			Name: "items.thumbnail", Method: "GET", Path: "/api/items/{id}/thumbnail", Kind: httpwire.Raw, Params: params, ContentTypes: []string{"image/jpeg"},
			Successes: []httpwire.Success{{Status: 204}},
		},
		httpwire.Endpoint{
			Name: "events.stream", Method: "GET", Path: "/api/events", Kind: httpwire.Stream,
			Events: []httpwire.Event{{Name: "position", Data: typ[client.Position]()}, {Name: "tick", Data: typ[client.Tick]()}},
		},
		httpwire.Endpoint{Name: "oidc.callback", Method: "GET", Path: "/api/oidc/callback", Kind: httpwire.Redirect},
		httpwire.Endpoint{Name: "list.holders", Method: "GET", Path: "/api/holders", Query: typ[client.PathsQuery](), Response: typ[[]client.Item]()},
	)
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Genre]()}
	return r
}

// TestClientAgainstTransport compiles the generated client against a
// transport exporting only clientRequest, EndpointSpec and ClientResult, and
// runs every endpoint kind through it under node.
func TestClientAgainstTransport(t *testing.T) {
	r := clientRegistry(t)
	out := runHTTPWireTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": clientMain})
	// codes and flags are a row's union as Derive filled its Errors, with
	// the catalog's no_effect and pre_lookup codes in union order.
	codes, flags := specCodes(t, r.Table)
	want := strings.Join([]string{
		`itemsGet {"ok":true,"status":200,"data":{"id":"a?b","name":"n"},"headers":{}}`,
		`itemsGet.spec {"method":"GET","path":"/api/items/a%3Fb","operation":"items.get","route":"GET /api/items/{id}","answers":{"200":{"body":"json"}}` + flags("items.get") + `}`,
		`itemsGet.added {"method":"GET","path":"/api/items/a%3Fb","operation":"items.get","route":"GET /api/items/{id}","answers":{"200":{"body":"json"}}` + flags("items.get") + `}`,
		`itemsGet.removed {"method":"GET","path":"/api/items/a%3Fb","operation":"items.get","route":"GET /api/items/{id}","answers":{"200":{"body":"json"}}` + flags("items.get") + `,"raw":true}`,
		`itemsGet.opts {"timeoutMs":5000}`,
		`listItems {"ok":true,"status":200,"data":[{"id":"1","name":"x"}],"headers":{}}`,
		`listItems.spec {"method":"GET","path":"/api/items?kind=movie&limit=5","operation":"list.items","route":"GET /api/items","answers":{"200":{"body":"json"}}` + flags("list.items") + `}`,
		`listItems.bare "/api/items"`,
		`listItems.null {"ok":true,"status":200,"data":[],"headers":{}}`,
		`listHolders.spec "/api/holders?path=a%2Fb&path=c&kind=movie&kind=series"`,
		`startJob {"ok":true,"status":202,"data":{"id":"job-1"},"headers":{}}`,
		`startJob.spec {"method":"POST","path":"/api/start/job","operation":"start.job","route":"POST /api/start/job","body":{"kind":"json","value":{"item":"a"}},"answers":{"202":{"body":"json"}}` + flags("start.job") + `}`,
		`startJob.codes ` + codes("start.job"),
		`startJob.429 {"ok":false,"failure":"http","status":429,"code":"job_capacity","noEffect":true,"preLookup":false,"envelope":{"code":"job_capacity","message":"busy","remediation":"Wait for a job to finish.","request_id":"req-1"},"headers":{},"mayHaveRun":false}`,
		`startJob.429.code "job_capacity"`,
		`startJob.409 {"ok":false,"failure":"refused","status":409,"code":"not_listed","envelope":{"code":"not_listed","message":"no","remediation":"Ask an admin.","request_id":"req-2"},"headers":{},"mayHaveRun":true}`,
		`startJob.429.malformed {"ok":false,"failure":"unexpected","status":429,"headers":{},"mayHaveRun":true}`,
		`itemsDelete {"ok":true,"status":204,"headers":{}}`,
		`itemsDelete.spec {"method":"DELETE","path":"/api/items/x","operation":"items.delete","route":"DELETE /api/items/{id}","answers":{"204":{"body":"none"}}` + flags("items.delete") + `}`,
		`itemsDelete.body {"ok":false,"failure":"decode","status":204,"headers":{},"mayHaveRun":true}`,
		`adminUsers.spec "/api/users?key=7"`,
		`poster ["image/jpeg","jpeg"]`,
		`poster.spec {"method":"GET","path":"/api/items/r1/poster","operation":"items.poster","route":"GET /api/items/{id}/poster","answers":{"200":{"body":"bytes","types":["image/jpeg"]}}` + flags("items.poster") + `}`,
		`register.201 {"ok":true,"status":201,"data":{"id":"j1"},"headers":{}}`,
		`register.200 {"ok":true,"status":200,"data":{"id":"j1"},"headers":{}}`,
		`register.202 {"ok":false,"failure":"decode","status":202,"headers":{},"mayHaveRun":true}`,
		`eventsWait.200 {"ok":true,"status":200,"data":{"rev":4},"headers":{}}`,
		`eventsWait.204 {"ok":true,"status":204,"headers":{}}`,
		`eventsWait.bad {"ok":false,"failure":"decode","status":200,"headers":{},"mayHaveRun":true}`,
		`thumbnail.204 {"ok":true,"status":204,"headers":{}}`,
		`thumbnail.200 "png"`,
		`itemsGet.201 {"ok":false,"failure":"decode","status":201,"headers":{},"mayHaveRun":false}`,
		`events.spec {"method":"GET","path":"/api/events","operation":"events.stream","route":"GET /api/events","answers":{"200":{"body":"bytes","types":["text/event-stream"]}}` + flags("events.stream") + `}`,
		`oidc.spec {"method":"GET","path":"/api/oidc/callback","operation":"oidc.callback","route":"GET /api/oidc/callback","answers":{}` + flags("oidc.callback") + `}`,
		`rows [["admin.users",[200]],["events.stream",[200]],["events.wait",[200,204]],["items.delete",[204]],["items.get",[200]],["items.poster",[200]],` +
			`["items.thumbnail",[200,204]],["list.holders",[200]],["list.items",[200]],["oidc.callback",[302]],["start.job",[202]],["users.register",[201,200]]]`,
		`frame {"event":"position","data":{"rev":3}}`,
		`frame.unknown true`,
		`frame.bad "$.tick.at: expected number, got string"`,
		"",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
}

// specCodes answers, by row name, d's union as JSON and the spec members
// codes, noEffect and preLookup as a descriptor writes them.
func specCodes(t *testing.T, d *httpwire.Table) (codes, flags func(name string) string) {
	t.Helper()
	byName := map[string][3][]string{}
	for _, ep := range d.Endpoints {
		var c [3][]string
		c[0], c[1], c[2] = []string{}, []string{}, []string{}
		for _, code := range ep.Errors {
			c[0] = append(c[0], string(code))
			if s, _ := d.Catalog.Lookup(code); s.NoEffect {
				c[1] = append(c[1], string(code))
			}
			if d.Catalog.PreLookup(code) {
				c[2] = append(c[2], string(code))
			}
		}
		byName[ep.Name] = c
	}
	codes = func(name string) string { return jsonOf(t, byName[name][0]) }
	flags = func(name string) string {
		c := byName[name]
		return `,"codes":` + jsonOf(t, c[0]) + `,"noEffect":` + jsonOf(t, c[1]) + `,"preLookup":` + jsonOf(t, c[2])
	}
	return codes, flags
}

// TestClientRefusedByTypes pins what the generated types forbid: each
// fixture must fail tsc naming its cause.
func TestClientRefusedByTypes(t *testing.T) {
	importing := func(body string) string {
		return `import { itemsGet, listItems, startJob } from "./client.gen.js";
import type { StartJobError } from "./client.gen.js";
void itemsGet; void listItems; void startJob;
` + body
	}
	cases := []struct {
		name, main, want string
		transport        func(string) string
	}{
		{"an argument the endpoint lacks", importing(`void listItems({ idempotencyKey: "k" });`), "idempotencyKey", nil},
		{"code outside the union", importing(`const e: StartJobError = "item_unknown"; void e;`), `"item_unknown"`, nil},
		{"one value for a query list", `import { listHolders } from "./client.gen.js";
void listHolders({ path: "a" });
`, "readonly string[]", nil},
		{"a query list of another element type", `import { listHolders } from "./client.gen.js";
void listHolders({ kind: ["film"] });
`, `"film"`, nil},
		{"function for an event stream", `import { eventsStream } from "./client.gen.js"; void eventsStream;`, "eventsStream", nil},
		{"function for a redirect", `import { oidcCallback } from "./client.gen.js"; void oidcCallback;`, "oidcCallback", nil},
		{"required param missing", importing(`void itemsGet({});`), "id", nil},
		{"transport without codes", importing(""), "codes", func(ts string) string {
			return strings.Replace(ts, "  readonly codes: readonly string[];\n", "", 1)
		}},
		{"transport without answers", importing(""), "answers", func(ts string) string {
			return strings.Replace(ts, "  readonly answers: Readonly<Record<S, AnswerShape>>;\n", "", 1)
		}},
		{"transport without clientRequest", importing(""), "clientRequest", func(ts string) string {
			return strings.ReplaceAll(ts, "export function clientRequest<", "export function clientRequestV3<")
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
		{"bodiless status in the union", `import { eventsWait } from "./client.gen.js";
import type { Position } from "./types.gen.js";
const r = await eventsWait();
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
			tscRefuses(t, httpwireProject(t, clientRegistry(t), map[string]string{"api-client.ts": transport, "main.ts": tc.main}), tc.want)
		})
	}
}

const unsafePathMain = `import { recorded } from "./api-client.js";
import { notesGet } from "./client.gen.js";

for (const id of ["..", ".", "", "\uD800", "a\uDC00"]) {
  const before = recorded.length;
  const r = await notesGet({ id });
  console.log(JSON.stringify([id, r, recorded.length - before]));
}
for (const id of ["a.b", "...", "%2E", "\uD83D\uDE00"]) {
  await notesGet({ id });
  console.log(JSON.stringify([id, recorded[recorded.length - 1]?.path]));
}
for (const second of ["\uD800", ".."]) {
  let reads = 0;
  const args = { get id() { reads++; return reads === 1 ? "a" : second; } };
  const before = recorded.length;
  await notesGet(args);
  console.log(JSON.stringify(["getter", reads, recorded.length - before, recorded[recorded.length - 1]?.path]));
}
`

// TestUnsafePathArguments: a path argument the URL parser would drop or
// pop (WHATWG URL dot-segment removal), or one encodeURIComponent throws on
// (a lone surrogate, ECMA-262 Encode step 3.c), answers invalid before any
// request, and every other argument is sent as one percent-encoded segment.
// A getter argument is read once, so the value checked is the value sent.
func TestUnsafePathArguments(t *testing.T) {
	r := tableRegistry(t, derivedTable(t))
	out := runHTTPWireTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": unsafePathMain})
	invalid := `{"ok":false,"failure":"invalid","status":0,"mayHaveRun":false}`
	want := strings.Join([]string{
		`["..",` + invalid + `,0]`,
		`[".",` + invalid + `,0]`,
		`["",` + invalid + `,0]`,
		`["\ud800",` + invalid + `,0]`,
		`["a\udc00",` + invalid + `,0]`,
		`["a.b","/api/notes/a.b"]`,
		`["...","/api/notes/..."]`,
		`["%2E","/api/notes/%252E"]`,
		`["😀","/api/notes/%F0%9F%98%80"]`,
		`["getter",1,1,"/api/notes/a"]`,
		`["getter",1,1,"/api/notes/a"]`,
		"",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
}

const specShapeMain = `import {
  archiveExportEndpoint, authSsoEndpoint, coversGetEndpoint, eventsStreamEndpoint, filesGetEndpoint, jobsStartEndpoint,
  keysRotateEndpoint, notesListEndpoint, notesGetEndpoint, notesRecentEndpoint, notesDeleteEndpoint, notesSaveEndpoint,
  usersRegisterEndpoint,
} from "./client.gen.js";

console.log(JSON.stringify({
  "notes.list": notesListEndpoint.request({ limit: 2 }),
  "notes.get": notesGetEndpoint.request({ id: "n?1" }),
  "notes.save": notesSaveEndpoint.request({ id: "n1", body: { text: "t" }, ifMatch: "0000000000000000.1" }),
  "notes.delete": notesDeleteEndpoint.request({ id: "n1" }),
  "notes.recent": notesRecentEndpoint.request(),
  "jobs.start": jobsStartEndpoint.request({ body: { kind: "x" } }),
  "users.register": usersRegisterEndpoint.request({ body: { name: "n" } }),
  "archive.export": archiveExportEndpoint.request(),
  "covers.get": coversGetEndpoint.request({ id: "c1" }, "\"v1\""),
  "covers.get untagged": coversGetEndpoint.request({ id: "c1" }),
  "covers.get narrowed": coversGetEndpoint.request(Object.assign({ id: "c1" }, { ifNoneMatch: "\"v1\"" }) as { id: string }),
  "auth.sso": authSsoEndpoint.request(),
  "events.stream": eventsStreamEndpoint.request(),
  "keys.rotate": keysRotateEndpoint.request(),
  "files.get": filesGetEndpoint.request({ name: "a.txt" }),
}));
`

// TestEndpointSpecShape holds each fixture row's request() to the transport
// module's EndpointSpec, member by member: answers per 2xx status (none on
// a redirect row), route as the row's method and served path pattern,
// ifNoneMatch only from the validator argument, noEffect and preLookup as
// the catalog's flags in union order, replay as a Keyed row's PolicyOf
// window in milliseconds, and no setsAccount, since no row here is
// SetsCredential. Only owned and removed members are checked, so a member a
// later contract adds fails none.
func TestEndpointSpecShape(t *testing.T) {
	d := derivedTable(t, withRowsNamed("notes.list", "notes.save", "notes.delete", "notes.recent", "archive.export", "keys.rotate"))
	r := tableRegistry(t, d)
	out := runHTTPWireTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": specShapeMain})
	var got map[string]map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("node output %q: %v", out, err)
	}
	codes := map[string][]any{}
	noEffect := map[string][]any{}
	preLookup := map[string][]any{}
	replay := map[string]any{}
	route := map[string]any{}
	for _, ep := range tableRows(d) {
		route[ep.Name] = ep.Method + " " + d.Path(&ep)
		if p, ok := httpwire.PolicyOf(&ep); ok {
			replay[ep.Name] = map[string]any{"windowMs": float64(p.WindowS * 1000)}
		}
		codes[ep.Name], noEffect[ep.Name], preLookup[ep.Name] = []any{}, []any{}, []any{}
		for _, c := range ep.Errors {
			codes[ep.Name] = append(codes[ep.Name], string(c))
			if s, ok := d.Catalog.Lookup(c); ok && s.NoEffect {
				noEffect[ep.Name] = append(noEffect[ep.Name], string(c))
			}
			if d.Catalog.PreLookup(c) {
				preLookup[ep.Name] = append(preLookup[ep.Name], string(c))
			}
		}
	}
	json200 := `{"200": {"body": "json"}}`
	bytes200 := func(types string) string { return `{"200": {"body": "bytes", "types": ` + types + `}}` }
	want := map[string]string{
		"notes.list":     `{"method": "GET", "path": "/api/notes?limit=2", "answers": ` + json200 + `}`,
		"notes.get":      `{"method": "GET", "path": "/api/notes/n%3F1", "answers": ` + json200 + `}`,
		"notes.save":     `{"method": "PUT", "path": "/api/notes/n1", "headers": {"If-Match": "\"0000000000000000.1\""}, "body": {"kind": "json", "value": {"text": "t"}}, "answers": ` + json200 + `, "replay": {"tag": true}}`,
		"notes.delete":   `{"method": "DELETE", "path": "/api/notes/n1", "answers": {"204": {"body": "none"}}}`,
		"notes.recent":   `{"method": "GET", "path": "/api/recent", "answers": {"200": {"body": "json"}, "204": {"body": "none"}}}`,
		"jobs.start":     `{"method": "POST", "path": "/api/jobs", "body": {"kind": "json", "value": {"kind": "x"}}, "answers": {"202": {"body": "json"}}}`,
		"users.register": `{"method": "POST", "path": "/api/users/register", "body": {"kind": "json", "value": {"name": "n"}}, "answers": {"201": {"body": "json"}, "200": {"body": "json"}}}`,
		"archive.export": `{"method": "GET", "path": "/api/archive/export", "answers": ` + bytes200(`["application/zip", "application/gzip"]`) + `}`,
		"covers.get":     `{"method": "GET", "path": "/api/covers/c1", "answers": ` + bytes200(`["image/jpeg", "image/png"]`) + `, "ifNoneMatch": "\"v1\""}`,
		"auth.sso":       `{"method": "GET", "path": "/api/auth/sso", "answers": {}}`,
		"events.stream":  `{"method": "GET", "path": "/api/events", "answers": ` + bytes200(`["text/event-stream"]`) + `}`,
		"keys.rotate":    `{"method": "POST", "path": "/api/keys/rotate", "answers": ` + json200 + `}`,
		"files.get":      `{"method": "GET", "path": "/api/files/a.txt", "answers": ` + bytes200(`["application/octet-stream"]`) + `}`,
	}
	untagged := `{"method": "GET", "path": "/api/covers/c1", "answers": ` + bytes200(`["image/jpeg", "image/png"]`) + `}`
	want["covers.get untagged"], want["covers.get narrowed"] = untagged, untagged
	for key, spec := range want {
		t.Run(key, func(t *testing.T) {
			var w map[string]any
			if err := json.Unmarshal([]byte(spec), &w); err != nil {
				t.Fatal(err)
			}
			name, _, _ := strings.Cut(key, " ")
			w["operation"], w["route"], w["codes"], w["noEffect"], w["preLookup"] = name, route[name], codes[name], noEffect[name], preLookup[name]
			if r, ok := replay[name]; ok {
				w["replay"] = r
			}
			checkSpecMembers(t, got[key], w)
		})
	}
	t.Run("a member the contract adds later", func(t *testing.T) {
		// The projection is what lets a later contract member land without
		// editing every case: a spec carrying one more member still matches.
		var rec recordingT
		spec := maps.Clone(got["notes.delete"])
		spec["later"] = 1
		var w map[string]any
		if err := json.Unmarshal([]byte(want["notes.delete"]), &w); err != nil {
			t.Fatal(err)
		}
		w["operation"], w["route"], w["codes"], w["noEffect"], w["preLookup"] = "notes.delete", route["notes.delete"], codes["notes.delete"], noEffect["notes.delete"], preLookup["notes.delete"]
		checkSpecMembers(&rec, spec, w)
		if len(rec.errs) > 0 {
			t.Errorf("an added member failed the projection: %v", rec.errs)
		}
		spec["idempotencyWindowMs"] = 1000
		checkSpecMembers(&rec, spec, w)
		if len(rec.errs) != 1 {
			t.Errorf("a removed member gave %v, want one error", rec.errs)
		}
	})
	t.Run("jobs.start's no-effect code", func(t *testing.T) {
		// Pins the derivation to a non-empty list: the fixture's own job_running
		// is NoEffect in its catalog.
		if !slices.Contains(noEffect["jobs.start"], any("job_running")) {
			t.Errorf("jobs.start noEffect = %v, want job_running among them", noEffect["jobs.start"])
		}
	})
}

// specOwned are the EndpointSpec members a descriptor writes today: each
// is compared with the case's want, and absent when the want has none.
var specOwned = []string{"method", "path", "operation", "route", "headers", "body", "answers", "ifNoneMatch", "codes", "noEffect", "preLookup", "replay", "setsAccount"}

// specRemoved are members earlier clients wrote that the contract dropped;
// none may come back.
var specRemoved = []string{"raw", "contentTypes", "idempotencyWindowMs"}

// specProjectionTS defines owned(), which keeps a logged spec to specOwned
// and specRemoved in that order, so a member the contract adds later leaves
// the logged line unchanged while a removed one coming back still shows.
func specProjectionTS() string {
	keys, err := json.Marshal(slices.Concat(specOwned, specRemoved))
	if err != nil {
		panic(err)
	}
	return "const specKeys: readonly string[] = " + string(keys) + `;
const owned = (s: object | undefined): unknown => s === undefined ? s
  : Object.fromEntries(specKeys.filter((k) => Object.hasOwn(s, k)).map((k) => [k, (s as Record<string, unknown>)[k]]));
`
}

// checkSpecMembers compares spec's owned members with want's and reports any
// removed member and an Idempotency-Key header, which the transport sets.
func checkSpecMembers(t errorReporter, spec, want map[string]any) {
	for _, k := range specOwned {
		v, ok := want[k]
		if !ok {
			if g, has := spec[k]; has {
				t.Errorf("%s = %v, want it absent", k, g)
			}
			continue
		}
		if !reflect.DeepEqual(spec[k], v) {
			t.Errorf("%s = %v, want %v", k, spec[k], v)
		}
	}
	for _, k := range specRemoved {
		if g, has := spec[k]; has {
			t.Errorf("removed member %s = %v is back", k, g)
		}
	}
	if h, ok := spec["headers"].(map[string]any); ok {
		if _, has := h["Idempotency-Key"]; has {
			t.Errorf("headers carry Idempotency-Key, which the transport sets")
		}
	}
}

// errorReporter is the part of testing.T checkSpecMembers reports through.
type errorReporter interface {
	Errorf(format string, args ...any)
}

// recordingT collects what checkSpecMembers reports, so a case can assert
// on the projection itself.
type recordingT struct{ errs []string }

func (r *recordingT) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

// resultNarrowingMain must type-check: a GET given its validator narrows
// status 304 to the transport's NotModified, through the wrapper and
// directly through the descriptor; one called without it, and every other
// row, answers its declared 2xx literals with data, which a direct call
// infers from the descriptor's answers.
const resultNarrowingMain = `import { clientRequest, type NotModified, type StorableSpec } from "./api-client.js";
import { coversGet, coversGetEndpoint, notesDeleteEndpoint, usersRegister, usersRegisterEndpoint } from "./client.gen.js";

export async function run(maybe: string | undefined): Promise<void> {
  const tagged = await coversGet({ id: "a" }, "\"v1\"");
  if (tagged.ok) {
    if (tagged.status === 304) {
      const held: NotModified = tagged;
      void held;
    } else {
      const fresh: [200, globalThis.Blob] = [tagged.status, tagged.data];
      void fresh;
    }
  }
  const untagged = await coversGet({ id: "a" });
  if (untagged.ok) {
    const fresh: [200, globalThis.Blob] = [untagged.status, untagged.data];
    void fresh;
  }
  const either = await coversGet({ id: "a" }, maybe);
  if (either.ok && either.status === 304) {
    const held: NotModified = either;
    void held;
  }
  const direct = await clientRequest(coversGetEndpoint.request({ id: "a" }, "\"v1\""), coversGetEndpoint.decode);
  if (direct.ok) {
    if (direct.status === 304) {
      const held: NotModified = direct;
      void held;
    } else {
      const fresh: [200, globalThis.Blob] = [direct.status, direct.data];
      void fresh;
    }
  }
  const plain = await clientRequest(coversGetEndpoint.request({ id: "a" }), coversGetEndpoint.decode);
  if (plain.ok) {
    const fresh: [200, globalThis.Blob] = [plain.status, plain.data];
    void fresh;
  }
  const made = await usersRegister({ body: { name: "n" } });
  if (made.ok) {
    const status: 201 | 200 = made.status;
    void status;
  }
  const inferred = await clientRequest(usersRegisterEndpoint.request({ body: { name: "n" } }), usersRegisterEndpoint.decode);
  if (inferred.ok) {
    const status: 201 | 200 = inferred.status;
    void status;
  }
  const removal = notesDeleteEndpoint.request({ id: "a" });
  if (removal !== undefined) {
    const method: "DELETE" = removal.method;
    const answered: keyof typeof removal.answers = 204;
    void method;
    void answered;
  }
  // A stored spec: its validator erased from the type is still sent, so its
  // result keeps the 304 arm; one list and one union hold a conditional GET
  // beside a write.
  const conditional = coversGetEndpoint.request({ id: "a" }, "\"v1\"");
  if (conditional === undefined || removal === undefined) {
    return;
  }
  const stored: Omit<typeof conditional, "ifNoneMatch"> = conditional;
  const kept = await clientRequest(stored, coversGetEndpoint.decode);
  if (kept.ok && kept.status === 304) {
    const held: NotModified = kept;
    void held;
  }
  const specs: StorableSpec[] = [conditional, removal];
  const listed = await clientRequest(specs[0], coversGetEndpoint.decode);
  // A listed spec's statuses widen to number, so the arm is checked by type.
  const listedHeld: Extract<typeof listed, NotModified> = { ok: true, status: 304, notModified: true, headers: new Headers() };
  void listedHeld;
  const mixed = maybe === undefined ? removal : conditional;
  const either2 = await clientRequest(mixed, coversGetEndpoint.decode);
  if (either2.ok && either2.status !== 304) {
    const status: 200 | 204 = either2.status;
    void status;
  }
}
`

// TestResultNarrowing: the generated functions' result types follow the
// transport module's ClientResult<T, E, S> and NotModified, so a caller
// discriminates by status: only a conditional GET sent with its validator
// has a 304 arm, and a success's status is the row's 2xx literals, which a
// direct clientRequest call infers from the descriptor without being told.
func TestResultNarrowing(t *testing.T) {
	newReg := func() *testRegistry {
		r := tableRegistry(t, derivedTable(t, withRowsNamed("notes.delete")))
		return r
	}
	t.Run("narrows", func(t *testing.T) {
		dir := httpwireProject(t, newReg(), map[string]string{"api-client.ts": transportTS(t), "main.ts": resultNarrowingMain})
		if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
			t.Errorf("tsc: %v\n%s", err, out)
		}
	})
	// The fetch transport declares the same overloads, so the client and
	// the stored specs type-check against it too.
	t.Run("narrows through the fetch transport", func(t *testing.T) {
		r := tableRegistry(t, derivedTable(t, withRowsNamed("notes.delete")))
		main := strings.ReplaceAll(resultNarrowingMain, "./api-client.js", "./fetch-client.js")
		dir := httpwireProject(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": main})
		if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
			t.Errorf("tsc: %v\n%s", err, out)
		}
	})
	// TS2339: data read on a success that may be the stored spec's 304.
	t.Run("no data on an erased stored spec's 304", func(t *testing.T) {
		main := `import { clientRequest } from "./api-client.js";
import { coversGetEndpoint } from "./client.gen.js";
const s = coversGetEndpoint.request({ id: "a" }, "\"v1\"");
if (s !== undefined) {
  const stored: Omit<typeof s, "ifNoneMatch"> = s;
  const r = await clientRequest(stored, coversGetEndpoint.decode);
  if (r.ok) {
    void r.data;
  }
}
`
		tscRefuses(t, httpwireProject(t, newReg(), map[string]string{"api-client.ts": transportTS(t), "main.ts": main}), "TS2339")
	})
	// TS2367: a comparison of types with no overlap, here status and 304.
	refused := map[string]string{
		"no 304 without the validator": `import { coversGet } from "./client.gen.js";
const r = await coversGet({ id: "a" });
export const held = r.ok && r.status === 304;
`,
		// The validator is its own argument, so an object holding one,
		// passed as the arguments type, sends none and types no 304.
		"no 304 through a narrowed arguments object": `import { coversGet } from "./client.gen.js";
const tagged = { id: "a", ifNoneMatch: "\"v1\"" };
const narrowed: { id: string } = tagged;
const r = await coversGet(narrowed);
export const held = r.ok && r.status === 304;
`,
		"no 304 on a direct untagged call": `import { clientRequest } from "./api-client.js";
import { coversGetEndpoint } from "./client.gen.js";
const r = await clientRequest(coversGetEndpoint.request({ id: "a" }), coversGetEndpoint.decode);
export const held = r.ok && r.status === 304;
`,
		"no 304 on a write": `import { notesDelete } from "./client.gen.js";
const r = await notesDelete({ id: "a" });
export const held = r.ok && r.status === 304;
`,
		"no status outside the row's": `import { usersRegister } from "./client.gen.js";
const r = await usersRegister({ body: { name: "n" } });
export const other = r.ok && r.status === 204;
`,
		"no status outside a direct call's answers": `import { clientRequest } from "./api-client.js";
import { usersRegisterEndpoint } from "./client.gen.js";
const r = await clientRequest(usersRegisterEndpoint.request({ body: { name: "n" } }), usersRegisterEndpoint.decode);
export const other = r.ok && r.status === 204;
`,
		"no method but the row's": `import { notesDeleteEndpoint } from "./client.gen.js";
const s = notesDeleteEndpoint.request({ id: "a" });
export const other = s !== undefined && s.method === "GET";
`,
	}
	for name, main := range refused {
		t.Run(name, func(t *testing.T) {
			tscRefuses(t, httpwireProject(t, newReg(), map[string]string{"api-client.ts": transportTS(t), "main.ts": main}), "TS2367")
		})
	}
}

// TestConditionalOnlyTable: a table whose only client row is a conditional
// GET compiles under noUnusedLocals, so the client imports only the
// transport types it references.
func TestConditionalOnlyTable(t *testing.T) {
	d := derivedTable(t)
	d.Endpoints = slices.DeleteFunc(d.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name != "covers.get" })
	r := tableRegistry(t, d)
	dir := httpwireProject(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": `import { coversGet } from "./client.gen.js";
export const r = coversGet({ id: "a" }, "\"v1\"");
`})
	if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
		t.Errorf("tsc: %v\n%s", err, out)
	}
}

// conditionalShapes is a conditional Raw GET of each arguments shape: a
// required path argument, an all-optional query and no arguments at all.
func conditionalShapes(t *testing.T) *testRegistry {
	t.Helper()
	row := func(name, path string) httpwire.Endpoint {
		return httpwire.Endpoint{Name: name, Method: http.MethodGet, Path: path, Kind: httpwire.Raw, ContentTypes: []string{"image/png"}, Conditional: true}
	}
	read, list := row("cover.get", "/api/cover/{id}"), row("covers.get", "/api/covers")
	read.Params, list.Query = typ[client.ItemParams](), typ[client.ListQuery]()
	r := newEndpointRegistry(t, read, list, row("cover.latest", "/api/latest"))
	r.Enums = []wiregen.EnumRef{wiregen.StringEnum[client.Genre]()}
	return r
}

// TestConditionalArgShapes: a conditional row keeps its arguments slot
// whatever its arguments' shape, so the validator is always the second
// argument of its function and its request(); the tagged signature takes
// an all-optional or empty slot as undefined, the untagged one lets it be
// omitted. Wants: a 304 to a spec carrying ifNoneMatch is NotModified, to
// any other decode.
func TestConditionalArgShapes(t *testing.T) {
	main := `import { recorded, respondWith, useWire } from "./api-client.js";
import type { ConditionalSpec, EndpointSpec } from "./api-client.js";
import { coverLatest, coverLatestEndpoint, coversGet, coversGetEndpoint, coverGet, coverGetEndpoint, WIRE_VERSION } from "./client.gen.js";

const etag = "\"v1\"";
const maybe = (): string | undefined => etag;
export const tagged: (ConditionalSpec<200> | undefined)[] = [
  coverGetEndpoint.request({ id: "a" }, etag),
  coversGetEndpoint.request(undefined, etag),
  coversGetEndpoint.request({ limit: 1 }, etag),
  coverLatestEndpoint.request(undefined, etag),
];
export const plain: (EndpointSpec<200, "GET"> | undefined)[] = [
  coverGetEndpoint.request({ id: "a" }),
  coversGetEndpoint.request(),
  coversGetEndpoint.request({ limit: 1 }),
  coverLatestEndpoint.request(),
  coverLatestEndpoint.request(undefined, undefined),
];

useWire(WIRE_VERSION);
respondWith(() => ({ status: 304, headers: [["Wire-Version", WIRE_VERSION]] }));
const calls: [string, () => Promise<{ readonly ok: boolean; readonly status: number }>][] = [
  ["read", () => coverGet({ id: "a" }, etag)],
  ["read untagged", () => coverGet({ id: "a" })],
  ["list", () => coversGet(undefined, etag)],
  ["list untagged", () => coversGet()],
  ["list args", () => coversGet({ limit: 2 }, maybe())],
  ["list none", () => coversGet(undefined, undefined)],
  ["latest", () => coverLatest(undefined, etag)],
  ["latest untagged", () => coverLatest()],
  ["latest opts", () => coverLatest(undefined, maybe(), {})],
];
for (const [label, call] of calls) {
  const r = await call();
  const s = recorded[recorded.length - 1];
  console.log(label, r.ok, r.status, s?.path, s !== undefined && "ifNoneMatch" in s ? s.ifNoneMatch : "-");
}
`
	out := runHTTPWireTS(t, conditionalShapes(t), map[string]string{"api-client.ts": transportTS(t), "main.ts": main})
	want := strings.Join([]string{
		`read true 304 /api/cover/a "v1"`,
		`read untagged false 304 /api/cover/a -`,
		`list true 304 /api/covers "v1"`,
		`list untagged false 304 /api/covers -`,
		`list args true 304 /api/covers?limit=2 "v1"`,
		`list none false 304 /api/covers -`,
		`latest true 304 /api/latest "v1"`,
		`latest untagged false 304 /api/latest -`,
		`latest opts true 304 /api/latest "v1"`,
		"",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
	refused := map[string]struct{ main, want string }{
		"a validator in an empty row's slot": {`import { coverLatest } from "./client.gen.js";
export const r = coverLatest("\"v1\"");
`, "TS2345"},
		"a validator in an empty row's request slot": {`import { coverLatestEndpoint } from "./client.gen.js";
export const s = coverLatestEndpoint.request("\"v1\"");
`, "TS2769"},
		"a validator in an all-optional row's slot": {`import { coversGet } from "./client.gen.js";
export const r = coversGet("\"v1\"");
`, "TS2559"},
		"no 304 on an untagged all-optional call": {`import { coversGet } from "./client.gen.js";
const r = await coversGet();
export const held = r.ok && r.status === 304;
`, "TS2367"},
		"no 304 on an untagged empty call": {`import { coverLatest } from "./client.gen.js";
const r = await coverLatest();
export const held = r.ok && r.status === 304;
`, "TS2367"},
	}
	for name, c := range refused {
		t.Run(name, func(t *testing.T) {
			tscRefuses(t, httpwireProject(t, conditionalShapes(t), map[string]string{"api-client.ts": transportTS(t), "main.ts": c.main}), c.want)
		})
	}
}

// queryPathsMain prints the path notesList sends for each label list in
// CASES, with the cursor at the same index of CURSORS when one is given.
const queryPathsMain = `import { json, marked, recorded, respondWith } from "./api-client.ts";
import { notesList } from "./client.gen.ts";
const cases: string[][] = JSON.parse(process.env.CASES ?? "[]");
const cursors: (string | null)[] = JSON.parse(process.env.CURSORS ?? "[]");
respondWith(() => marked(json({ status: 200, body: { items: [], offset: 0, total: 0 } })));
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
		pos, _, err := c.OpenCursor(nil)
		if err != nil {
			return httpwire.List[table.Note]{}, err
		}
		got.labels, got.position = labelStrings(c.Query.Labels), pos
		note := table.Note{ID: "n1", Text: "t"}
		if pos != nil {
			return httpwire.List[table.Note]{Items: []table.Note{note}, Total: 1}, nil
		}
		next, err := c.SealNext([]byte(positionOf(got.labels)))
		if err != nil {
			return httpwire.List[table.Note]{}, err
		}
		return httpwire.List[table.Note]{Items: []table.Note{note}, NextCursor: next, Total: 2}, nil
	})
	p := newProduct()
	bindings := append(p.bindings(), list)
	var key [32]byte
	key[0] = 1
	served := func() *httpwire.Table {
		tbl := table.Table()
		withRowsNamed("notes.list")(tbl)
		return tbl
	}
	opts := append(p.options(t), httpwire.WithSchema(generatedDoc(t, served(), table.GuardCodes)), httpwire.WithSealer(sealed.New(key)))
	api, err := httpwire.New(served(), bindings, opts...)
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
		_, out := recordedClient(t, tableRegistry(t, derivedTable(t, withRowsNamed("notes.list"))), queryPathsMain)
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

const pointerElementsMain = `import { json, marked, respondWith } from "./api-client.js";
import { itemsAll } from "./client.gen.js";

const r = await itemsAll();
if (r.ok) {
  const admitsNull: null extends (typeof r.data)[number] ? true : false = true;
  console.log(JSON.stringify([admitsNull, r.data]));
}
respondWith(() => marked(json({ status: 200, body: null })));
const empty = await itemsAll();
console.log(JSON.stringify(empty.ok && empty.data));
`

// TestPointerElementSuccess: encoding/json writes a nil element of a []*T
// as null, so a []*Item success types, decodes and documents its elements
// as Item or null, and a nil slice (null) still reads as [].
func TestPointerElementSuccess(t *testing.T) {
	r := newEndpointRegistry(t, httpwire.Endpoint{Name: "items.all", Method: http.MethodGet, Path: "/api/items/all", Response: typ[[]*client.Item]()})
	t.Run("schema", func(t *testing.T) {
		resp := operation(t, mustGen(t, r.openapiFile), "get", "/api/items/all")["responses"].(map[string]any)["200"].(map[string]any)
		schema := resp["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		items, _ := json.Marshal(schema["items"])
		if want := `{"anyOf":[{"$ref":"#/components/schemas/Item"},{"type":"null"}]}`; string(items) != want {
			t.Errorf("items = %s, want %s", items, want)
		}
	})
	t.Run("client", func(t *testing.T) {
		main := strings.Replace(pointerElementsMain, "const r = await", `respondWith(() => marked(json({ status: 200, body: [null, { id: "1", name: "x" }] })));
const r = await`, 1)
		out := runHTTPWireTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": main})
		if want := `[true,[null,{"id":"1","name":"x"}]]` + "\n[]\n"; out != want {
			t.Errorf("node output:\n%s\nwant:\n%s", out, want)
		}
	})
}

// A reasons interface keys each code as a quoted member where the code is no
// TS identifier, so a row listing reasons for 2fa_required type-checks and
// its reasons read by that key.
func TestDigitLedCodeReasons(t *testing.T) {
	e := get("auth.login", "/api/login")
	e.Codes = []errcode.Code{"2fa_required"}
	e.Reasons = map[errcode.Code]httpwire.ReasonSet{"2fa_required": {Listed: []string{"otp", "webauthn"}}}
	main := `import type { AuthLoginError, AuthLoginReasons } from "./client.gen.js";
const code: AuthLoginError = "2fa_required";
const reason: AuthLoginReasons["2fa_required"] = "webauthn";
console.log(code + " " + reason);
`
	r := newEndpointRegistry(t, e)
	if out := runHTTPWireTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": main}); out != "2fa_required webauthn\n" {
		t.Errorf("node output = %q", out)
	}
}
