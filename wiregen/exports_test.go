package wiregen_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sse/v2/feedwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
	"github.com/cplieger/go/wiregen/v3/testdata/wireversion/base"
	"github.com/cplieger/go/wiregen/v3/testdata/wireversion/bounded"
	"github.com/cplieger/go/wiregen/v3/testdata/wireversion/commented"
	"github.com/cplieger/go/wiregen/v3/testdata/wireversion/optional"
	"github.com/cplieger/go/wiregen/v3/testdata/wireversion/retyped"
)

// The expected values here come from the fixture table, its catalog's
// Lookup, httpwire.WireVersion and feedwire.Version, never from wiregen's
// output.

// clientExports is what a node run reads from a generated table client: the
// names it exports and the values of the table's constants.
type clientExports struct {
	Kinds         map[string]string         `json:"KINDS"`
	Changes       map[string][]string       `json:"CHANGES"`
	ErrorCodes    map[string]errorCodeEntry `json:"ERROR_CODES"`
	WireVersion   string                    `json:"WIRE_VERSION"`
	LoggedSources []string                  `json:"LOGGED_SOURCES"`
	Names         []string                  `json:"Names"`
	FeedVersion   int                       `json:"FEED_VERSION"`
}

type errorCodeEntry struct {
	Remediation string `json:"remediation"`
	Status      int    `json:"status"`
}

const exportsMain = `import * as c from "./client.gen.ts";
console.log(JSON.stringify({
  Names: Object.keys(c).sort(),
  KINDS: c.KINDS, LOGGED_SOURCES: c.LOGGED_SOURCES, CHANGES: c.CHANGES,
  ERROR_CODES: c.ERROR_CODES, WIRE_VERSION: c.WIRE_VERSION, FEED_VERSION: c.FEED_VERSION,
}));
`

// tableExports generates d into a fresh directory, runs the client under
// node and answers its exports, the document bytes the run wrote and the
// client's source.
func tableExports(t *testing.T, d *httpwire.Table) (clientExports, []byte, string) {
	t.Helper()
	headers, err := os.ReadFile(filepath.Join("..", "httpwire", "web", "src", "headers.ts"))
	if err != nil {
		t.Fatal(err)
	}
	transport, err := os.ReadFile("testdata/client/api-client.ts")
	if err != nil {
		t.Fatal(err)
	}
	docPath := filepath.Join(t.TempDir(), "openapi.json")
	r := tableRegistry(t, d)
	r.opts = append(slices.Clone(r.opts), wiregen.WithTransportImport("./api-client.ts"), wiregen.WithOpenAPIFiles(docPath))
	dir := nodeModules(t, t.Context(), r, map[string]string{
		"api-client.ts":       string(transport),
		"decoders.gen.js":     "export * from \"./decoders.gen.ts\";\n",
		"httpwire-headers.ts": string(headers),
		"hooks.mjs":           httpwireHooks,
		"main.ts":             exportsMain,
	})
	cmd := exec.CommandContext(t.Context(), nodeBin(t), append(slices.Clone(nodeArgs), "--import", "./hooks.mjs", "main.ts")...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var got clientExports
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("node output %q: %v", out, err)
	}
	doc, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatal(err)
	}
	client, err := os.ReadFile(filepath.Join(dir, "client.gen.ts"))
	if err != nil {
		t.Fatal(err)
	}
	return got, doc, string(client)
}

// withSecondSource adds an unlogged source with its own kind, which
// notes.read serves beside notes.
func withSecondSource(tbl *httpwire.Table) {
	tbl.Sources = append(tbl.Sources, httpwire.FeedSource{Name: "cache"})
	tbl.Kinds = append(tbl.Kinds, httpwire.FeedKind{Name: "jobs", Source: "cache"})
	for i := range tbl.Endpoints {
		if tbl.Endpoints[i].Name == "notes.read" {
			tbl.Endpoints[i].Changes = []string{"notes", "jobs"}
		}
	}
}

func dropRow(name string) func(*httpwire.Table) {
	return func(tbl *httpwire.Table) {
		tbl.Endpoints = slices.DeleteFunc(tbl.Endpoints, func(e httpwire.Endpoint) bool { return e.Name == name })
	}
}

