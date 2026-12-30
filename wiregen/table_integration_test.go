//go:build integration

package wiregen_test

import (
	"encoding/json"
	"strings"
	"testing"
)

const tableMain = `import { json, marked, respondWith, useWire } from "./api-client.js";
import { ENDPOINTS, WIRE_VERSION, filesGet, notesList, notesRecent, usersRegister } from "./client.gen.js";

useWire(WIRE_VERSION);

const log = (label: string, v: unknown): void => console.log(label + " " + JSON.stringify(v));

log("rows", Object.entries(ENDPOINTS).map(([k, v]) => [k, v.name, v.statuses]));
respondWith((spec) => marked(json(spec.path.startsWith("/api/users")
  ? { status: 201, body: { id: "u1", name: "n" } }
  : { status: 200, body: { items: [{ id: "a", text: "t", tag: "0000000000000000.1" }], offset: 0, total: 1 } })));
log("register", await usersRegister({ body: { name: "n" } }));
log("list", await notesList({ limit: 1 }));
respondWith(() => marked({ status: 204 }));
log("recent.204", await notesRecent());
respondWith(() => marked({ status: 200, body: new Blob(["f"]), headers: [["Content-Type", "application/octet-stream"]] }));
log("file.ok", (await filesGet({ name: "a.txt" })).ok);
`

