package wiregen_test

import (
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/reached"
)

const reachedPkg = "github.com/cplieger/go/wiregen/v3/testdata/reached"

// reachedRow adds a public JSON read answering response, a type no test
// lists in Types.
func reachedRow(response reflect.Type) func(*httpwire.Table) {
	return func(tbl *httpwire.Table) {
		tbl.Endpoints = append(tbl.Endpoints, httpwire.Endpoint{
			Name: "reports.read", Method: http.MethodGet, Path: "/reports", Summary: "Read a report", Description: "Reads the report.",
			Response: response, Access: httpwire.Access{Class: httpwire.Public},
		})
	}
}

// TestReachedTypesRegistered: every struct or named map a row or a listed
// type reaches through its fields, at any depth, is generated as if listed;
// two reached types of one name are refused naming both Go import paths.
func TestReachedTypesRegistered(t *testing.T) {
	t.Run("a row's nested types are generated in both outputs", func(t *testing.T) {
		dir := t.TempDir()
		r := tableRegistry(t, derivedTable(t, reachedRow(reflect.TypeFor[reached.Report]())))
		doc := filepath.Join(dir, "openapi.json")
		if err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(doc), refFiles(dir), wiregen.WithTSDir(filepath.Join(dir, "wire"))); err != nil {
			t.Fatalf("Generate: %v", err)
		}
		ts, err := os.ReadFile(filepath.Join(dir, "wire", "types.gen.ts"))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"export interface Report {", "export interface Summary {", "export interface Totals {", "export type Peers = { [key: string]: Totals };"} {
			if !strings.Contains(string(ts), want) {
				t.Errorf("types.gen.ts lacks %q", want)
			}
		}
		raw, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		schemas := obj(obj(decodeDoc(t, string(raw))["components"])["schemas"])
		for _, name := range []string{"Report", "Summary", "Totals", "Peers"} {
			if schemas[name] == nil {
				t.Errorf("components.schemas lacks %s", name)
			}
		}
	})
	t.Run("a types-only registry's root reaches its nested types", func(t *testing.T) {
		r := newTestRegistry()
		r.Types = []wiregen.Type{wiregen.TypeRef[reached.Report]()}
		out := mustGen(t, r.typesFile)
		for _, want := range []string{"export interface Summary {", "export interface Totals {", "export type Peers = { [key: string]: Totals };"} {
			if !strings.Contains(out, want) {
				t.Errorf("types file lacks %q:\n%s", want, out)
			}
		}
	})
	t.Run("a listed and reached type is generated once", func(t *testing.T) {
		r := newTestRegistry()
		r.Types = []wiregen.Type{wiregen.TypeRef[reached.Report](), wiregen.TypeRef[reached.Totals]()}
		if out := mustGen(t, r.typesFile); strings.Count(out, "export interface Totals {") != 1 {
			t.Errorf("Totals is not declared exactly once:\n%s", out)
		}
		if out := mustGen(t, r.decodersFile); strings.Count(out, "export const decodeTotals") != 1 {
			t.Errorf("decodeTotals is not declared exactly once:\n%s", out)
		}
	})
	t.Run("two reached types of one name are refused naming both paths", func(t *testing.T) {
		r := tableRegistry(t, derivedTable(t, reachedRow(reflect.TypeFor[reached.Clashing]())))
		dir := t.TempDir()
		err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(dir, "openapi.json")), refFiles(dir))
		if err == nil {
			t.Fatal("Generate accepted two reached types named Thing")
		}
		for _, want := range []string{reachedPkg + ".Thing", reachedPkg + "/other.Thing"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("Generate error = %v, want it to name %s", err, want)
			}
		}
	})
}
