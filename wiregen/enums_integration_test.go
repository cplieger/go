//go:build integration

package wiregen_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/enums"
	"github.com/cplieger/go/wiregen/v3/testdata/enums/owner"
)

// A required TextEnum field decodes each named member and refuses the zero
// value however a client spells it.
func TestRequiredEnumWithUnnamedZero_decoder(t *testing.T) {
	r := enumsReg([]wiregen.EnumRef{wiregen.TextEnum[enums.Level]()}, wiregen.TypeRef[enums.Job]())
	out := runTS(t, r, map[string]string{"main.ts": `import { decodeJob } from "./decoders.gen.js";
for (const body of ['{"level":"low"}', '{"level":"high"}', '{"level":0}', '{"level":""}', '{}']) {
  try {
    decodeJob(JSON.parse(body));
    console.log(body + " ok");
  } catch {
    console.log(body + " refused");
  }
}
`})
	want := strings.Join([]string{
		`{"level":"low"} ok`, `{"level":"high"} ok`,
		`{"level":0} refused`, `{"level":""} refused`, `{} refused`, "",
	}, "\n")
	if out != want {
		t.Errorf("node output:\n%s\nwant:\n%s", out, want)
	}
}

// ENUM_VALUES reads back in each const block's order, and tsc keeps it
// read-only.
func TestEnumValuesExport_node(t *testing.T) {
	r := enumsReg([]wiregen.EnumRef{wiregen.TextEnum[enums.Level](), wiregen.StringEnum[owner.Role]()}, wiregen.TypeRef[enums.Job](), wiregen.TypeRef[enums.Member]())
	out := runTS(t, r, map[string]string{"main.ts": `import { ENUM_VALUES } from "./types.gen.js";
console.log(JSON.stringify(ENUM_VALUES));
`})
	if want := `{"Level":["low","high"],"Role":["admin","user"]}` + "\n"; out != want {
		t.Errorf("node output = %q, want %q", out, want)
	}
	tscFails(t, r, map[string]string{"main.ts": `import { ENUM_VALUES } from "./types.gen.js";
ENUM_VALUES.Level.push("low");
`}, "push")
}
