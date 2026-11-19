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
	r := tableRegistry(derivedTable(t))
	r.opts = append(r.opts, wiregen.WithTransportImport("./api-client.js"), wiregen.WithOpenAPIFiles(filepath.Join(t.TempDir(), "openapi.json")))
	out := runTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": tableMain})
	want := strings.Join([]string{
		`rows [["notes.list","notes.list",[200]],["notes.read","notes.read",[200]],["notes.save","notes.save",[200]],` +
			`["notes.remove","notes.remove",[204]],["notes.recent","notes.recent",[200,204]],["jobs.start","jobs.start",[202]],` +
			`["users.register","users.register",[201,200]],["archive.export","archive.export",[200]],["auth.sso","auth.sso",[303]],` +
			`["events.stream","events.stream",[200]],["files.get","files.get",[200]]]`,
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
