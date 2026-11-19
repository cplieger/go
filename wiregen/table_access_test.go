package wiregen_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// The expected values here come from the fixture rows, httpwire's row
// fields and parsers, and the document shapes the table's readers agree on.

func rowNamed(t *testing.T, d *httpwire.Table, name string) *httpwire.Endpoint {
	t.Helper()
	rows := tableRows(d)
	i := slices.IndexFunc(rows, func(e httpwire.Endpoint) bool { return e.Name == name })
	if i < 0 {
		t.Fatalf("the table has no row %s", name)
	}
	return &rows[i]
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// headerParam is op's header parameter named name, compared
// case-insensitively (RFC 9110 section 5.1), or nil.
func headerParam(op map[string]any, name string) map[string]any {
	params, _ := op["parameters"].([]any)
	for _, p := range params {
		if n, _ := obj(p)["name"].(string); obj(p)["in"] == "header" && strings.EqualFold(n, name) {
			return obj(p)
		}
	}
	return nil
}

// noFormatterRows clears every Keyed and IfMatch row, whose client imports
// @cplieger/httpwire's formatters, which neither tsc nor node
// resolves with no npm release installed.
func noFormatterRows(tbl *httpwire.Table) {
	for i := range tbl.Endpoints {
		tbl.Endpoints[i].Keyed, tbl.Endpoints[i].IfMatch = false, false
	}
}

func jobRow(name, path string, a httpwire.Access) httpwire.Endpoint {
	return httpwire.Endpoint{
		Name: name, Method: http.MethodGet, Path: path, Summary: "S", Description: "D.",
		Response: reflect.TypeFor[table.Job](), Access: a,
	}
}

func TestAccessSecurity(t *testing.T) {
	d := derivedTable(t, func(tbl *httpwire.Table) {
		tbl.Endpoints = append(tbl.Endpoints,
			jobRow("keys.scoped", "/api/keys/scoped", httpwire.Access{Class: httpwire.Key, Scope: "read"}),
			jobRow("keys.any", "/api/keys/any", httpwire.Access{Class: httpwire.Key}))
	})
	doc := tableDoc(t, d)
	for name, want := range map[string]string{
		"users.register": `[]`,
		"notes.read":     `[{"session":[]}]`,
		"keys.scoped":    `[{"key":["read"]}]`,
		"keys.any":       `[{"key":[]}]`,
		"jobs.start":     `[{"session":[]},{"key":["operate"]}]`,
	} {
		t.Run(name, func(t *testing.T) {
			if got := jsonOf(t, operationOf(doc, rowNamed(t, d, name))["security"]); got != want {
				t.Errorf("security = %s, want %s", got, want)
			}
		})
	}
	schemes := obj(obj(doc["components"])["securitySchemes"])
	if got, want := jsonOf(t, schemes), `{"key":{"scheme":"bearer","type":"http"},"session":{"in":"cookie","name":"fixture_session","type":"apiKey"}}`; got != want {
		t.Errorf("securitySchemes = %s, want %s", got, want)
	}
}

func TestAccessExtension(t *testing.T) {
	s := httpwire.Session
	d := derivedTable(t, func(tbl *httpwire.Table) {
		tbl.Endpoints = append(tbl.Endpoints,
			jobRow("flags.recent", "/api/flags/recent", httpwire.Access{Class: s, RecentAuth: true}),
			jobRow("flags.https", "/api/flags/https", httpwire.Access{Class: s, HTTPS: true}),
			jobRow("flags.passive", "/api/flags/passive", httpwire.Access{Class: s, Passive: true}),
			jobRow("flags.person", "/api/flags/person", httpwire.Access{Class: s, PersonOnly: true}),
			jobRow("flags.scope", "/api/flags/scope", httpwire.Access{Class: httpwire.Key, Scope: "read"}))
	})
	doc := tableDoc(t, d)
	for name, want := range map[string]string{
		"notes.read":     `{"class":"session"}`,
		"users.register": `{"class":"public"}`,
		"jobs.start":     `{"class":"scoped","scope":"operate"}`,
		"flags.recent":   `{"class":"session","recent_auth":true}`,
		"flags.https":    `{"class":"session","https":true}`,
		"flags.passive":  `{"class":"session","passive":true}`,
		"flags.person":   `{"class":"session","person_only":true}`,
		"flags.scope":    `{"class":"key","scope":"read"}`,
		"files.get":      `{"class":"session"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if got := jsonOf(t, operationOf(doc, rowNamed(t, d, name))["x-access"]); got != want {
				t.Errorf("x-access = %s, want %s", got, want)
			}
		})
	}
}

// personOnlyText is the reach DESIGN gives a person-only action.
const personOnlyText = "Reachable only by a person's session, stepped up where the row asks for recent authentication or the action steps up, or by the owner over the app's admin socket; never by an API key."

func TestPersonOnlyExtension(t *testing.T) {
	d := derivedTable(t, func(tbl *httpwire.Table) {
		tbl.Endpoints = append(tbl.Endpoints,
			httpwire.Endpoint{
				Name: "secrets.retarget", Method: http.MethodPost, Path: "/api/secrets/retarget", Summary: "S", Description: "D.",
				Access: httpwire.Access{Class: httpwire.Session}, PersonActions: []string{httpwire.PersonSecretRetarget},
			},
			jobRow("flags.person", "/api/flags/person", httpwire.Access{Class: httpwire.Session, PersonOnly: true}))
	})
	doc := tableDoc(t, d)
	for name, actions := range map[string]string{
		"keys.rotate":      `["key_rotate"]`,
		"secrets.retarget": `["secret_retarget"]`,
		"flags.person":     `[]`,
	} {
		t.Run(name, func(t *testing.T) {
			want := `{"actions":` + actions + `,"description":` + jsonOf(t, personOnlyText) + `}`
			if got := jsonOf(t, operationOf(doc, rowNamed(t, d, name))["x-person-only"]); got != want {
				t.Errorf("x-person-only = %s, want %s", got, want)
			}
		})
	}
	t.Run("a plain row", func(t *testing.T) {
		if v, ok := operationOf(doc, rowNamed(t, d, "notes.read"))["x-person-only"]; ok {
			t.Errorf("notes.read carries x-person-only %v", v)
		}
	})
}

func TestPersonalAndShownOnce(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, c := range []struct {
		row, member string
		want        bool
	}{
		{"notes.recent", "x-personal", true},
		{"keys.rotate", "x-shown-once", true},
		{"notes.recent", "x-shown-once", false},
		{"keys.rotate", "x-personal", false},
		{"notes.read", "x-personal", false},
		{"notes.read", "x-shown-once", false},
	} {
		t.Run(c.row+" "+c.member, func(t *testing.T) {
			v, ok := operationOf(doc, rowNamed(t, d, c.row))[c.member]
			switch {
			case c.want && v != true:
				t.Errorf("%s = %v, want true", c.member, v)
			case !c.want && ok:
				t.Errorf("%s = %v, want absent", c.member, v)
			}
		})
	}
}

func TestReasonsExtension(t *testing.T) {
	d := derivedTable(t)
	r := tableRegistry(d)
	doc := decodeDoc(t, mustGen(t, r.openapiFile))
	want := `{"bad_body":{"listed":["text"],"open":true},"note_missing":{"listed":["deleted","archived"]}}`
	if got := jsonOf(t, operationOf(doc, rowNamed(t, d, "notes.save"))["x-reasons"]); got != want {
		t.Errorf("notes.save x-reasons = %s, want %s", got, want)
	}
	if v, ok := operationOf(doc, rowNamed(t, d, "notes.read"))["x-reasons"]; ok {
		t.Errorf("notes.read carries x-reasons %v", v)
	}
	client := mustGen(t, r.clientFile)
	iface := "export interface NotesSaveReasons {\n  readonly note_missing: \"deleted\" | \"archived\";\n  readonly bad_body: \"text\" | (string & {});\n}\n"
	if !strings.Contains(client, iface) {
		t.Errorf("the client holds no\n%s\nin:\n%s", iface, client)
	}
	if strings.Contains(client, "NotesReadReasons") {
		t.Error("the client writes a reasons interface for a row with no Reasons")
	}
}

func TestEventReadersExtension(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	want := `{"job_done":{"class":"key","scope":"read"},"note_changed":{"class":"session"}}`
	if got := jsonOf(t, operationOf(doc, rowNamed(t, d, "events.stream"))["x-events-access"]); got != want {
		t.Errorf("x-events-access = %s, want %s (heartbeat has no Readers)", got, want)
	}
	if v, ok := operationOf(doc, rowNamed(t, d, "notes.read"))["x-events-access"]; ok {
		t.Errorf("notes.read carries x-events-access %v", v)
	}
}

func TestClientFloorHeader(t *testing.T) {
	headerSchema := map[string]any{"type": "string", "pattern": httpwire.PatternHeader}
	t.Run("with a ClientHeader", func(t *testing.T) {
		d := derivedTable(t)
		doc := tableDoc(t, d)
		if doc["x-client-floor"] != "Fixture-Version" {
			t.Errorf("x-client-floor = %v, want Fixture-Version", doc["x-client-floor"])
		}
		for _, ep := range tableRows(d) {
			p := headerParam(operationOf(doc, &ep), "Fixture-Version")
			if p == nil || p["required"] != false || jsonOf(t, p["schema"]) != jsonOf(t, headerSchema) {
				t.Errorf("%s Fixture-Version parameter = %v, want an optional printable string", ep.Name, p)
			}
		}
	})
	t.Run("without one", func(t *testing.T) {
		d := derivedTable(t, func(tbl *httpwire.Table) { tbl.ClientHeader = "" })
		doc := tableDoc(t, d)
		if v, ok := doc["x-client-floor"]; ok {
			t.Errorf("x-client-floor = %v, want absent", v)
		}
		for _, ep := range tableRows(d) {
			if p := headerParam(operationOf(doc, &ep), "Fixture-Version"); p != nil {
				t.Errorf("%s has a floor header %v", ep.Name, p)
			}
		}
	})
	for _, h := range []string{"wire-version", "Idempotency-Key", "IF-MATCH"} {
		t.Run("a ClientHeader of "+h, func(t *testing.T) {
			r := tableRegistry(derivedTable(t, func(tbl *httpwire.Table) { tbl.ClientHeader = h }))
			_, err := r.openapiFile(t.Context())
			if want := `ClientHeader "` + h + `"`; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("Generate = %v, want a refusal naming %s", err, want)
			}
		})
	}
}

func TestWireVersionHeaderOnWrites(t *testing.T) {
	n := len(httpwire.WireVersion([]byte(`{}`)))
	want := jsonOf(t, map[string]any{"type": "string", "minLength": n, "maxLength": n, "pattern": httpwire.PatternHeader})
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, ep := range tableRows(d) {
		t.Run(ep.Name, func(t *testing.T) {
			p := headerParam(operationOf(doc, &ep), "Wire-Version")
			if ep.Method == http.MethodGet {
				if p != nil {
					t.Errorf("a read takes Wire-Version: %v", p)
				}
				return
			}
			if p == nil || p["required"] != false || jsonOf(t, p["schema"]) != want {
				t.Errorf("Wire-Version = %v, want optional with schema %s", p, want)
			}
		})
	}
}

func TestIfMatchHeaderRequired(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, ep := range tableRows(d) {
		t.Run(ep.Name, func(t *testing.T) {
			p := headerParam(operationOf(doc, &ep), "If-Match")
			switch {
			case !ep.IfMatch && p != nil:
				t.Errorf("a row that is not IfMatch takes If-Match: %v", p)
			case ep.IfMatch && (p == nil || p["required"] != true || jsonOf(t, p["schema"]) != `{"type":"string"}`):
				t.Errorf("If-Match = %v, want required, a string with no pattern", p)
			}
		})
	}
}

// The Idempotency-Key value is an RFC 9651 String around a 1 to 255
// character key (httpwire's idempotencyKeyOf): two quotes, and each key
// character one byte or, a quote or backslash, two.
func TestIdempotencyKeyHeaderRequired(t *testing.T) {
	want := jsonOf(t, map[string]any{"type": "string", "minLength": 1 + 2, "maxLength": 255*2 + 2, "pattern": httpwire.PatternHeader})
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, ep := range tableRows(d) {
		t.Run(ep.Name, func(t *testing.T) {
			p := headerParam(operationOf(doc, &ep), "Idempotency-Key")
			switch {
			case !ep.Keyed && p != nil:
				t.Errorf("a row that is not Keyed takes Idempotency-Key: %v", p)
			case ep.Keyed && (p == nil || p["required"] != true || jsonOf(t, p["schema"]) != want):
				t.Errorf("Idempotency-Key = %v, want required with schema %s", p, want)
			}
		})
	}
}

// httpwireHooks resolves @cplieger/httpwire to httpwire-headers.ts beside
// it: the formatters are the package's own source, and npm has no release
// to install.
const httpwireHooks = `import { registerHooks } from "node:module";
registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === "@cplieger/httpwire") {
      return { url: new URL("./httpwire-headers.ts", import.meta.url).href, shortCircuit: true };
    }
    return nextResolve(specifier, context);
  },
});
`

const keyedMain = `import { recorded, respondWith } from "./api-client.ts";
import { jobsStart, notesSave } from "./client.gen.ts";
respondWith(() => ({ status: 202, body: { id: "j1" } }));
console.log(JSON.stringify(await jobsStart({ idempotencyKey: 'k"1', body: { kind: "x" } })));
console.log(JSON.stringify(recorded.at(-1)?.headers));
console.log(JSON.stringify(await jobsStart({ idempotencyKey: "", body: { kind: "x" } })));
console.log(JSON.stringify(await jobsStart({ idempotencyKey: "\u00e9", body: { kind: "x" } })));
console.log(recorded.length);
respondWith(() => ({ status: 200, body: { id: "n1", text: "t", tag: "0123456789abcdef.8" } }));
console.log((await notesSave({ id: "n1", body: { text: "t" }, ifMatch: "0123456789abcdef.7" })).ok);
console.log(JSON.stringify(recorded.at(-1)?.headers));
console.log(JSON.stringify(await notesSave({ id: "n1", body: { text: "t" }, ifMatch: "W/x" })));
console.log(recorded.length);
`

func TestKeyedRowTakesRawKey(t *testing.T) {
	headers, err := os.ReadFile(filepath.Join("..", "httpwire", "web", "src", "headers.ts"))
	if err != nil {
		t.Fatal(err)
	}
	transport, err := os.ReadFile("testdata/client/api-client.ts")
	if err != nil {
		t.Fatal(err)
	}
	t.Run("the formatters", func(t *testing.T) {
		r := tableRegistry(derivedTable(t))
		r.opts = append(slices.Clone(r.opts), wiregen.WithTransportImport("./api-client.ts"),
			wiregen.WithOpenAPIFiles(filepath.Join(t.TempDir(), "openapi.json")))
		dir := nodeModules(t, t.Context(), r, map[string]string{
			"api-client.ts":       string(transport),
			"decoders.gen.js":     "export * from \"./decoders.gen.ts\";\n",
			"httpwire-headers.ts": string(headers),
			"hooks.mjs":           httpwireHooks,
			"main.ts":             keyedMain,
		})
		cmd := exec.CommandContext(t.Context(), nodeBin(t), append(slices.Clone(nodeArgs), "--import", "./hooks.mjs", "main.ts")...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("node: %v\n%s", err, out)
		}
		invalid := `{"ok":false,"failure":"invalid","status":0}`
		want := []string{
			`{"ok":true,"status":202,"data":{"id":"j1"},"headers":{}}`,
			`{"Idempotency-Key":"\"k\\\"1\""}`,
			invalid, invalid, "1",
			"true",
			`{"If-Match":"\"0123456789abcdef.7\""}`,
			invalid, "2",
		}
		if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); !slices.Equal(got, want) {
			t.Errorf("node output:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
	t.Run("the arguments", func(t *testing.T) {
		client := mustGen(t, tableRegistry(derivedTable(t)).clientFile)
		for _, s := range []string{
			"import { idempotencyKeyHeader, ifMatchHeader } from \"@cplieger/httpwire\";\n",
			"  readonly idempotencyKey: string;\n",
			"  readonly ifMatch: string;\n",
			"idempotencyKeyHeader(args.idempotencyKey)",
			"ifMatchHeader(args.ifMatch)",
		} {
			if !strings.Contains(client, s) {
				t.Errorf("the client holds no %q", s)
			}
		}
	})
	t.Run("no Keyed or IfMatch row", func(t *testing.T) {
		d := derivedTable(t, noFormatterRows)
		if client := mustGen(t, tableRegistry(d).clientFile); strings.Contains(client, "@cplieger/httpwire") {
			t.Errorf("the client imports @cplieger/httpwire with no row using it:\n%s", client)
		}
	})
}
