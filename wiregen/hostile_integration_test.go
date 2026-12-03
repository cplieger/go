//go:build integration

package wiregen_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/hostile"
)

// The hostile set ends a string literal (a quote, a backslash), a comment
// ("*/" followed by code) or a line (LF, CR, U+2028 and U+2029, line
// terminators in ECMA-262 section 12.3), or would close an inline script
// ("</script>"). A string that escaped its literal or comment shows as an
// INJECTED export or a tsc refusal; one written wrongly reads back unequal.
// httpwire's Derive holds a table's reasons and event names to its code
// grammar, so no hostile text reaches them.

const (
	hostileSummary     = `Read "a" note \ */ export const INJECTED_SUMMARY = 1; /* </script>`
	hostileDescription = "Line one.\nLine two \u2028 */ export const INJECTED_DESCRIPTION = 1; /*\r\nend \u2029 </script>"
	// A remediation is one line: httpwire's catalog refuses a line break.
	hostileRemediation = `Say "retry" \ then */ export const INJECTED_REMEDIATION = 1; /* </script>`
)

var hostileEvents = []string{
	`quote"d`,
	"*/ export const INJECTED_EVENT = 1; /*",
	"</script>",
	"a\u2028b\u2029c",
	`back\slash\`,
}

// hostileProbe imports every generated module, prints the exports an early
// comment close would have added, then the strings the modules hold.
const hostileProbe = `import { readdirSync } from "node:fs";
const injected = [];
const modules = {};
for (const f of readdirSync(".").filter((f) => f.endsWith(".gen.ts")).sort()) {
  modules[f] = await import("./" + f);
  injected.push(...Object.keys(modules[f]).filter((k) => k.startsWith("INJECTED")).map((k) => f + ":" + k));
}
console.log(JSON.stringify(injected));
const probe = JSON.parse(process.env.PROBE ?? "{}");
const out = {};
if (probe.code) {
  out.remediation = modules["client.gen.ts"].ERROR_CODES[probe.code].remediation;
}
if (probe.moods) {
  const decoders = modules["decoders.gen.ts"];
  const refused = (v) => {
    try {
      decoders.decodeCard({ mood: v });
      return false;
    } catch {
      return true;
    }
  };
  out.refused = probe.moods.map((m) => refused(m + "!"));
  out.decoded = probe.moods.map((m) => decoders.decodeCard({ mood: m }).mood);
  out.events = probe.events.map((e) => modules["events.gen.ts"].decodeEventFrame(e, { mood: probe.moods[0] }).event);
  out.eventNames = Object.keys(modules["events.gen.ts"].EVENT_DECODERS);
}
console.log(JSON.stringify(out));
`

// hostileRun generates r beside the recording transport, requires tsc to
// accept every file, and runs the probe with probe in its environment,
// answering the INJECTED exports and the probe's answer.
func hostileRun(t *testing.T, r *testRegistry, probe any) ([]string, map[string]json.RawMessage) {
	t.Helper()
	r.opts = append(slices.Clone(r.opts), wiregen.WithTransportImport("./api-client.js"))
	dir := httpwireProject(t, r, map[string]string{"api-client.ts": transportTS(t), "probe.mjs": hostileProbe})
	if out, err := tsc(t, dir, "-p", "tsconfig.json", "--noEmit"); err != nil {
		t.Fatalf("tsc refused the generated files: %v\n%s", err, out)
	}
	b, err := json.Marshal(probe)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PROBE", string(b))
	out, err := tool(t, dir, "node", "--experimental-strip-types", "--no-warnings", "--import", "./hooks.mjs", "probe.mjs")
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("the probe printed %d lines, want 2:\n%s", len(lines), out)
	}
	var injected []string
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(lines[0]), &injected); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &got); err != nil {
		t.Fatal(err)
	}
	return injected, got
}

// requireJSON fails unless raw decodes to want.
func requireJSON[T any](t *testing.T, what string, raw json.RawMessage, want T) {
	t.Helper()
	var got T
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%s: %v in %s", what, err, raw)
	}
	b, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(b) != string(w) {
		t.Errorf("%s = %s, want %s", what, b, w)
	}
}

func TestHostileText(t *testing.T) {
	t.Run("table", func(t *testing.T) {
		d := derivedTable(t, func(tbl *httpwire.Table) {
			if err := tbl.Catalog.Add("hostile_refusal", httpserver.CodeSpec{Status: http.StatusConflict, Remediation: hostileRemediation}); err != nil {
				t.Fatal(err)
			}
			for i := range tbl.Endpoints {
				if ep := &tbl.Endpoints[i]; ep.Name == "notes.read" {
					ep.Summary, ep.Description = hostileSummary, hostileDescription
					ep.Codes = append(ep.Codes, "hostile_refusal")
				}
			}
		})
		r := tableRegistry(t, d)
		injected, got := hostileRun(t, r, map[string]string{"code": "hostile_refusal"})
		if len(injected) > 0 {
			t.Errorf("a comment closed early: the modules export %v", injected)
		}
		requireJSON(t, "ERROR_CODES.hostile_refusal.remediation", got["remediation"], hostileRemediation)
		doc := []byte(mustGen(t, r.openapiFile))
		if _, err := httpwire.ParseSchema(doc); err != nil {
			t.Errorf("ParseSchema: %v", err)
		}
		op := operationOf(decodeDoc(t, string(doc)), rowNamed(t, d, "notes.read"))
		if op["summary"] != hostileSummary || op["description"] != hostileDescription {
			t.Errorf("notes.read reads back summary %q, description %q", op["summary"], op["description"])
		}
	})
	t.Run("types, enums and events", func(t *testing.T) {
		// The fixture's const block order, which the document's enum keeps.
		moods := []string{
			string(hostile.MoodQuote), string(hostile.MoodBackslash), string(hostile.MoodNewline),
			string(hostile.MoodClose), string(hostile.MoodScript), string(hostile.MoodSeparator),
		}
		docPath := filepath.Join(t.TempDir(), "openapi.json")
		r := newTestRegistry(wiregen.WithOpenAPIFiles(docPath))
		r.OpenAPI = wiregen.OpenAPIInfo{Title: "Hostile", Version: "1.0.0"}
		r.Types = []wiregen.Type{wiregen.TypeRef[hostile.Card]()}
		r.Enums = []wiregen.EnumRef{wiregen.StringEnum[hostile.Mood]()}
		for _, name := range hostileEvents {
			r.Events = append(r.Events, r.event(name, "Card"))
		}
		injected, got := hostileRun(t, r, map[string]any{"moods": moods, "events": hostileEvents})
		if len(injected) > 0 {
			t.Errorf("a comment closed early: the modules export %v", injected)
		}
		requireJSON(t, "each mood with a byte added refused", got["refused"], []bool{true, true, true, true, true, true})
		requireJSON(t, "the decoded moods", got["decoded"], moods)
		requireJSON(t, "the decoded events", got["events"], hostileEvents)
		requireJSON(t, "EVENT_DECODERS' keys", got["eventNames"], slices.Sorted(slices.Values(hostileEvents)))
		doc, err := os.ReadFile(docPath)
		if err != nil {
			t.Fatal(err)
		}
		var m struct {
			Components struct {
				Schemas map[string]struct {
					Enum []string `json:"enum"`
				} `json:"schemas"`
			} `json:"components"`
		}
		if err := json.Unmarshal(doc, &m); err != nil {
			t.Fatalf("the document is no JSON: %v", err)
		}
		if got := m.Components.Schemas["Mood"].Enum; !slices.Equal(got, moods) {
			t.Errorf("the document's Mood enum = %q, want %q", got, moods)
		}
	})
}
