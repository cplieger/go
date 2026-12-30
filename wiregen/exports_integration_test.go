//go:build integration

package wiregen_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// clientExports is what a node run reads from a generated table client: the
// names it exports and the values of the table's constants.
type clientExports struct {
	ErrorCodes  map[string]errorCodeEntry `json:"ERROR_CODES"`
	WireVersion string                    `json:"WIRE_VERSION"`
	Names       []string                  `json:"Names"`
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
  ERROR_CODES: c.ERROR_CODES, WIRE_VERSION: c.WIRE_VERSION,
}));
`

// tableExports generates d into a fresh directory, runs the client under
// node and answers its exports and its source.
func tableExports(t *testing.T, d *httpwire.Table) (clientExports, string) {
	t.Helper()
	dir, out := recordedClient(t, tableRegistry(t, d), exportsMain)
	var got clientExports
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("node output %q: %v", out, err)
	}
	client, err := os.ReadFile(filepath.Join(dir, "client.gen.ts"))
	if err != nil {
		t.Fatal(err)
	}
	return got, string(client)
}

func TestErrorCodesExport(t *testing.T) {
	d := derivedTable(t)
	got, client := tableExports(t, d)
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
	got, _ := tableExports(t, derivedTable(t))
	if got.WireVersion != "1.0" {
		t.Errorf("WIRE_VERSION = %q, want 1.0, the table's", got.WireVersion)
	}
}
