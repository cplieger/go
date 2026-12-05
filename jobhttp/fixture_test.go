package jobhttp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/jobhttp"
	"github.com/cplieger/go/jobhttp/internal/wirefixture"
	"github.com/cplieger/go/wiregen/v3"
)

var update = flag.Bool("update", false, "rewrite testdata/openapi.gen.json")

func TestWireFixture(t *testing.T) {
	table, err := wirefixture.Table()
	if err != nil {
		t.Fatal(err)
	}
	d, err := httpwire.Derive(table, wirefixture.GuardCodes)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	doc := filepath.Join(dir, "openapi.gen.json")
	reg := wiregen.Registry{
		Table: d,
		Enums: []wiregen.EnumRef{
			wiregen.StringEnum[jobhttp.Trigger](), wiregen.StringEnum[jobhttp.JobState](),
			wiregen.StringEnum[jobhttp.Result](), wiregen.StringEnum[jobhttp.LineState](),
		},
		Types: []wiregen.Type{
			wiregen.TypeRef[jobhttp.Ended](), wiregen.TypeRef[jobhttp.Reason](), wiregen.TypeRef[jobhttp.Step](),
			wiregen.TypeRef[jobhttp.Line](), wiregen.TypeRef[jobhttp.LineCounts](), wiregen.TypeRef[jobhttp.PhaseAt](),
		},
		OpenAPI: wiregen.OpenAPIInfo{Title: "jobhttp fixture", Version: "1", SecuritySchemes: map[string]wiregen.SecurityScheme{
			"session": {Type: "apiKey", In: "cookie", Name: "session"},
			"key":     {Type: "http", Scheme: "bearer"},
		}},
	}
	if err := reg.Generate(context.Background(), wiregen.WithTSDir(dir), wiregen.WithOpenAPIFiles(doc)); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	got, err := os.ReadFile(doc)
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile("testdata/openapi.gen.json", got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile("testdata/openapi.gen.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("testdata/openapi.gen.json is not what wiregen writes for the fixture table; run go test -run TestWireFixture -update")
	}
}

// TestWireEnumsAreClosed checks the document publishes the scheduler's closed
// sets as enums and refers to them from every member that carries one.
func TestWireEnumsAreClosed(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Enum       []string `json:"enum"`
				Properties map[string]struct {
					Ref string `json:"$ref"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(fixtureDoc(t), &doc); err != nil {
		t.Fatal(err)
	}
	s := doc.Components.Schemas
	for name, want := range map[string][]string{
		"Trigger":   {"schedule", "api", "admin"},
		"JobState":  {"queued", "running", "ended"},
		"Result":    {"ok", "partial", "failed", "cancelled", "skipped", "interrupted"},
		"LineState": {"queued", "running", "done", "skipped", "review"},
	} {
		if got := s[name].Enum; !slices.Equal(got, want) {
			t.Errorf("components.schemas.%s.enum = %q, want %q", name, got, want)
		}
	}
	for _, m := range []struct{ schema, member, enum string }{
		{"Job", "trigger", "Trigger"},
		{"Job", "state", "JobState"},
		{"Job", "result", "Result"},
		{"Detail", "trigger", "Trigger"},
		{"Detail", "state", "JobState"},
		{"Detail", "result", "Result"},
		{"Ended", "trigger", "Trigger"},
		{"Ended", "state", "JobState"},
		{"Ended", "result", "Result"},
		{"Line", "state", "LineState"},
	} {
		if got, want := s[m.schema].Properties[m.member].Ref, "#/components/schemas/"+m.enum; got != want {
			t.Errorf("%s.%s refers to %q, want %q", m.schema, m.member, got, want)
		}
	}
}
