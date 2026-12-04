package jobhttp_test

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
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
