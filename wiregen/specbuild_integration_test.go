//go:build integration

package wiregen_test

import (
	"strings"
	"testing"
)

const specBuildMain = `import { WIRE_VERSION, notesAudit, notesAuditEndpoint, notesDeleteEndpoint } from "./client.gen.js";
import { marked, recorded, respondWith, sentHeaders, useWire } from "./api-client.js";

useWire(WIRE_VERSION);
respondWith(() => marked({ status: 204 }));
console.log("wire", notesAuditEndpoint.request({ id: "n1", fixtureAs: "ann" })?.wire === WIRE_VERSION, notesDeleteEndpoint.request({ id: "n1" })?.wire === WIRE_VERSION);
const throwing = {
  id: "n1",
  get fixtureAs(): string {
    throw new Error("getter");
  },
};
let before = recorded.length;
console.log("throwing", JSON.stringify(await notesAudit(throwing)), recorded.length - before);
for (const v of ["李", "é", "a\u007f", "a\u0000", "a\tb", " a", "a ", "a b", "~"]) {
  before = recorded.length;
  const r = await notesAudit({ id: "n1", fixtureAs: v });
  const sent = recorded.length - before;
  console.log(JSON.stringify(v), r.ok === false && r.failure === "invalid" ? "invalid" : "sent", sent, sent === 1 ? JSON.stringify(sentHeaders.at(-1)?.get("Fixture-As")) : "");
}
`

// TestSpecBuild runs a row's built spec under node: every spec carries its
// document's WIRE_VERSION as wire, a throwing argument getter answers
// invalid with nothing sent, and a text header value outside visible ASCII
// and interior spaces (RFC 9110 section 5.5, httpwire.PatternHeader) is
// refused the same way rather than reaching Headers, which throws on a value
// outside Latin-1, sends the rest as bytes the binder decodes otherwise and
// strips an edge space.
func TestSpecBuild(t *testing.T) {
	r := tableRegistry(t, derivedTable(t, withRowsNamed("notes.audit", "notes.delete")))
	out := runHTTPWireTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": specBuildMain})
	want := strings.Join([]string{
		"wire true true",
		`throwing {"ok":false,"failure":"invalid","status":0,"mayHaveRun":false} 0`,
		`"李" invalid 0 `,
		`"é" invalid 0 `,
		"\"a\x7f\" invalid 0 ", // JSON.stringify leaves DEL unescaped
		`"a\u0000" invalid 0 `,
		`"a\tb" invalid 0 `,
		`" a" invalid 0 `,
		`"a " invalid 0 `,
		`"a b" sent 1 "a b"`,
		`"~" sent 1 "~"`,
		"",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
}
