//go:build integration

package wiregen_test

import (
	"strings"
	"testing"
)

const rowHeadersMain = `import { notesAuditEndpoint, type NotesAuditArgs } from "./client.gen.js";

let reads = 0;
const counted = { id: "n1", fixtureAs: "ann", get fixtureTrace() { reads++; return true; } };
const inherited = Object.assign(Object.create({ fixtureTrace: true }) as { fixtureTrace?: boolean }, { id: "n1", fixtureAs: "ann" });
for (const spec of [
  notesAuditEndpoint.request({ id: "n1", fixtureAs: "ann" }),
  notesAuditEndpoint.request({ id: "n1", fixtureAs: "ann", fixtureTrace: false }),
  // A JavaScript caller can pass undefined, which exactOptionalPropertyTypes keeps out of the type.
  notesAuditEndpoint.request({ id: "n1", fixtureAs: "ann", fixtureTrace: undefined } as unknown as NotesAuditArgs),
  notesAuditEndpoint.request(inherited),
  notesAuditEndpoint.request(counted),
]) {
  console.log(JSON.stringify(spec?.headers));
}
console.log(reads);
`

// TestRowHeaderArguments runs a row's header arguments under node: each
// Headers field is one argument, named from its header in camel case and
// sent under the header's canonical name in spec.headers, an optional one
// only when it is an own property of the arguments and not undefined, read
// once. tsc refuses a call missing a required one.
func TestRowHeaderArguments(t *testing.T) {
	r := tableRegistry(t, derivedTable(t, withRowsNamed("notes.audit")))
	out := runHTTPWireTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": rowHeadersMain})
	want := strings.Join([]string{
		`{"Fixture-As":"ann"}`,
		`{"Fixture-As":"ann","Fixture-Trace":"false"}`,
		`{"Fixture-As":"ann"}`,
		`{"Fixture-As":"ann"}`,
		`{"Fixture-As":"ann","Fixture-Trace":"true"}`,
		"1",
		"",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
	tscFails(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": `import { notesAudit } from "./client.gen.js";
await notesAudit({ id: "n1" });
`}, "fixtureAs")
}
