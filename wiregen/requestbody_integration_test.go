//go:build integration

package wiregen_test

import (
	"slices"
	"strings"
	"testing"
)

// bodyMain calls a row of each request kind, after a prelude that defines
// lastBody() over one transport, and prints what each request sent.
const bodyMain = `import { coversSave, notesAttach, notesDelete, notesSave } from "./client.gen.ts";
const bytes = [137, 80, 78, 71, 0, 255];
const blob = new Blob([new Uint8Array(bytes)], { type: "text/plain" });
await notesDelete({ id: "n1" });
console.log("none", await lastBody());
await notesSave({ id: "n1", body: { text: "t" }, ifMatch: "0123456789abcdef.1" });
console.log("json", await lastBody());
await notesAttach({ id: "n1", body: blob, bodyType: "image/jpeg" });
console.log("bytes of two types", await lastBody());
await coversSave({ id: "n1", body: blob, ifMatch: "0123456789abcdef.1" });
console.log("bytes of one type", await lastBody());
await coversSave({ id: "n1", body: new Blob([]), ifMatch: "0123456789abcdef.1" });
console.log("an empty blob", await lastBody());
`

// bodyPreludes set up each testdata transport for bodyMain: lastBody()
// answers the last request's Content-Type and its body, as JSON text or
// as its bytes.
var bodyPreludes = map[string]string{
	"api-client.ts": `import { json, marked, recorded, respondWith } from "./api-client.ts";
respondWith((spec) => marked(spec.method === "PUT" || spec.method === "DELETE" ? { status: 204 } : json({ status: 200, body: { id: "n1", text: "t", tag: "0123456789abcdef.1" } })));
const lastBody = async (): Promise<string> => {
  const b = recorded.at(-1)?.body;
  if (b === undefined) {
    return "no body";
  }
  return b.kind === "json" ? "application/json " + JSON.stringify(b.value) : b.type + " " + JSON.stringify([...new Uint8Array(await b.value.arrayBuffer())]);
};
`,
	"fetch-client.ts": `import { useFetch } from "./fetch-client.ts";
// Each answer carries the Wire-Version a write was sent under, so it
// counts as this API's whichever generated client sent it.
const wireOf = (init?: RequestInit): string => new Headers(init?.headers).get("Wire-Version") ?? "0123456789abcdef";
let last: RequestInit | undefined;
useFetch(async (_url, init) => {
  last = init;
  return init?.method === "PUT" || init?.method === "DELETE"
    ? new Response(null, { status: 204, headers: { "Wire-Version": wireOf(init) } })
    : new Response(JSON.stringify({ id: "n1", text: "t", tag: "0123456789abcdef.1" }), { status: 200, headers: { "Content-Type": "application/json", "Wire-Version": wireOf(init) } });
});
const lastBody = async (): Promise<string> => {
  const type = new Headers(last?.headers).get("Content-Type");
  if (last?.body == null) {
    return type === null ? "no body" : "a Content-Type with no body";
  }
  const sent = new Uint8Array(await new Response(last.body).arrayBuffer());
  return type + " " + (type === "application/json" ? new TextDecoder().decode(sent) : JSON.stringify([...sent]));
};
`,
}

// TestRequestBodySent: a row with neither Request nor RequestTypes sends no
// body; a Request row sends its argument as {kind: "json"}; a RequestTypes
// row's function takes a Blob and sends it as {kind: "bytes"} under the
// row's one media type, or under the bodyType argument when the row lists
// several, whatever type the Blob itself carries. tsc refuses a body
// that is no Blob, a bodyType outside the row's list, a missing bodyType
// on a row of several and one on a row of one.
func TestRequestBodySent(t *testing.T) {
	want := []string{
		"none no body",
		`json application/json {"text":"t"}`,
		"bytes of two types image/jpeg [137,80,78,71,0,255]",
		"bytes of one type image/webp [137,80,78,71,0,255]",
		"an empty blob image/webp []",
	}
	rows := withRowsNamed("notes.delete", "notes.save", "notes.attach", "covers.save")
	for _, transport := range transportFiles {
		t.Run(transport, func(t *testing.T) {
			_, out := transportClient(t, tableRegistry(t, derivedTable(t, rows)), transport, bodyPreludes[transport]+bodyMain)
			if got := strings.Split(strings.TrimSuffix(out, "\n"), "\n"); !slices.Equal(got, want) {
				t.Errorf("node output:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
	for _, c := range []struct{ name, call, want string }{
		{"a body that is no Blob", `coversSave({ id: "n1", body: "png", ifMatch: "0123456789abcdef.1" })`, "Blob"},
		{"a bodyType outside the list", `notesAttach({ id: "n1", body: new Blob([]), bodyType: "image/webp" })`, "image/webp"},
		{"no bodyType on a row of several", `notesAttach({ id: "n1", body: new Blob([]) })`, "bodyType"},
		{"a bodyType on a row of one", `coversSave({ id: "n1", body: new Blob([]), bodyType: "image/webp", ifMatch: "0123456789abcdef.1" })`, "bodyType"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tscRefuses(t, httpwireProject(t, tableRegistry(t, derivedTable(t, rows)), map[string]string{
				"api-client.ts": transportTS(t),
				"main.ts":       "import * as client from \"./client.gen.js\";\nexport const r = client." + c.call + ";\n",
			}), c.want)
		})
	}
}
