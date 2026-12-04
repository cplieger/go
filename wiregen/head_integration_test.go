//go:build integration

package wiregen_test

import (
	"testing"

	"github.com/cplieger/go/wiregen/v3"
)

const headRecordingMain = `import { clientRequest, recorded, respondWith, useWire, wireChanges } from "./api-client.js";
import { WIRE_VERSION, notesReadEndpoint } from "./client.gen.js";

const other = "fedcba9876543210";
const get = notesReadEndpoint.request({ id: "n1" });
if (get === undefined) {
  throw new Error("request() refused n1");
}
const head = { ...get, method: "HEAD" as const, answers: { 200: { body: "none" } } as const };
useWire(WIRE_VERSION);
respondWith(() => ({ status: 200, headers: [["Wire-Version", other]] }));
const r = await clientRequest<undefined, string, 200>(head, () => undefined);
console.log(JSON.stringify({ ok: r.ok, status: r.status, method: recorded[0]?.method, changed: wireChanges }));
`

const headFetchMain = `import { clientRequest, useFetch, wireChanges } from "./fetch-client.js";
import { WIRE_VERSION, notesReadEndpoint } from "./client.gen.js";

const other = "fedcba9876543210";
const get = notesReadEndpoint.request({ id: "n1" });
if (get === undefined) {
  throw new Error("request() refused n1");
}
const head = { ...get, method: "HEAD" as const, answers: { 200: { body: "none" } } as const };
let method: string | undefined;
let wire: string | null = null;
useFetch(((_url: URL, init?: RequestInit) => {
  method = init?.method;
  wire = new Headers(init?.headers).get("Wire-Version");
  return Promise.resolve(new Response(null, { status: 200, headers: [["Wire-Version", other]] }));
}) as typeof fetch, WIRE_VERSION);
const r = await clientRequest<undefined, string, 200>(head, () => undefined);
console.log(JSON.stringify({ ok: r.ok, status: r.status, method, wire, changed: wireChanges }));
`

// A HEAD spec, the GET descriptor's spec sent as HEAD with a bodiless
// answer (client-contract "Safe rows": it keeps the GET route), is a read for both testdata
// transports: it carries no Wire-Version, and a bodiless answer under a
// well-formed other version is ok with the change reported (rule 5;
// httpwire's isWrite in derive.go treats only GET and HEAD as reads).
func TestHeadSpecIsRead(t *testing.T) {
	for name, c := range map[string]struct {
		src                         func(*testing.T) string
		transport, file, main, want string
	}{
		"recording": {transportTS, "./api-client.js", "api-client.ts", headRecordingMain, `{"ok":true,"status":200,"method":"HEAD","changed":["fedcba9876543210"]}`},
		"fetch":     {fetchTS, "./fetch-client.js", "fetch-client.ts", headFetchMain, `{"ok":true,"status":200,"method":"HEAD","wire":null,"changed":["fedcba9876543210"]}`},
	} {
		t.Run(name, func(t *testing.T) {
			r := tableRegistry(t, derivedTable(t))
			r.opts = append(r.opts, wiregen.WithTransportImport(c.transport))
			if out := runHTTPWireTS(t, r, map[string]string{c.file: c.src(t), "main.ts": c.main}); out != c.want+"\n" {
				t.Errorf("node output:\n%s\nwant:\n%s", out, c.want)
			}
		})
	}
}
