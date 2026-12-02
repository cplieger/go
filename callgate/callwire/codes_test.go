package callwire_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/callgate/callwire"
	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// notOnWire are the codes callgate writes that CodeSpecs leaves out: the
// server's own store_unavailable, and write_unreserved and write_unclassified,
// faults in the app's code that no client is answered.
var notOnWire = []string{"store_unavailable", "write_unclassified", "write_unreserved"}

func TestCodeSpecs(t *testing.T) {
	specs := callwire.CodeSpecs()
	want := map[httpserver.ErrorCode]int{
		"upstream_held":                http.StatusServiceUnavailable,
		"upstream_cooling":             http.StatusServiceUnavailable,
		"upstream_credential_wait":     http.StatusServiceUnavailable,
		"upstream_credential_disabled": http.StatusServiceUnavailable,
		"upstream_reserve":             http.StatusTooManyRequests,
		"upstream_paced":               http.StatusTooManyRequests,
		"write_cap_reached":            http.StatusTooManyRequests,
		"cooldown_active":              http.StatusTooManyRequests,
	}
	if len(specs) != len(want) {
		t.Errorf("CodeSpecs holds %d codes, want %d: %v", len(specs), len(want), specs)
	}
	for code, status := range want {
		s, ok := specs[code]
		if !ok {
			t.Errorf("CodeSpecs lacks %s", code)
			continue
		}
		if s.Status != status || !s.NoEffect || s.Remediation == "" {
			t.Errorf("%s = %+v, want status %d, NoEffect and a remediation", code, s, status)
		}
	}
	specs["upstream_held"] = httpserver.CodeSpec{Status: 1}
	if again := callwire.CodeSpecs(); again["upstream_held"].Status != http.StatusServiceUnavailable {
		t.Error("CodeSpecs returned its own map, not a copy")
	}
}

func TestCodeSpecsAddOwned(t *testing.T) {
	c := httpwire.NewCatalog()
	if err := c.AddOwned(callwire.CodeSpecs()); err != nil {
		t.Errorf("AddOwned(CodeSpecs()) onto a new catalog: %v", err)
	}
	if err := c.AddOwned(callwire.CodeSpecs()); err != nil {
		t.Errorf("a second AddOwned(CodeSpecs()): %v", err)
	}
}

// TestCodeSpecsMatchGateWriters reads callgate's own source, which cannot
// name an httpserver.ErrorCode for httpservertest.CheckCodeSpecs to find:
// every refusal is built from a declared errcode.Code constant, every constant is
// written somewhere, and CodeSpecs holds each one but notOnWire.
func TestCodeSpecsMatchGateWriters(t *testing.T) {
	declared, used, stray := scanGate(t)
	for _, s := range stray {
		t.Errorf("%s builds a refusal from no declared Code constant", s)
	}
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		if !used[name] {
			t.Errorf("callgate declares %s, which no refusal writes", name)
		}
	}
	values := slices.Sorted(maps.Values(declared))
	var wire []string
	for code := range callwire.CodeSpecs() {
		wire = append(wire, string(code))
	}
	wire = slices.Sorted(slices.Values(append(wire, notOnWire...)))
	if !slices.Equal(values, wire) {
		t.Errorf("callgate's codes %v, want CodeSpecs and %v: %v", values, notOnWire, wire)
	}
}

// scanGate parses callgate's non-test files and answers its errcode.Code constants by
// name, which of them an expression outside their declaration names, and the
// position of each refusal built from anything else.
func scanGate(t *testing.T) (declared map[string]string, used map[string]bool, stray []string) {
	t.Helper()
	names, err := filepath.Glob(filepath.Join("..", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	declared, used = map[string]string{}, map[string]bool{}
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
		collectCodes(t, f, declared)
	}
	if len(declared) == 0 {
		t.Fatal("found no Code constants in callgate")
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.GenDecl:
				return n.Tok != token.CONST
			case *ast.Ident:
				if _, ok := declared[n.Name]; ok {
					used[n.Name] = true
				}
			case *ast.FuncDecl:
				stray = append(stray, refusalCodes(fset, n, declared)...)
			}
			return true
		})
	}
	return declared, used, stray
}

// refusalCodes answers the position of each code fn gives a RefusedError
// literal or a refuse call that is neither a declared Code constant nor one
// of fn's own Code parameters, whose callers the scan checks in turn.
func refusalCodes(fset *token.FileSet, fn *ast.FuncDecl, declared map[string]string) []string {
	params := map[string]bool{}
	for _, field := range fn.Type.Params.List {
		if isErrcode(field.Type) {
			for _, name := range field.Names {
				params[name.Name] = true
			}
		}
	}
	var stray []string
	check := func(code ast.Expr) {
		if id, ok := code.(*ast.Ident); !ok || (declared[id.Name] == "" && !params[id.Name]) {
			stray = append(stray, fset.Position(code.Pos()).String())
		}
	}
	ast.Inspect(fn, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.SelectorExpr); ok && id.Sel.Name == "refuse" && len(n.Args) > 0 {
				check(n.Args[0])
			}
		case *ast.CompositeLit:
			if id, ok := n.Type.(*ast.Ident); ok && id.Name == "RefusedError" {
				for _, el := range n.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Code" {
							check(kv.Value)
						}
					}
				}
			}
		}
		return true
	})
	return stray
}

func isCodeSpec(s *ast.ValueSpec) bool {
	return isErrcode(s.Type)
}

// isErrcode reports whether e is the type errcode.Code.
func isErrcode(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Code" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "errcode"
}

// collectCodes adds f's errcode.Code constants and their values to declared.
func collectCodes(t *testing.T, f *ast.File, declared map[string]string) {
	t.Helper()
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			s, ok := spec.(*ast.ValueSpec)
			if !ok || !isCodeSpec(s) {
				continue
			}
			for i, name := range s.Names {
				lit, ok := s.Values[i].(*ast.BasicLit)
				if !ok {
					t.Fatalf("callgate's %s is not a string literal", name.Name)
				}
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				declared[name.Name] = v
			}
		}
	}
}
