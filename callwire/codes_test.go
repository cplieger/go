package callwire_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/callwire"
	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

// notOnWire are the codes callgate writes that CodeSpecs leaves out: the
// server's own store_unavailable, and the faults in the app's code that
// Refusal leaves to the handler's error.
var notOnWire = []string{"binding_released", "gate_removed", "store_unavailable", "write_unclassified"}

func TestCodeSpecs(t *testing.T) {
	specs := callwire.CodeSpecs()
	type spec struct {
		status   int
		noEffect bool
	}
	want := map[errcode.Code]spec{
		"upstream_held":                {http.StatusServiceUnavailable, true},
		"upstream_cooling":             {http.StatusServiceUnavailable, true},
		"upstream_credential_wait":     {http.StatusServiceUnavailable, true},
		"upstream_credential_disabled": {http.StatusServiceUnavailable, true},
		"upstream_reserve":             {http.StatusTooManyRequests, true},
		"upstream_paced":               {http.StatusTooManyRequests, true},
		"write_cap_reached":            {http.StatusTooManyRequests, true},
		"cooldown_active":              {http.StatusTooManyRequests, true},
		"write_redirect":               {http.StatusBadGateway, false},
		"destination_refused":          {http.StatusBadGateway, true},
	}
	if len(specs) != len(want) {
		t.Errorf("CodeSpecs holds %d codes, want %d: %v", len(specs), len(want), specs)
	}
	for code, w := range want {
		s, ok := specs[code]
		if !ok {
			t.Errorf("CodeSpecs lacks %s", code)
			continue
		}
		if s.Status != w.status || s.NoEffect != w.noEffect || s.PreLookup || s.Remediation == "" {
			t.Errorf("%s = %+v, want status %d, NoEffect %t, not PreLookup, and a remediation", code, s, w.status, w.noEffect)
		}
	}
	specs["upstream_held"] = httpwire.Spec{Status: 1}
	if again := callwire.CodeSpecs(); again["upstream_held"].Status != http.StatusServiceUnavailable {
		t.Error("CodeSpecs returned its own map, not a copy")
	}
}

func TestCodeSpecsBuildACatalog(t *testing.T) {
	c, err := httpwire.NewCatalog(callwire.CodeSpecs())
	if err != nil {
		t.Fatalf("NewCatalog(CodeSpecs()): %v", err)
	}
	for code, want := range callwire.CodeSpecs() {
		if got, ok := c.Lookup(code); !ok || got.Status != want.Status || got.NoEffect != want.NoEffect || got.Remediation != want.Remediation {
			t.Errorf("Lookup(%s) = %+v, %t, want %+v", code, got, ok, want)
		}
	}
}

// TestCodeSpecsMatchGateWriters reads callgate's own source, which cannot
// name an errcode.Code in an httpwire slot for httpservertest.CheckCodeSpecs to find:
// every refusal is built from a declared errcode.Code constant, every
// constant is written somewhere, and CodeSpecs holds each one but notOnWire.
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

// scanGate parses the non-test files of the callgate module this one
// builds against and answers its errcode.Code constants by name, which of
// them a refusal writes, and the position of each refusal whose code the
// scan cannot tie to a constant.
func scanGate(t *testing.T) (declared map[string]string, used map[string]bool, stray []string) {
	t.Helper()
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/cplieger/go/callgate").Output()
	if err != nil {
		t.Fatalf("go list -m callgate: %v", err)
	}
	names, err := filepath.Glob(filepath.Join(strings.TrimSpace(string(dir)), "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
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
	}
	declared, used, stray = scanFiles(t, fset, files)
	if len(declared) == 0 {
		t.Fatal("found no Code constants in callgate")
	}
	return declared, used, stray
}

// scanFiles answers scanGate's three results for callgate's parsed files.
func scanFiles(t *testing.T, fset *token.FileSet, files []*ast.File) (declared map[string]string, used map[string]bool, stray []string) {
	t.Helper()
	declared, used = map[string]string{}, map[string]bool{}
	for _, f := range files {
		collectCodes(t, f, declared)
	}
	for _, f := range files {
		for _, d := range f.Decls {
			stray = append(stray, refusalCodes(fset, d, declared, used)...)
		}
	}
	return declared, used, stray
}

// refusalCodes marks in used each declared constant d writes into a
// refusal, at a keyed RefusedError Code or a refuse call's first argument,
// and answers the position of each refusal there whose code is neither a
// declared constant nor Gate.refuse's own parameter: a RefusedError with no
// keyed Code, one from new or a bare var, and an assignment to a Code field.
func refusalCodes(fset *token.FileSet, d ast.Decl, declared map[string]string, used map[string]bool) []string {
	forward := forwarded(d)
	var stray []string
	bad := func(n ast.Node) { stray = append(stray, fset.Position(n.Pos()).String()) }
	check := func(code ast.Expr) {
		id, ok := code.(*ast.Ident)
		switch {
		case ok && declared[id.Name] != "":
			used[id.Name] = true
		case !ok || forward == "" || id.Name != forward:
			bad(code)
		}
	}
	ast.Inspect(d, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "refuse" && len(n.Args) > 0 {
				check(n.Args[0])
			}
			if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "new" && len(n.Args) == 1 && isRefused(n.Args[0]) {
				bad(n)
			}
		case *ast.CompositeLit:
			if !isRefused(n.Type) {
				break
			}
			if code := keyedCode(n); code != nil {
				check(code)
			} else {
				bad(n)
			}
		case *ast.ValueSpec:
			if isRefused(n.Type) && len(n.Values) == 0 {
				bad(n)
			}
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Code" {
					bad(lhs)
				}
			}
		}
		return true
	})
	return stray
}

// forwarded answers the errcode.Code parameter's name when d is Gate.refuse,
// the one constructor whose code is checked at each call instead.
func forwarded(d ast.Decl) string {
	fn, ok := d.(*ast.FuncDecl)
	if !ok || fn.Name.Name != "refuse" || fn.Recv == nil || len(fn.Recv.List) != 1 {
		return ""
	}
	star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
	if !ok {
		return ""
	}
	if recv, ok := star.X.(*ast.Ident); !ok || recv.Name != "Gate" {
		return ""
	}
	for _, field := range fn.Type.Params.List {
		if isErrcode(field.Type) && len(field.Names) == 1 {
			return field.Names[0].Name
		}
	}
	return ""
}

// keyedCode answers a RefusedError literal's keyed Code value, or nil.
func keyedCode(lit *ast.CompositeLit) ast.Expr {
	for _, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Code" {
				return kv.Value
			}
		}
	}
	return nil
}

// isRefused reports whether e is the type RefusedError.
func isRefused(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "RefusedError"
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
			if !ok || !isErrcode(s.Type) {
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