// The table's client compiles under strict tsc against the recording
// transport, and its ENDPOINTS hold every row, sorted
// by name, with the row's statuses, the primary first.
func TestTableClientAgainstTransport(t *testing.T) {
	r := tableRegistry(t, derivedTable(t, withRowsNamed("notes.list", "notes.recent")))
	out := runHTTPWireTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": tableMain})
	want := strings.Join([]string{
		`rows [["auth.sso","auth.sso",[303]],["covers.get","covers.get",[200]],["events.stream","events.stream",[200]],` +
			`["files.get","files.get",[200]],["jobs.start","jobs.start",[202]],["lists.live","lists.live",[200]],["lists.now","lists.now",[200]],["notes.get","notes.get",[200]],` +
			`["notes.list","notes.list",[200]],["notes.recent","notes.recent",[200,204]],["users.register","users.register",[201,200]]]`,
		`register {"ok":true,"status":201,"data":{"id":"u1","name":"n"},"headers":{}}`,
		`list {"ok":true,"status":200,"data":{"items":[{"id":"a","text":"t","tag":"0000000000000000.1"}],"offset":0,"total":1},"headers":{}}`,
		`recent.204 {"ok":true,"status":204,"headers":{}}`,
		`file.ok true`,
		"",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
}

// A conditional row's function takes the validator as its own optional
// argument after the arguments object, which its spec carries only when
// given, and its result type holds the 304 arm the transport answers for
// it; a row that is not conditional takes no validator and its result has
// no such arm.
func TestConditionalClient(t *testing.T) {
	newReg := func() *testRegistry {
		r := tableRegistry(t, derivedTable(t))
		return r
	}
	main := `import { marked, recorded, respondWith, useWire } from "./api-client.js";
import { coversGet, WIRE_VERSION } from "./client.gen.js";

` + specProjectionTS() + `const log = (label: string, v: unknown): void => console.log(label + " " + JSON.stringify(v));
const last = () => recorded[recorded.length - 1];

useWire(WIRE_VERSION);
respondWith(() => ({ status: 304, headers: [["Wire-Version", WIRE_VERSION]] }));
const held = await coversGet({ id: "a" }, "\"v1\"");
log("given", held);
log("given.spec", owned(last()));
log("given.added", owned({ ...last(), later: 1 }));
if (held.ok && "notModified" in held) {
  const status: 304 = held.status;
  log("given.narrowed", status);
}
log("omitted", await coversGet({ id: "a" }));
log("omitted.spec", owned(last()));
respondWith(() => ({ status: 304, headers: [] }));
log("headerless", await coversGet({ id: "a" }, "\"v1\""));
respondWith(() => ({ status: 304 }));
log("unmarked", await coversGet({ id: "a" }, "\"v1\""));
respondWith(() => marked({ status: 200, body: "jpeg", headers: [["Content-Type", "image/jpeg"]] }));
const fresh = await coversGet({ id: "a" }, "\"v1\"");
log("fresh", fresh.ok && !("notModified" in fresh) ? fresh.data instanceof Blob : fresh);
`
	var codes, noEffect, preLookup []byte
	d := derivedTable(t)
	for _, ep := range tableRows(d) {
		if ep.Name != "covers.get" {
			continue
		}
		codes, _ = json.Marshal(ep.Errors)
		flagged, pre := []string{}, []string{}
		for _, c := range ep.Errors {
			if s, ok := d.Catalog.Lookup(c); ok && s.NoEffect {
				flagged = append(flagged, string(c))
			}
			if d.Catalog.PreLookup(c) {
				pre = append(pre, string(c))
			}
		}
		noEffect, _ = json.Marshal(flagged)
		preLookup, _ = json.Marshal(pre)
	}
	out := runHTTPWireTS(t, newReg(), map[string]string{"api-client.ts": transportTS(t), "main.ts": main})
	want := strings.Join([]string{
		`given {"ok":true,"status":304,"notModified":true,"headers":{}}`,
		`given.spec {"method":"GET","path":"/api/covers/a","operation":"covers.get","route":"GET /api/covers/{id}","answers":{"200":{"body":"bytes","types":["image/jpeg","image/png"]}},"ifNoneMatch":"\"v1\"","codes":` + string(codes) + `,"noEffect":` + string(noEffect) + `,"preLookup":` + string(preLookup) + `}`,
		`given.added {"method":"GET","path":"/api/covers/a","operation":"covers.get","route":"GET /api/covers/{id}","answers":{"200":{"body":"bytes","types":["image/jpeg","image/png"]}},"ifNoneMatch":"\"v1\"","codes":` + string(codes) + `,"noEffect":` + string(noEffect) + `,"preLookup":` + string(preLookup) + `}`,
		`given.narrowed 304`,
		`omitted {"ok":false,"failure":"decode","status":304,"headers":{},"mayHaveRun":false}`,
		`omitted.spec {"method":"GET","path":"/api/covers/a","operation":"covers.get","route":"GET /api/covers/{id}","answers":{"200":{"body":"bytes","types":["image/jpeg","image/png"]}},"codes":` + string(codes) + `,"noEffect":` + string(noEffect) + `,"preLookup":` + string(preLookup) + `}`,
		`headerless {"ok":false,"failure":"unexpected","status":304,"headers":{},"mayHaveRun":false}`,
		`unmarked {"ok":false,"failure":"unexpected","status":304,"headers":{},"mayHaveRun":false}`,
		`fresh true`,
		"",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
	t.Run("no ifNoneMatch on another row", func(t *testing.T) {
		tscRefuses(t, httpwireProject(t, newReg(), map[string]string{
			"api-client.ts": transportTS(t),
			"main.ts": `import { filesGet } from "./client.gen.js";
export const r = filesGet({ name: "a", ifNoneMatch: "x" });
`,
		}), "ifNoneMatch")
	})
	t.Run("no ifNoneMatch in the arguments object", func(t *testing.T) {
		tscRefuses(t, httpwireProject(t, newReg(), map[string]string{
			"api-client.ts": transportTS(t),
			"main.ts": `import { coversGet } from "./client.gen.js";
export const r = coversGet({ id: "a", ifNoneMatch: "x" });
`,
		}), "ifNoneMatch")
	})
	t.Run("no 304 arm on another row", func(t *testing.T) {
		tscRefuses(t, httpwireProject(t, newReg(), map[string]string{
			"api-client.ts": transportTS(t),
			"main.ts": `import { filesGet } from "./client.gen.js";
const r = await filesGet({ name: "a" });
export const n: true | undefined = r.ok ? r.notModified : undefined;
`,
		}), "notModified")
	})
}

// Each testdata transport serves one answer per case through serve, so the
// same cases run over the recording transport and over fetch.
var (
	recordingServe = `import { clientRequest, respondWith, useWire, wireChanges } from "./api-client.js";
import { WIRE_VERSION } from "./client.gen.js";

type Served = {
  readonly status: number;
  readonly body?: unknown;
  readonly headers: [string, string][];
  readonly onSend?: () => void;
};
const serve = (a: Served): void => {
  useWire(WIRE_VERSION);
  respondWith(() => {
    a.onSend?.();
    return { status: a.status, body: a.body, headers: a.headers };
  });
};
export const changes = wireChanges;
export const dispatch = clientRequest;
`
	fetchServe = `import { clientRequest, useFetch, wireChanges } from "./fetch-client.js";
import { WIRE_VERSION } from "./client.gen.js";

type Served = {
  readonly status: number;
  readonly body?: unknown;
  readonly headers: [string, string][];
  readonly onSend?: () => void;
};
const serve = (a: Served): void => {
  const body = a.body === undefined ? null : a.body instanceof Uint8Array ? (a.body as Uint8Array<ArrayBuffer>) : JSON.stringify(a.body);
  useFetch(() => {
    a.onSend?.();
    return Promise.resolve(new Response(body, { status: a.status, headers: a.headers }));
  });
};
export const changes = wireChanges;
export const dispatch = clientRequest;
`
)

// transportRegistries answers the fixture table's client over each testdata
// transport, with the serve prelude that answers through it.
func transportRegistries(t *testing.T) map[string]struct {
	reg   *testRegistry
	files map[string]string
} {
	t.Helper()
	return map[string]struct {
		reg   *testRegistry
		files map[string]string
	}{
		"recording": {tableRegistry(t, derivedTable(t, withRowsNamed("notes.delete"))), map[string]string{"api-client.ts": transportTS(t), "serve.ts": recordingServe}},
		"fetch":     {tableRegistry(t, derivedTable(t, withRowsNamed("notes.delete"))), map[string]string{"fetch-client.ts": fetchTS(t), "serve.ts": fetchServe}},
	}
}

const authorityMain = `
import { coversGet, notesGet, notesGetEndpoint, notesDelete, notesDeleteEndpoint } from "./client.gen.js";

const other = "2.0";
const note = { id: "n1", text: "t", tag: "0123456789abcdef.1" };
const missing = { code: "note_missing", message: "No such note.", remediation: "Pick another note.", request_id: "req-1" };
const mismatch = { code: "wire_mismatch", message: "Reload.", remediation: "Reload the page.", request_id: "req-2" };
const json: [string, string] = ["Content-Type", "application/json"];
const unlisted = { code: "not_listed", message: "No.", remediation: "Ask an admin.", request_id: "req-3" };
const malformed = { ...missing, retry_after_ms: -1 };
const read = () => notesGet({ id: "n1" });
const cover = () => coversGet({ id: "a" }, "\"v1\"");
const write = () => notesDelete({ id: "n1" });
// A spec its caller edits while the request is out: the answer is judged by
// what was dispatched.
const held = { ...notesDeleteEndpoint.request({ id: "n1" })! };
let inFlight = { wire: "" };
const writeEdited = () => {
  const spec = { ...notesDeleteEndpoint.request({ id: "n1" })! };
  inFlight = spec;
  return dispatch<undefined, string>(spec, notesDeleteEndpoint.decode);
};
// Another generated client's spec, which goes and is judged under its own wire.
const writeAs = (wire: string) => () => dispatch<undefined, string>({ ...notesDeleteEndpoint.request({ id: "n1" })!, wire }, notesDeleteEndpoint.decode);
const heldRead = { ...notesGetEndpoint.request({ id: "n1" })! };
const edited = held as { method: string };
const editedRead = heldRead as unknown as { ifNoneMatch?: string };
const writeHeld = () => dispatch<undefined, string>(held, notesDeleteEndpoint.decode);
const readHeld = () => dispatch<unknown, string>(heldRead, notesGetEndpoint.decode);
const envelopeShaped = { code: "note_missing", message: "No such note.", remediation: "Pick another note.", request_id: "req-4" };
const cases: [string, () => Promise<{ ok: boolean; status: number; failure?: string; code?: string }>, Served][] = [
  ["read.bundle", read, { status: 200, body: note, headers: [json, ["Wire-Version", WIRE_VERSION]] }],
  ["read.other", read, { status: 200, body: note, headers: [json, ["Wire-Version", other]] }],
  ["read.absent", read, { status: 200, body: note, headers: [json] }],
  ["read.later", read, { status: 200, body: note, headers: [json, ["Wire-Version", "1.1"]] }],
  ["read.respelt", read, { status: 200, body: note, headers: [json, ["Wire-Version", "1.00"]] }],
  ["read.short", read, { status: 200, body: note, headers: [json, ["Wire-Version", "1"]] }],
  ["read.doubled", read, { status: 200, body: note, headers: [json, ["Wire-Version", WIRE_VERSION], ["Wire-Version", WIRE_VERSION]] }],
  ["read.envelope", read, { status: 404, body: missing, headers: [json, ["Wire-Version", WIRE_VERSION]] }],
  ["read.envelope.absent", read, { status: 404, body: missing, headers: [json] }],
  ["read.unlisted", read, { status: 404, body: unlisted, headers: [json, ["Wire-Version", WIRE_VERSION]] }],
  ["read.malformed", read, { status: 404, body: malformed, headers: [json, ["Wire-Version", WIRE_VERSION]] }],
  ["cover.304", cover, { status: 304, headers: [["Wire-Version", WIRE_VERSION]] }],
  ["cover.304.absent", cover, { status: 304, headers: [] }],
  ["read.304", read, { status: 304, headers: [["Wire-Version", WIRE_VERSION]] }],
  ["write.bundle", write, { status: 204, headers: [["Wire-Version", WIRE_VERSION]] }],
  ["write.absent", write, { status: 204, headers: [] }],
  ["write.later", write, { status: 204, headers: [["Wire-Version", "1.1"]] }],
  ["write.other", write, { status: 204, headers: [["Wire-Version", other]] }],
  ["write.mismatch", write, { status: 409, body: mismatch, headers: [json, ["Wire-Version", other]] }],
  ["write.edited.wire.sent", writeEdited, { status: 204, headers: [["Wire-Version", WIRE_VERSION]], onSend: () => { inFlight.wire = other; } }],
  ["write.edited.wire.new", writeEdited, { status: 204, headers: [["Wire-Version", other]], onSend: () => { inFlight.wire = other; } }],
  ["write.spec.wire", writeAs(other), { status: 204, headers: [["Wire-Version", other]] }],
  ["write.spec.wire.malformed", writeAs("v2.0"), { status: 204, headers: [["Wire-Version", other]] }],
  ["write.edited.method", writeHeld, { status: 204, headers: [["Wire-Version", other]], onSend: () => { edited.method = "GET"; } }],
  ["read.edited.validator", readHeld, { status: 304, headers: [["Wire-Version", WIRE_VERSION]], onSend: () => { editedRead.ifNoneMatch = "\"v1\""; } }],
  ["read.envelope.text", read, { status: 404, body: envelopeShaped, headers: [["Content-Type", "text/plain"], ["Wire-Version", WIRE_VERSION]] }],
  ["read.envelope.untyped", read, { status: 404, body: envelopeShaped, headers: [["Wire-Version", WIRE_VERSION]] }],
  ["read.300", read, { status: 300, body: envelopeShaped, headers: [json, ["Wire-Version", WIRE_VERSION]] }],
  ["read.untyped", read, { status: 200, body: note, headers: [["Wire-Version", WIRE_VERSION]] }],
  ["read.text", read, { status: 200, body: note, headers: [["Content-Type", "text/plain"], ["Wire-Version", WIRE_VERSION]] }],
  ["read.undeclared", read, { status: 203, body: note, headers: [json, ["Wire-Version", WIRE_VERSION]] }],
];
for (const [name, call, answer] of cases) {
  serve(answer);
  const before = changes.length;
  const r = await call();
  console.log(name + " " + JSON.stringify({ ok: r.ok, status: r.status, failure: r.failure, code: r.code, changed: changes.slice(before) }));
}
`

// Each testdata transport reads an answer only under one version, a write's
// one that serves the wire its spec was sent with whatever the caller edits
// it to after, so another generated client's spec goes and is judged under
// its own wire and a wire that is no version is invalid; any other answer is
// unexpected and a version that does not serve is a wire change, judged by the method and validator dispatched. A success
// needs its media type; only a JSON 4xx or 5xx is an envelope, http or
// refused by the union; other 4xx and 5xx are unexpected, a 300 or
// undeclared 2xx decode.
func TestWireVersionAuthority(t *testing.T) {
	want := strings.Join([]string{
		`read.bundle {"ok":true,"status":200,"changed":[]}`,
		`read.other {"ok":true,"status":200,"changed":["2.0"]}`,
		`read.absent {"ok":false,"status":200,"failure":"unexpected","changed":[]}`,
		`read.later {"ok":true,"status":200,"changed":[]}`,
		`read.respelt {"ok":false,"status":200,"failure":"unexpected","changed":[]}`,
		`read.short {"ok":false,"status":200,"failure":"unexpected","changed":[]}`,
		`read.doubled {"ok":false,"status":200,"failure":"unexpected","changed":[]}`,
		`read.envelope {"ok":false,"status":404,"failure":"http","code":"note_missing","changed":[]}`,
		`read.envelope.absent {"ok":false,"status":404,"failure":"unexpected","changed":[]}`,
		`read.unlisted {"ok":false,"status":404,"failure":"refused","code":"not_listed","changed":[]}`,
		`read.malformed {"ok":false,"status":404,"failure":"unexpected","changed":[]}`,
		`cover.304 {"ok":true,"status":304,"changed":[]}`,
		`cover.304.absent {"ok":false,"status":304,"failure":"unexpected","changed":[]}`,
		`read.304 {"ok":false,"status":304,"failure":"decode","changed":[]}`,
		`write.bundle {"ok":true,"status":204,"changed":[]}`,
		`write.absent {"ok":false,"status":204,"failure":"unexpected","changed":[]}`,
		`write.later {"ok":true,"status":204,"changed":[]}`,
		`write.other {"ok":false,"status":204,"failure":"unexpected","changed":["2.0"]}`,
		`write.mismatch {"ok":false,"status":409,"failure":"http","code":"wire_mismatch","changed":["2.0"]}`,
		`write.edited.wire.sent {"ok":true,"status":204,"changed":[]}`,
		`write.edited.wire.new {"ok":false,"status":204,"failure":"unexpected","changed":["2.0"]}`,
		`write.spec.wire {"ok":true,"status":204,"changed":[]}`,
		`write.spec.wire.malformed {"ok":false,"status":0,"failure":"invalid","changed":[]}`,
		`write.edited.method {"ok":false,"status":204,"failure":"unexpected","changed":["2.0"]}`,
		`read.edited.validator {"ok":false,"status":304,"failure":"decode","changed":[]}`,
		`read.envelope.text {"ok":false,"status":404,"failure":"unexpected","changed":[]}`,
		`read.envelope.untyped {"ok":false,"status":404,"failure":"unexpected","changed":[]}`,
		`read.300 {"ok":false,"status":300,"failure":"decode","changed":[]}`,
		`read.untyped {"ok":false,"status":200,"failure":"decode","changed":[]}`,
		`read.text {"ok":false,"status":200,"failure":"decode","changed":[]}`,
		`read.undeclared {"ok":false,"status":203,"failure":"decode","changed":[]}`,
		"",
	}, "\n")
	for name, tr := range transportRegistries(t) {
		t.Run(name, func(t *testing.T) {
			tr.files["main.ts"] = tr.files["serve.ts"] + authorityMain
			delete(tr.files, "serve.ts")
			if out := runHTTPWireTS(t, tr.reg, tr.files); out != want {
				t.Errorf("node output:\n%s\nwant:\n%s", out, want)
			}
		})
	}
}

const bytesMain = `
import { coversGet, coversGetEndpoint } from "./client.gen.js";

const jpeg = new Uint8Array([0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 0x4a, 0x46, 0x49, 0x46, 0x00, 0x01]);
const png = new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
const marker: [string, string] = ["Wire-Version", WIRE_VERSION];
const cases: [string, Served][] = [
  ["image/jpeg", { status: 200, body: jpeg, headers: [["Content-Type", "image/jpeg"], marker] }],
  ["image/png", { status: 200, body: png, headers: [["Content-Type", "image/png"], marker] }],
  ["empty", { status: 200, headers: [["Content-Type", "image/png"], marker] }],
  ["untyped", { status: 200, body: png, headers: [marker] }],
];
// A row declaring its media type in another case, which generation keeps.
const mixed = { ...coversGetEndpoint.request({ id: "a" })!, answers: { 200: { body: "bytes", types: ["Image/PNG"] } } } as const;
const show = async (name: string, r: { readonly ok: boolean; readonly failure?: string; readonly data?: Blob }): Promise<void> => {
  const got = r.ok && r.data !== undefined ? [r.data.type, Array.from(new Uint8Array(await r.data.arrayBuffer()))] : r.ok ? r : r.failure;
  console.log(name + " " + JSON.stringify(got));
};
for (const [name, answer] of cases) {
  serve(answer);
  await show(name, await coversGet({ id: "a" }));
}
serve({ status: 200, body: png, headers: [["Content-Type", "image/png"], marker] });
await show("mixed", await dispatch<Blob, string, 200>(mixed, coversGetEndpoint.decode));
serve({ status: 200, headers: [["Content-Type", "image/png"], marker] });
await show("mixed.empty", await dispatch<Blob, string, 200>(mixed, coversGetEndpoint.decode));
`

// A bytes answer reaches decode as the bytes sent under the media type the
// answer names: a JPEG's 0xff 0xd8 survives, a PNG on a row listing JPEG
// first stays image/png, an absent body is a zero-byte download, an answer
// naming no listed type is decode, and a type declared in another case
// matches by its lowercase essence (RFC 9110 section 8.3.1).
func TestBinaryDownloadBytes(t *testing.T) {
	want := strings.Join([]string{
		`image/jpeg ["image/jpeg",[255,216,255,224,0,16,74,70,73,70,0,1]]`,
		`image/png ["image/png",[137,80,78,71,13,10,26,10]]`,
		`empty ["image/png",[]]`,
		`untyped "decode"`,
		`mixed ["image/png",[137,80,78,71,13,10,26,10]]`,
		`mixed.empty ["image/png",[]]`,
		"",
	}, "\n")
	for name, tr := range transportRegistries(t) {
		t.Run(name, func(t *testing.T) {
			tr.files["main.ts"] = tr.files["serve.ts"] + bytesMain
			delete(tr.files, "serve.ts")
			if out := runHTTPWireTS(t, tr.reg, tr.files); out != want {
				t.Errorf("node output:\n%s\nwant:\n%s", out, want)
			}
		})
	}
}

// An open reason set's type takes a listed reason and any other string, and
// a comparison with a listed one compiles; a closed set's narrows to its
// listed reasons and takes no other string.
func TestOpenReasonTSType(t *testing.T) {
	newReg := func() *testRegistry {
		r := tableRegistry(t, derivedTable(t, withRowsNamed("notes.save")))
		return r
	}
	main := `import type { NotesSaveReasons } from "./client.gen.js";
type Open = NotesSaveReasons["bad_body"];
const listed: Open = "text";
const anyField: Open = "any other field";
type Closed = NotesSaveReasons["note_missing"];
const closed: Closed = "archived";
function isText(r: Open): boolean {
  return r === "text";
}
function other(r: Closed): "deleted" | "archived" {
  if (r === "archived") {
    return "deleted";
  }
  const left: "deleted" = r;
  return left;
}
console.log([listed, anyField, closed, isText(listed), isText(anyField), other(closed)].join(" "));
`
	if out := runHTTPWireTS(t, newReg(), map[string]string{"api-client.ts": transportTS(t), "main.ts": main}); out != "text any other field archived true false deleted\n" {
		t.Errorf("node output = %q", out)
	}
	tscRefuses(t, httpwireProject(t, newReg(), map[string]string{
		"api-client.ts": transportTS(t),
		"main.ts": `import type { NotesSaveReasons } from "./client.gen.js";
export const r: NotesSaveReasons["note_missing"] = "other";
`,
	}), `"other"`)
}
