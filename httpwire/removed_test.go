package httpwire_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// A Keyed row is JSON only and keeps no answer past its bound, so nothing
// of a Raw capture, a spooled body or an answer kept without its body is
// left to call.
func TestKeyedRawAndOversizeAreGone(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			for _, name := range declaredNames(d) {
				if slices.Contains([]string{"KeepWritten", "WithSpoolDir", "OutcomeOversize"}, name) {
					t.Errorf("%s: %s is still declared", path, name)
				}
			}
		}
	}
	for _, field := range []string{"Oversize", "BodySum"} {
		if _, ok := reflect.TypeFor[httpwire.KeptAnswer]().FieldByName(field); ok {
			t.Errorf("KeptAnswer still has %s", field)
		}
	}
	if slices.Contains(httpwire.CatalogCodes(httpwire.NewCatalog()), "idempotency_answer_too_large") {
		t.Error("the catalog still holds idempotency_answer_too_large")
	}
}

func declaredNames(d ast.Decl) []string {
	var names []string
	switch d := d.(type) {
	case *ast.FuncDecl:
		names = append(names, d.Name.Name)
	case *ast.GenDecl:
		for _, s := range d.Specs {
			if v, ok := s.(*ast.ValueSpec); ok {
				for _, n := range v.Names {
					names = append(names, n.Name)
				}
			}
		}
	}
	return names
}

// A Raw or Redirect row binds only through BindProducer, whose error
// return reports a failure after the answer started.
func TestBindRawIsGone(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if slices.Contains(declaredNames(d), "BindRaw") {
				t.Errorf("%s: BindRaw is still declared", path)
			}
		}
	}
}

// Mount and Cacheable are not part of this API; a later tag replaces
// mounts with wrapping bindings and adds Cacheable back on Public rows.
func TestMountAndCacheableAreGone(t *testing.T) {
	if _, ok := reflect.TypeFor[httpwire.Table]().FieldByName("Mounts"); ok {
		t.Error("Table still has Mounts")
	}
	if _, ok := reflect.TypeFor[httpwire.Endpoint]().FieldByName("Cacheable"); ok {
		t.Error("Endpoint still has Cacheable")
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok {
				for _, s := range g.Specs {
					if ts, ok := s.(*ast.TypeSpec); ok && ts.Name.Name == "Mount" {
						t.Errorf("%s: type Mount is still declared", path)
					}
				}
			}
		}
	}
}
