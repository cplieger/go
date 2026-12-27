//go:build integration

package wiregen_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/integers"
)

// noEchoMarks are the texts the refused inputs below carry. No error a
// generated decoder or validator throws may hold one: an error about
// untrusted input names where it failed, never the input's own text, and a
// map key reads as [*].
var noEchoMarks = []string{"s3cret", "4242", "98765432109876543210"}

// errorChains type-checks and runs, under node, each call in calls (a
// TypeScript expression that throws) beside r's generated files and files,
// with head as main.ts's imports. It answers what each call threw: the
// message, then each cause's message after " <- ", and a cause that is no
// Error as "not an Error: " and its text.
func errorChains(t *testing.T, r *testRegistry, files map[string]string, head string, calls []string) []string {
	t.Helper()
	var main strings.Builder
	main.WriteString(head)
	main.WriteString(`
const chain = (e: unknown): string => {
  const parts: string[] = [];
  let c: unknown = e;
  for (; c instanceof Error; c = c.cause) {
    parts.push(c.message);
  }
  if (c !== undefined) {
    parts.push("not an Error: " + globalThis.String(c));
  }
  return parts.join(" <- ");
};
const calls: (() => unknown)[] = [
`)
	for _, c := range calls {
		main.WriteString("  () => " + c + ",\n")
	}
	main.WriteString(`];
for (const f of calls) {
  try {
    f();
    console.log("no throw");
  } catch (e) {
    console.log(chain(e));
  }
}
`)
	files["main.ts"] = main.String()
	out := runHTTPWireTS(t, r, files)
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != len(calls) {
		t.Fatalf("node printed %d lines for %d calls:\n%s", len(lines), len(calls), out)
	}
	return lines
}

// TestDecoderErrorsCarryNoInput: every generated check that refuses a
// value names the place, the schema's own choices or bounds, and never the
// value: an enum member, a const field and a union tag (reqOneOf, a whole
// object included), an enum list element, a map value and a map key
// (decodeRecord, checkKeys, checkInstantKeys), an integer out of range
// (checkRange, checkDecimal), an SSE event name, and text a hand-written
// caller hands checkDecimal or checkKeys that BigInt cannot read.
func TestDecoderErrorsCarryNoInput(t *testing.T) {
	counts := newTestRegistry()
	counts.Types = []wiregen.Type{wiregen.TypeRef[integers.Counts](), wiregen.TypeRef[integers.Inner]()}
	countsBody := `{"values":{"a":1},"inner":{"n":1},"list":[1],"i":1,"i64":1,"u32":1,"f":1.5,"i8":1,"u8":4242,"small":1}`
	tally := `{"values":{},"list":[],"big":"0","ubig":"0","day":"0"`
	cases := []struct {
		name  string
		r     *testRegistry
		files map[string]string
		head  string
		calls []string
		want  []string
	}{{
		name: "enum, const and tag",
		r:    literalReg(),
		head: "import { decodeA } from \"./decoders.gen.js\";\n",
		calls: []string{
			`decodeA({ kind: "s3cret", tag: "x", n: 1 })`,
			`decodeA({ kind: "a", tag: "s3cret", n: 1 })`,
			`decodeA({ kind: { s3cret: ["s3cret"] }, tag: "x", n: 1 })`,
		},
		want: []string{"$.a.kind: expected one of a", "$.a.tag: expected one of x", "$.a.kind: expected one of a"},
	}, {
		name:  "union tag",
		r:     unionReg(),
		head:  "import { decodeHolder } from \"./decoders.gen.js\";\n",
		calls: []string{`decodeHolder({ timing: { kind: "s3cret" }, shapes: [] })`},
		want:  []string{"$.timing.kind: expected one of identity|shift|linear"},
	}, {
		name: "enum element and map value",
		r:    crossrefRegistry(),
		head: "import { decodeContainer } from \"./decoders.gen.js\";\n",
		calls: []string{
			`decodeContainer({ items: [], by_key: {}, statuses: ["s3cret"] })`,
			`decodeContainer({ items: [], by_key: { s3cret: null }, statuses: [] })`,
		},
		want: []string{
			"$.container.statuses[0]: invalid enum value <- invalid enum value",
			"$.container.by_key[*]: $.item: expected object, got null <- $.item: expected object, got null",
		},
	}, {
		name:  "named map value",
		r:     mapReg(t),
		files: map[string]string{"api-client.ts": transportTS(t)},
		head:  "import { decodeLabels } from \"./decoders.gen.js\";\n",
		calls: []string{`decodeLabels({ s3cret: { nom: "s3cret" } })`},
		want:  []string{"$.labels[*]: $.item.name: expected string, got undefined <- $.item.name: expected string, got undefined"},
	}, {
		name:  "integer range",
		r:     counts,
		head:  "import { decodeCounts } from \"./decoders.gen.js\";\n",
		calls: []string{"decodeCounts(" + countsBody + ")"},
		want:  []string{"$.counts.u8: expected an integer from 0 to 255"},
	}, {
		name:  "decimal value and key",
		r:     wideRegistry(t),
		files: map[string]string{"fetch-client.ts": fetchTS(t)},
		head:  "import { decodeTally } from \"./decoders.gen.js\";\n",
		calls: []string{
			"decodeTally(" + strings.Replace(tally, `"big":"0"`, `"big":"98765432109876543210"`, 1) + "})",
			"decodeTally(" + tally + `,"keys":{"98765432109876543210":"x"}})`,
			"decodeTally(" + tally + `,"keys":{"s3cret":"x"}})`,
		},
		want: []string{
			"$.tally.big: expected an integer from -9223372036854775808 to 9223372036854775807",
			"$.tally.keys[*]: expected an integer from 0 to 18446744073709551615",
			"$.tally.keys[*]: expected a match of ^(?:0|[1-9][0-9]*)$",
		},
	}, {
		name:  "instant key",
		r:     instantsRegistry(t),
		files: map[string]string{"fetch-client.ts": fetchTS(t)},
		head:  "import { decodeEvent } from \"./decoders.gen.js\";\n",
		calls: []string{`decodeEvent({ at: "2026-12-23T11:34:56Z", marks: { s3cret: "x" } })`},
		want:  []string{"$.event.marks[*]: expected an RFC 3339 date-time as a Go server writes it"},
	}, {
		name: "event name and hand-written calls",
		r:    newRegistry(),
		head: "import { decodeEventFrame } from \"./events.gen.js\";\nimport { checkDecimal, checkKeys } from \"./validators.gen.js\";\n",
		calls: []string{
			`decodeEventFrame("s3cret", {})`,
			`checkDecimal("s3cret", "0", "9")`,
			`checkKeys({ s3cret: 1 }, "^s", "0", "9")`,
		},
		want: []string{"$.event: unknown event name", "$: expected decimal integer text", "$[*]: expected decimal integer text"},
	}}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := map[string]string{}
			maps.Copy(files, c.files)
			got := errorChains(t, c.r, files, c.head, c.calls)
			for i, line := range got {
				if line != c.want[i] {
					t.Errorf("%s threw %q, want %q", c.calls[i], line, c.want[i])
				}
				for _, m := range noEchoMarks {
					if strings.Contains(line, m) {
						t.Errorf("%s threw %q, which carries the input's %q", c.calls[i], line, m)
					}
				}
			}
		})
	}
}
