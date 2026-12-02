//go:build integration

package wiregen_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
)

const tableMain = `import { respondWith } from "./api-client.js";
import { ENDPOINTS, filesGet, notesList, notesRecent, usersRegister } from "./client.gen.js";

const log = (label: string, v: unknown): void => console.log(label + " " + JSON.stringify(v));

log("rows", Object.entries(ENDPOINTS).map(([k, v]) => [k, v.name, v.statuses]));
respondWith((spec) => spec.path.startsWith("/api/users")
  ? { status: 201, body: { id: "u1", name: "n" } }
  : { status: 200, body: { items: [{ id: "a", text: "t", tag: "0000000000000000.1" }], offset: 0, total: 1 } });
log("register", await usersRegister({ body: { name: "n" } }));
log("list", await notesList({ limit: 1 }));
respondWith(() => ({ status: 204 }));
log("recent.204", await notesRecent());
respondWith(() => ({ status: 200, body: new Blob(["f"]) }));
log("file.ok", (await filesGet({ name: "a.txt" })).ok);
`

// The table's client compiles under strict tsc against the recording
// transport, and its ENDPOINTS hold every row, mount row included, sorted
// by name, with the row's statuses, the primary first.
func TestTableClientAgainstTransport(t *testing.T) {
	r := tableRegistry(t, derivedTable(t))
	r.opts = append(r.opts, wiregen.WithTransportImport("./api-client.js"))
	out := runHTTPWireTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": tableMain})
	want := strings.Join([]string{
		`rows [["archive.export","archive.export",[200]],["auth.sso","auth.sso",[303]],["covers.get","covers.get",[200]],` +
			`["events.stream","events.stream",[200]],["files.get","files.get",[200]],["jobs.import","jobs.import",[202]],` +
			`["jobs.start","jobs.start",[202]],["keys.rotate","keys.rotate",[200]],["notes.import","notes.import",[200]],` +
			`["notes.list","notes.list",[200]],["notes.read","notes.read",[200]],["notes.recent","notes.recent",[200,204]],` +
			`["notes.remove","notes.remove",[204]],["notes.save","notes.save",[200]],["users.register","users.register",[201,200]]]`,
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

// A conditional row's function takes an optional ifNoneMatch, which its
// spec carries only when given, and its result type holds the 304 arm the
// transport answers for it (client-contract rule 4); a row that is not
// conditional takes no ifNoneMatch and its result has no such arm.
func TestConditionalClient(t *testing.T) {
	newReg := func() *testRegistry {
		r := tableRegistry(t, derivedTable(t))
		r.opts = append(r.opts, wiregen.WithTransportImport("./api-client.js"))
		return r
	}
	main := `import { recorded, respondWith } from "./api-client.js";
import { coversGet } from "./client.gen.js";

const log = (label: string, v: unknown): void => console.log(label + " " + JSON.stringify(v));
const last = () => recorded[recorded.length - 1];

respondWith(() => ({ status: 304 }));
const held = await coversGet({ id: "a", ifNoneMatch: "\"v1\"" });
log("given", held);
log("given.spec", last());
if (held.ok && "notModified" in held) {
  const status: 304 = held.status;
  log("given.narrowed", status);
}
log("omitted", await coversGet({ id: "a" }));
log("omitted.spec", last());
respondWith(() => ({ status: 200, body: "jpeg" }));
const fresh = await coversGet({ id: "a", ifNoneMatch: "\"v1\"" });
log("fresh", fresh.ok && !("notModified" in fresh) ? fresh.data instanceof Blob : fresh);
`
	var codes, noEffect []byte
	d := derivedTable(t)
	for _, ep := range tableRows(d) {
		if ep.Name != "covers.get" {
			continue
		}
		codes, _ = json.Marshal(ep.Errors)
		var flagged []string
		for _, c := range ep.Errors {
			if s, ok := d.Catalog.Lookup(c); ok && s.NoEffect {
				flagged = append(flagged, string(c))
			}
		}
		noEffect, _ = json.Marshal(flagged)
	}
	out := runHTTPWireTS(t, newReg(), map[string]string{"api-client.ts": transportTS(t), "main.ts": main})
	want := strings.Join([]string{
		`given {"ok":true,"status":304,"notModified":true,"headers":{}}`,
		`given.spec {"method":"GET","path":"/api/covers/a","operation":"covers.get","answers":{"200":{"body":"bytes","types":["image/jpeg","image/png"]}},"ifNoneMatch":"\"v1\"","codes":` + string(codes) + `,"noEffect":` + string(noEffect) + `}`,
		`given.narrowed 304`,
		`omitted {"ok":false,"failure":"decode","status":304,"headers":{}}`,
		`omitted.spec {"method":"GET","path":"/api/covers/a","operation":"covers.get","answers":{"200":{"body":"bytes","types":["image/jpeg","image/png"]}},"codes":` + string(codes) + `,"noEffect":` + string(noEffect) + `}`,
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

// An open reason set's type takes a listed reason and any other string, and
// a comparison with a listed one compiles; a closed set's narrows to its
// listed reasons and takes no other string.
func TestOpenReasonTSType(t *testing.T) {
	newReg := func() *testRegistry {
		r := tableRegistry(t, derivedTable(t))
		r.opts = append(r.opts, wiregen.WithTransportImport("./api-client.js"))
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
