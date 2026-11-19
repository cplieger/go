//go:build integration

package wiregen_test

import (
	"path/filepath"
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
// transport, and its ENDPOINTS hold every row, mount row included, by name
// with the row's statuses, the primary first.
func TestTableClientAgainstTransport(t *testing.T) {
	r := tableRegistry(derivedTable(t, noFormatterRows))
	r.opts = append(r.opts, wiregen.WithTransportImport("./api-client.js"), wiregen.WithOpenAPIFiles(filepath.Join(t.TempDir(), "openapi.json")))
	out := runTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": tableMain})
	want := strings.Join([]string{
		`rows [["notes.list","notes.list",[200]],["notes.read","notes.read",[200]],["notes.save","notes.save",[200]],` +
			`["notes.remove","notes.remove",[204]],["notes.recent","notes.recent",[200,204]],["jobs.start","jobs.start",[202]],` +
			`["users.register","users.register",[201,200]],["archive.export","archive.export",[200]],["auth.sso","auth.sso",[303]],` +
			`["events.stream","events.stream",[200]],["keys.rotate","keys.rotate",[200]],["files.get","files.get",[200]]]`,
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

// An open reason set's type takes a listed reason and any other string, and
// a comparison with a listed one compiles; a closed set's narrows to its
// listed reasons and takes no other string.
func TestOpenReasonTSType(t *testing.T) {
	newReg := func() *testRegistry {
		r := tableRegistry(derivedTable(t, noFormatterRows))
		r.opts = append(r.opts, wiregen.WithTransportImport("./api-client.js"), wiregen.WithOpenAPIFiles(filepath.Join(t.TempDir(), "openapi.json")))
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
	if out := runTS(t, newReg(), map[string]string{"api-client.ts": transportTS(t), "main.ts": main}); out != "text any other field archived true false deleted\n" {
		t.Errorf("node output = %q", out)
	}
	tscFails(t, newReg(), map[string]string{
		"api-client.ts": transportTS(t),
		"main.ts": `import type { NotesSaveReasons } from "./client.gen.js";
export const r: NotesSaveReasons["note_missing"] = "other";
`,
	}, `"other"`)
}
