//go:build integration

package wiregen_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sse/v3/feedwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/clash"
)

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

// errorCodeEntry is an ERROR_CODES entry, the shape @cplieger/httpwire's
// ErrorCodeSpec requires.
type errorCodeEntry struct {
	Remediation string `json:"remediation"`
	Status      int    `json:"status"`
	NoEffect    bool   `json:"noEffect"`
	PreLookup   bool   `json:"preLookup"`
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
	docPath := filepath.Join(t.TempDir(), "openapi.json")
	dir, out := recordedClient(t, tableRegistry(t, d), exportsMain, wiregen.WithOpenAPIFiles(docPath))
	var got clientExports
	if err := json.Unmarshal([]byte(out), &got); err != nil {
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
	t.Run("a type named KINDS refused", func(t *testing.T) {
		r := tableRegistry(t, derivedTable(t))
		r.Types = append(r.Types, wiregen.TypeRef[clash.KINDS]())
		requireGenerateError(t, r, "the client module and type "+clashPkg+".KINDS both emit the TS identifier KINDS")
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
			want[string(code)] = errorCodeEntry{Status: spec.Status, Remediation: spec.Remediation, NoEffect: spec.NoEffect, PreLookup: d.Catalog.PreLookup(code)}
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
}

func TestFeedVersionConstant(t *testing.T) {
	got, _, _ := tableExports(t, derivedTable(t))
	if !slices.Contains(got.Names, "FEED_VERSION") || got.FeedVersion != feedwire.Version {
		t.Errorf("FEED_VERSION = %d (exported: %v), want feedwire.Version %d", got.FeedVersion, slices.Contains(got.Names, "FEED_VERSION"), feedwire.Version)
	}
	t.Run("a Feed row of another name", func(t *testing.T) {
		got, _, _ := tableExports(t, derivedTable(t, renameRow("events.stream", "changes.watch")))
		if !slices.Contains(got.Names, "FEED_VERSION") || got.FeedVersion != feedwire.Version {
			t.Errorf("FEED_VERSION = %d (exported: %v), want feedwire.Version %d", got.FeedVersion, slices.Contains(got.Names, "FEED_VERSION"), feedwire.Version)
		}
	})
	t.Run("an unmarked events.stream", func(t *testing.T) {
		got, _, _ := tableExports(t, derivedTable(t, unmarkFeed))
		if slices.Contains(got.Names, "FEED_VERSION") {
			t.Errorf("a table with no Feed row exports FEED_VERSION %d", got.FeedVersion)
		}
		if !slices.Contains(got.Names, "WIRE_VERSION") {
			t.Error("a table with no Feed row exports no WIRE_VERSION")
		}
	})
}

// CHANGES lists the client's read rows by operationId, whatever order the
// table declares them in.
func TestChangesSorted(t *testing.T) {
	forward := mustGen(t, tableRegistry(t, derivedTable(t, withRowsNamed("notes.list"), withSecondSource)).clientFile)
	reversed := mustGen(t, tableRegistry(t, derivedTable(t, withRowsNamed("notes.list"), withSecondSource, func(tbl *httpwire.Table) {
		slices.Reverse(tbl.Endpoints)
	})).clientFile)
	if forward != reversed {
		t.Errorf("reversing the table's rows changed the client:\n%s\nreversed:\n%s", changesBlock(forward), changesBlock(reversed))
	}
	if got, want := changesBlock(forward), "  \"notes.list\": [\"notes\"],\n  \"notes.read\": [\"notes\", \"jobs\"],\n"; got != want {
		t.Errorf("CHANGES =\n%s\nwant\n%s", got, want)
	}
}

// changesBlock is the entries of client's CHANGES record.
func changesBlock(client string) string {
	_, rest, ok := strings.Cut(client, "export const CHANGES = {\n")
	if !ok {
		return ""
	}
	block, _, _ := strings.Cut(rest, "} as const;")
	return block
}
