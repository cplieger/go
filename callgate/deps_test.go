package callgate_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestRootLinksNoWireModule keeps httpwire and httpserver out of the root
// package's build, so a program that imports only callgate never links an
// API server; the callwire package holds everything that needs them.
func TestRootLinksNoWireModule(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list -deps: %v", err)
	}
	for dep := range strings.FieldsSeq(string(out)) {
		for _, banned := range []string{"github.com/cplieger/go/httpwire", "github.com/cplieger/go/httpserver"} {
			if dep == banned || strings.HasPrefix(dep, banned+"/") {
				t.Errorf("the callgate package depends on %s", dep)
			}
		}
	}
}

// TestRootNamesNoStatus keeps every HTTP status out of the gate's own
// source: which answer means which Kind is the app's classifier table, so
// the gate decides from the Answer alone. The three redirects after which
// net/http sends another method are HTTP's own rule and no upstream's.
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
				switch x.Sel.Name {
				case "StatusMovedPermanently", "StatusFound", "StatusSeeOther":
					return true
				}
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