func TestKindsSourcesChanges(t *testing.T) {
	d := derivedTable(t, withSecondSource)
	got, _, _ := tableExports(t, d)
	wantKinds := map[string]string{}
	for _, k := range d.Kinds {
		wantKinds[k.Name] = k.Source
	}
	var wantLogged []string
	for _, s := range d.Sources {
		if s.Log {
			wantLogged = append(wantLogged, s.Name)
		}
	}
	wantChanges := map[string][]string{}
	for _, ep := range tableRows(d) {
		if len(ep.Changes) > 0 {
			wantChanges[ep.Name] = ep.Changes
		}
	}
	if !maps.Equal(got.Kinds, wantKinds) {
		t.Errorf("KINDS = %v, want %v", got.Kinds, wantKinds)
	}
	if !slices.Equal(got.LoggedSources, wantLogged) {
		t.Errorf("LOGGED_SOURCES = %v, want %v", got.LoggedSources, wantLogged)
	}
	if !maps.EqualFunc(got.Changes, wantChanges, slices.Equal) {
		t.Errorf("CHANGES = %v, want %v", got.Changes, wantChanges)
	}
	t.Run("a registry with no table", func(t *testing.T) {
		client := mustGen(t, newEndpointRegistry(get("readNote", "/api/notes")).clientFile)
		for _, name := range []string{"KINDS", "LOGGED_SOURCES", "CHANGES", "ERROR_CODES", "FEED_VERSION"} {
			if strings.Contains(client, "export const "+name+" ") {
				t.Errorf("a hand-filled registry's client exports %s", name)
			}
		}
	})
	t.Run("a type named KINDS refused", func(t *testing.T) {
		r := tableRegistry(t, derivedTable(t))
		r.TSNameOverride = map[string]string{"Note": "KINDS"}
		requireGenerateError(t, r, "the client module and type github.com/cplieger/go/wiregen/v3/testdata/table.Note both emit the TS identifier KINDS")
	})
}

func TestErrorCodesExport(t *testing.T) {
	d := derivedTable(t)
	got, _, client := tableExports(t, d)
	want := map[string]errorCodeEntry{}
	for _, ep := range tableRows(d) {
		for _, code := range ep.Errors {
			spec, ok := d.Catalog.Lookup(code)
			if !ok {
				t.Fatalf("the catalog has no %s", code)
			}
			want[string(code)] = errorCodeEntry{Status: spec.Status, Remediation: spec.Remediation}
		}
	}
	if !maps.Equal(got.ErrorCodes, want) {
		t.Errorf("ERROR_CODES = %v\nwant %v", got.ErrorCodes, want)
	}
	if e := got.ErrorCodes["unsupported_media_type"]; e.Status != http.StatusUnsupportedMediaType {
		t.Errorf("ERROR_CODES[unsupported_media_type] = %+v, want status 415", e)
	}
	_, block, _ := strings.Cut(client, "export const ERROR_CODES = {\n")
	block, _, _ = strings.Cut(block, "} as const;")
	for code := range want {
		if n := strings.Count(block, `"`+code+`":`); n != 1 {
			t.Errorf("ERROR_CODES writes %s %d times, want once", code, n)
		}
	}
}

func TestWireVersionConstant(t *testing.T) {
	got, doc, _ := tableExports(t, derivedTable(t))
	want := httpwire.WireVersion(doc)
	if want == "" || got.WireVersion != want {
		t.Errorf("WIRE_VERSION = %q, want httpwire.WireVersion of the written document, %q", got.WireVersion, want)
	}
	if v := wiregen.WireVersion(doc); v != want {
		t.Errorf("wiregen.WireVersion = %q, want %q", v, want)
	}
}

