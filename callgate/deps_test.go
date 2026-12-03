package callgate_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestRootLinksNoWireModule keeps httpwire and httpserver out of the
// module's build, so a program that only calls an upstream never links an
// API server; the callwire module holds everything that needs them.
func TestRootLinksNoWireModule(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "./...").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	for dep := range strings.FieldsSeq(string(out)) {
		for _, banned := range []string{"github.com/cplieger/go/httpwire", "github.com/cplieger/go/httpserver"} {
			if dep == banned || strings.HasPrefix(dep, banned+"/") {
				t.Errorf("the callgate module depends on %s", dep)
			}
		}
	}
}

// TestModuleRequiresNoWireModule keeps httpwire and httpserver out of the
// module's requirements, so an app that adopts only the gate inherits
// neither version; the callwire module requires them.
func TestModuleRequiresNoWireModule(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "mod", "edit", "-json").Output()
	if err != nil {
		t.Fatalf("go mod edit -json: %v", err)
	}
	var mod struct{ Require []struct{ Path string } }
	if err := json.Unmarshal(out, &mod); err != nil {
		t.Fatalf("go mod edit -json: %v", err)
	}
	if len(mod.Require) == 0 {
		t.Fatal("go.mod lists no requirement; the check read nothing")
	}
	for _, r := range mod.Require {
		for _, banned := range []string{"github.com/cplieger/go/httpwire", "github.com/cplieger/go/httpserver"} {
			if r.Path == banned || strings.HasPrefix(r.Path, banned+"/") {
				t.Errorf("callgate's go.mod requires %s", r.Path)
			}
		}
	}
}

// TestRootNamesNoStatus keeps every HTTP status out of the gate's own
// source: which answer means which Kind is the app's classifier table, so
// the gate decides from the Answer alone.
func TestRootNamesNoStatus(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BasicLit:
				if v, err := strconv.Atoi(x.Value); x.Kind == token.INT && err == nil && v >= 100 && v <= 599 {
					t.Errorf("%s: the literal %s reads as an HTTP status", fset.Position(x.Pos()), x.Value)
				}
			case *ast.SelectorExpr:
				if pkg, ok := x.X.(*ast.Ident); ok && pkg.Name == "http" && strings.HasPrefix(x.Sel.Name, "Status") {
					t.Errorf("%s: names http.%s", fset.Position(x.Pos()), x.Sel.Name)
				}
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("no non-test source found; the walk checked nothing")
	}
}
