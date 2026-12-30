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

// TestGuardHeaderArguments runs the arguments of headers only the guard
// reads: each is sent under its canonical name beside the row's own, one a
// caller must send is refused by tsc when it is missing, and a value no
// header carries, one past its length and one outside its list send nothing.
func TestGuardHeaderArguments(t *testing.T) {
	r := tableRegistry(t, derivedTable(t, withGuardHeaders))
	out := runHTTPWireTS(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": `import { jobsStartEndpoint, notesAuditEndpoint, type JobsStartArgs } from "./client.gen.js";

declare const body: JobsStartArgs["body"];
const job = (globalThis as unknown as { body?: typeof body }).body ?? ({ kind: "scan" } as unknown as typeof body);
for (const spec of [
  notesAuditEndpoint.request({ id: "n1", fixtureAs: "ann", fixtureSelf: "1" }),
  jobsStartEndpoint.request({ body: job, actingAs: "bot" }),
  jobsStartEndpoint.request({ body: job }),
  jobsStartEndpoint.request({ body: job, actingAs: "b\u00f6t" }),
  jobsStartEndpoint.request({ body: job, actingAs: "abcdefgh" }),
  jobsStartEndpoint.request({ body: job, actingAs: "abcdefghi" }),
  notesAuditEndpoint.request({ id: "n1", fixtureAs: "ann", fixtureSelf: "2" }),
]) {
  console.log(JSON.stringify(spec === undefined ? null : (spec.headers ?? {})));
}
`})
	want := strings.Join([]string{`{"Fixture-As":"ann","Fixture-Self":"1"}`, `{"Acting-As":"bot"}`, `{}`, `null`, `{"Acting-As":"abcdefgh"}`, `null`, `null`, ""}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
	tscFails(t, r, map[string]string{"api-client.ts": transportTS(t), "main.ts": `import { notesAudit } from "./client.gen.js";
await notesAudit({ id: "n1", fixtureAs: "ann" });
`}, "fixtureSelf")
}