// docTable is a one-row table answering resp, its row's code carrying
// remediation.
func docTable(t *testing.T, resp reflect.Type, remediation string, edit func(*httpwire.Endpoint)) *httpwire.Table {
	t.Helper()
	c := httpwire.NewCatalog()
	if err := c.Add("doc_missing", httpserver.CodeSpec{Status: http.StatusNotFound, Remediation: remediation}); err != nil {
		t.Fatal(err)
	}
	row := httpwire.Endpoint{
		Name: "docs.read", Method: http.MethodGet, Path: "/docs", Summary: "Read the doc", Description: "Reads the doc.",
		Response: resp, Access: httpwire.Access{Class: httpwire.Public}, Codes: []httpserver.ErrorCode{"doc_missing"},
	}
	if edit != nil {
		edit(&row)
	}
	d, err := httpwire.Derive(&httpwire.Table{Catalog: c, Prefix: "/api", Endpoints: []httpwire.Endpoint{row}}, table.GuardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	return d
}

var wireVersionConst = regexp.MustCompile(`export const WIRE_VERSION = "([0-9a-f]{16})";`)

// clientWireVersion is the WIRE_VERSION r's client holds.
func clientWireVersion(t *testing.T, r *testRegistry) string {
	t.Helper()
	m := wireVersionConst.FindStringSubmatch(mustGen(t, r.clientFile))
	if m == nil {
		t.Fatal("the client holds no WIRE_VERSION of 16 lowercase hex")
	}
	return m[1]
}

// TestWireVersionNormalForm: the version moves with what a client reads off
// the wire, a field's type, bound or presence, and stays when only text a
// person reads changes, even in a type whose fields are named after the
// keywords the normal form drops.
func TestWireVersionNormalForm(t *testing.T) {
	const remediation = "Create the doc first."
	baseVersion := clientWireVersion(t, tableRegistry(t, docTable(t, reflect.TypeFor[base.Doc](), remediation, nil)))
	for _, c := range []struct {
		reg   func(t *testing.T) *testRegistry
		name  string
		moves bool
	}{
		{name: "a field changes type", moves: true, reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[retyped.Doc](), remediation, nil))
		}},
		{name: "a field gains a bound", moves: true, reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[bounded.Doc](), remediation, nil))
		}},
		{name: "a field becomes optional", moves: true, reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[optional.Doc](), remediation, nil))
		}},
		{name: "only doc comments change", reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[commented.Doc](), remediation, nil))
		}},
		{name: "the row's Summary changes", reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[base.Doc](), remediation, func(e *httpwire.Endpoint) { e.Summary = "Fetch the doc" }))
		}},
		{name: "the row's Description changes", reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[base.Doc](), remediation, func(e *httpwire.Endpoint) { e.Description = "Answers the doc." }))
		}},
		{name: "a remediation line changes", reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[base.Doc](), "Write the doc, then read it.", nil))
		}},
		{name: "OpenAPI.Version changes", reg: func(t *testing.T) *testRegistry {
			r := tableRegistry(t, docTable(t, reflect.TypeFor[base.Doc](), remediation, nil))
			r.OpenAPI.Version = "2.0.0"
			return r
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := clientWireVersion(t, c.reg(t))
			if moved := v != baseVersion; moved != c.moves {
				t.Errorf("version %s against %s: moved = %v, want %v", v, baseVersion, moved, c.moves)
			}
		})
	}
}

func TestFeedExtension(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, ep := range tableRows(d) {
		t.Run(ep.Name, func(t *testing.T) {
			feed, has := operationOf(doc, &ep)["x-feed"]
			switch {
			case ep.Name == "events.stream" && jsonOf(t, feed) != jsonOf(t, map[string]any{"version": feedwire.Version}):
				t.Errorf("x-feed = %v, want {version: %d}", feed, feedwire.Version)
			case ep.Name != "events.stream" && has:
				t.Errorf("a row other than events.stream has x-feed %v", feed)
			}
		})
	}
	t.Run("the version moves with x-feed alone", func(t *testing.T) {
		raw := mustGen(t, tableRegistry(t, d).openapiFile)
		m := decodeDoc(t, raw)
		feed := obj(operationOf(m, rowNamed(t, d, "events.stream"))["x-feed"])
		if feed == nil {
			t.Fatal("events.stream has no x-feed")
		}
		feed["version"] = feedwire.Version + 1
		rewritten, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if httpwire.WireVersion(rewritten) == wiregen.WireVersion([]byte(raw)) {
			t.Error("rewriting x-feed.version alone left the wire version unchanged")
		}
	})
	t.Run("no events.stream row", func(t *testing.T) {
		if raw := mustGen(t, tableRegistry(t, derivedTable(t, dropRow("events.stream"))).openapiFile); strings.Contains(raw, "x-feed") {
			t.Error("a table with no events.stream row writes x-feed")
		}
	})
	t.Run("no feed sources", func(t *testing.T) {
		d := derivedTable(t, func(tbl *httpwire.Table) {
			tbl.Sources, tbl.Kinds = nil, nil
			for i := range tbl.Endpoints {
				tbl.Endpoints[i].Changes = nil
			}
		})
		if raw := mustGen(t, tableRegistry(t, d).openapiFile); strings.Contains(raw, "x-feed") {
			t.Error("a table with no feed sources writes x-feed")
		}
	})
}

func TestFeedVersionConstant(t *testing.T) {
	got, _, _ := tableExports(t, derivedTable(t))
	if !slices.Contains(got.Names, "FEED_VERSION") || got.FeedVersion != feedwire.Version {
		t.Errorf("FEED_VERSION = %d (exported: %v), want feedwire.Version %d", got.FeedVersion, slices.Contains(got.Names, "FEED_VERSION"), feedwire.Version)
	}
	t.Run("no events.stream row", func(t *testing.T) {
		got, _, _ := tableExports(t, derivedTable(t, dropRow("events.stream")))
		if slices.Contains(got.Names, "FEED_VERSION") {
			t.Errorf("a table with no events.stream row exports FEED_VERSION %d", got.FeedVersion)
		}
		if !slices.Contains(got.Names, "WIRE_VERSION") {
			t.Error("a table with no events.stream row exports no WIRE_VERSION")
		}
	})
}
