package wiregen_test

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
)

// withGuardHeaders declares two headers only the guard reads: Acting-As,
// which a key must send on jobs.start and a session may, and Fixture-Self,
// a session's own on a Session row.
func withGuardHeaders(tbl *httpwire.Table) {
	withRowsNamed("notes.audit")(tbl)
	tbl.GuardHeaders = []httpwire.GuardHeader{
		{
			Name: "acting-as", Description: "The agent that acts.", Pattern: `^[a-z]{2,8}$`, MaxLength: 8,
			Uses: []httpwire.GuardHeaderUse{
				{Rows: []string{"jobs.start"}, Kind: httpwire.ShapeKey, Required: true},
				{Rows: []string{"jobs.start"}, Kind: httpwire.ShapeSession},
			},
		},
		{
			Name: "Fixture-Self", Description: "Acts as the caller itself.", Values: []string{"1"}, MaxLength: 1,
			Uses: []httpwire.GuardHeaderUse{
				{Rows: []string{"notes.audit"}, Kind: httpwire.ShapeSession, Required: true},
				{Rows: []string{"jobs.start"}, Kind: httpwire.ShapeKey},
			},
		},
	}
}

// headerParams is the header parameters doc states on a method of path, by
// name.
func headerParams(t *testing.T, doc map[string]any, path, method string) map[string]map[string]any {
	t.Helper()
	op, ok := doc["paths"].(map[string]any)[path].(map[string]any)[method].(map[string]any)
	if !ok {
		t.Fatalf("the document has no %s %s", method, path)
	}
	out := map[string]map[string]any{}
	for _, p := range op["parameters"].([]any) {
		if p := p.(map[string]any); p["in"] == "header" {
			out[p["name"].(string)] = p
		}
	}
	return out
}

func TestTheDocumentStatesTheGuardsHeaders(t *testing.T) {
	doc := tableDoc(t, derivedTable(t, withGuardHeaders))
	start, audit := headerParams(t, doc, "/api/jobs", "post"), headerParams(t, doc, "/api/notes/{id}/audit", "get")
	acting := map[string]any{
		"name": "Acting-As", "in": "header", "required": false, "description": "The agent that acts.",
		"schema":            map[string]any{"type": "string", "pattern": `^[a-z]{2,8}$`, "maxLength": 8.0},
		"x-principal-kinds": map[string]any{"key": map[string]any{"required": true}, "session": map[string]any{"required": false}},
	}
	if got := start["Acting-As"]; !reflect.DeepEqual(got, acting) {
		t.Errorf("jobs.start states %v, want %v", got, acting)
	}
	if got, want := start["Fixture-Self"]["x-principal-kinds"], (map[string]any{"key": map[string]any{"required": false}}); !reflect.DeepEqual(got, want) {
		t.Errorf("a key's own header states the kinds %v, want %v", got, want)
	}
	self := map[string]any{
		"name": "Fixture-Self", "in": "header", "required": true, "description": "Acts as the caller itself.",
		"schema": map[string]any{"type": "string", "pattern": httpwire.PatternHeader, "maxLength": 1.0, "enum": []any{"1"}},
	}
	if got := audit["Fixture-Self"]; !reflect.DeepEqual(got, self) {
		t.Errorf("notes.audit, which only a session calls, states %v, want %v", got, self)
	}
	if _, there := audit["Acting-As"]; there {
		t.Error("notes.audit states a header the guard does not read there")
	}
}

func TestTheReferenceSaysWhoSendsAGuardHeader(t *testing.T) {
	r := tableRegistry(t, derivedTable(t, withGuardHeaders))
	dir := t.TempDir()
	if err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(dir, "openapi.json")), refFiles(dir)); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(filepath.Join(dir, "api-reference.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"required from a key, optional from a session", "optional from a key, ignored from a session", "The agent that acts."} {
		if !strings.Contains(string(page), want) {
			t.Errorf("the reference does not say %q", want)
		}
	}
}

// A guard header's argument may not share its name with another, as a
// row's Headers field may not.
func TestAGuardHeaderArgumentHasItsOwnName(t *testing.T) {
	d := derivedTable(t, withGuardHeaders, func(tbl *httpwire.Table) { tbl.GuardHeaders[1].Name = "Id" })
	r := tableRegistry(t, d)
	err := r.Generate(t.Context(), append(slices.Clone(r.opts), wiregen.WithTSDir(t.TempDir()))...)
	if err == nil || !strings.Contains(err.Error(), "argument id from both Params and Headers") {
		t.Errorf("Generate = %v, want the two arguments named id", err)
	}
}

// A guard header may have the pattern httpwire holds a time.Time to. Its
// value stays the guard's to read, so the client neither checks an instant
// nor imports the check, which a registry with no time.Time does not write.
func TestAGuardHeaderWithTheInstantPatternIsText(t *testing.T) {
	d := derivedTable(t, withGuardHeaders, func(tbl *httpwire.Table) {
		tbl.GuardHeaders[1].Pattern, tbl.GuardHeaders[1].Values, tbl.GuardHeaders[1].MaxLength = httpwire.PatternInstant, nil, httpwire.MaxInstantBytes
	})
	dir := t.TempDir()
	r := tableRegistry(t, d)
	if err := r.Generate(t.Context(), append(slices.Clone(r.opts), wiregen.WithTSDir(dir))...); err != nil {
		t.Fatal(err)
	}
	client, err := os.ReadFile(filepath.Join(dir, "client.gen.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(client), "checkInstant") {
		t.Error("the client checks a guard header as an instant")
	}
}
