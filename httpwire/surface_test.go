package httpwire_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const httpserverPath = "github.com/cplieger/go/httpserver"

// An app pins httpwire and httpserver apart, so no exported identifier of
// httpwire or httpwiretest names an httpserver type, except a type it
// answers for the caller to hand on to httpserver: go.md's rule names a
// dependency's type that travels onward to the module that defines it, as
// Catalog.Responder's httpserver.ErrorResponder goes to GateConfig.Errors.
// A type travels onward when httpwire produces it, as an exported function's
// or method's result, and httpserver's own exported surface takes it as a
// parameter or a field.
func TestTheSurfaceNamesNoHTTPServerType(t *testing.T) {
	pkgs := exportedPackages(t, "github.com/cplieger/go/httpwire", "github.com/cplieger/go/httpwire/httpwiretest", httpserverPath+"/v3")
	takes := httpserverTakes(pkgs[2])
	for _, s := range surfaceViolations(pkgs[:2], takes) {
		t.Errorf("%s names an httpserver type", s)
	}
}

// surfaceViolations answers each site of pkgs that names an httpserver type
// it does not produce for httpserver to take, sorted.
func surfaceViolations(pkgs []*types.Package, takes map[string]bool) []string {
	var sites []string
	for _, pkg := range pkgs {
		w := surfaceWalk{pkg: pkg.Name()}
		w.scope(pkg.Scope())
		for _, s := range w.sites {
			if s.out && takes[s.named] {
				continue
			}
			sites = append(sites, s.at+": "+s.named)
		}
	}
	slices.Sort(sites)
	return sites
}

// The exemption holds only for a value httpwire produces: a callback the
// caller passes in, or a function stored in a field, is called by httpwire,
// so its result is an input and still a violation.
func TestTheSurfaceExemptsOnlyProducedTypes(t *testing.T) {
	pkgs := exportedPackages(t, httpserverPath+"/v3")
	src := `package probe

import "github.com/cplieger/go/httpserver/v3"

func DirectResult() httpserver.ErrorResponder { return nil }
func ResultMaker() func() httpserver.ErrorResponder { return nil }

func Param(httpserver.ErrorResponder) {}
func NestedParam(func(httpserver.ErrorResponder)) {}
func NestedResult(func() httpserver.ErrorResponder) {}
func ResultFunc() func(httpserver.ErrorResponder) { return nil }

type Field struct{ E httpserver.ErrorResponder }
type FieldFunc struct{ Build func() httpserver.ErrorResponder }
type Maker interface{ Make() httpserver.ErrorResponder }

func Gen[T httpserver.ErrorResponder](T) {}
func Sink() chan<- httpserver.ErrorResponder { return nil }
func Source() <-chan httpserver.ErrorResponder { return nil }

var Hook func() httpserver.ErrorResponder

func RetStruct() *struct{ E httpserver.ErrorResponder } { return nil }
func RetIface() interface{ Make() httpserver.ErrorResponder } { return nil }
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "probe.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	conf := types.Config{Importer: importerFor(map[string]*types.Package{pkgs[0].Path(): pkgs[0]})}
	probe, err := conf.Check("probe", fset, []*ast.File{f}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := surfaceViolations([]*types.Package{probe}, httpserverTakes(pkgs[0]))
	want := []string{
		"probe.Field.E: httpserver.ErrorResponder",
		"probe.FieldFunc.Build: httpserver.ErrorResponder",
		"probe.Gen: httpserver.ErrorResponder",
		"probe.Hook: httpserver.ErrorResponder",
		"probe.Maker.Make: httpserver.ErrorResponder",
		"probe.NestedParam: httpserver.ErrorResponder",
		"probe.NestedResult: httpserver.ErrorResponder",
		"probe.Param: httpserver.ErrorResponder",
		"probe.ResultFunc: httpserver.ErrorResponder",
		"probe.RetIface.Make: httpserver.ErrorResponder",
		"probe.RetStruct.E: httpserver.ErrorResponder",
		"probe.Sink: httpserver.ErrorResponder",
	}
	if !slices.Equal(got, want) {
		t.Errorf("violations = %q, want %q", got, want)
	}
}

type importerFor map[string]*types.Package

func (m importerFor) Import(path string) (*types.Package, error) {
	if p, ok := m[path]; ok {
		return p, nil
	}
	return nil, fmt.Errorf("probe imports %s", path)
}

// httpserverTakes answers each httpserver type its exported surface names
// as a parameter or a struct field, which a caller hands to httpserver.
func httpserverTakes(pkg *types.Package) map[string]bool {
	w := surfaceWalk{pkg: pkg.Name()}
	w.scope(pkg.Scope())
	takes := map[string]bool{}
	for _, s := range w.sites {
		if !s.out {
			takes[s.named] = true
		}
	}
	return takes
}

// exportedPackages loads each package's export data, which go list builds
// through the build cache, so the check reads the compiled surface.
func exportedPackages(t *testing.T, paths ...string) []*types.Package {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", append([]string{"list", "-deps", "-export", "-json=ImportPath,Export,Error"}, paths...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}
	exports := map[string]string{}
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var p struct {
			ImportPath, Export string
			Error              *struct{ Err string }
		}
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if p.Error != nil {
			t.Fatalf("go list %s: %s", p.ImportPath, p.Error.Err)
		}
		exports[p.ImportPath] = p.Export
	}
	imp := importer.ForCompiler(token.NewFileSet(), "gc", func(path string) (io.ReadCloser, error) {
		if exports[path] == "" {
			return nil, fmt.Errorf("go list built no export data for %s", path)
		}
		return os.Open(exports[path])
	})
	var pkgs []*types.Package
	for _, path := range paths {
		pkg, err := imp.Import(path)
		if err != nil {
			t.Fatal(err)
		}
		pkgs = append(pkgs, pkg)
	}
	return pkgs
}

type surfaceSite struct {
	at, named string
	out       bool // named in a value httpwire produces
}

// surfaceWalk records each httpserver type an exported declaration names.
// It never enters a named type: another package's is not this surface, and
// one of this package's is walked at its own declaration.
type surfaceWalk struct {
	pkg   string
	sites []surfaceSite
	// out marks a position whose value the package produces for its caller:
	// an exported function's or method's results, and the results of a
	// function such a result answers. A parameter, a field, an interface
	// method and everything under them are inputs.
	out bool
}

func (w *surfaceWalk) scope(s *types.Scope) {
	for _, name := range s.Names() {
		obj := s.Lookup(name)
		if !obj.Exported() {
			continue
		}
		at := w.pkg + "." + name
		named, ok := obj.Type().(*types.Named)
		if _, isType := obj.(*types.TypeName); !isType || !ok {
			_, w.out = obj.(*types.Func)
			w.typ(at, obj.Type())
			w.out = false
			continue
		}
		w.typeParams(at, named.TypeParams())
		w.typ(at, named.Underlying())
		for m := range named.Methods() {
			if m.Exported() {
				w.out = true
				w.typ(at+"."+m.Name(), m.Type())
				w.out = false
			}
		}
	}
}

func (w *surfaceWalk) typeParams(at string, tps *types.TypeParamList) {
	for tp := range tps.TypeParams() {
		w.typ(at, tp.Constraint())
	}
}

func (w *surfaceWalk) typ(at string, t types.Type) {
	switch t := t.(type) {
	case *types.Alias:
		w.typ(at, types.Unalias(t))
	case *types.Named:
		if obj := t.Obj(); obj.Pkg() != nil && strings.HasPrefix(obj.Pkg().Path(), httpserverPath) {
			w.sites = append(w.sites, surfaceSite{at, obj.Pkg().Name() + "." + obj.Name(), w.out})
			return
		}
		for arg := range t.TypeArgs().Types() {
			w.typ(at, arg)
		}
	case *types.Pointer:
		w.typ(at, t.Elem())
	case *types.Slice:
		w.typ(at, t.Elem())
	case *types.Array:
		w.typ(at, t.Elem())
	case *types.Chan:
		// The caller sends into a channel it can send on, so only a
		// receive-only channel's element is produced.
		outer := w.out
		w.out = outer && t.Dir() == types.RecvOnly
		w.typ(at, t.Elem())
		w.out = outer
	case *types.Map:
		w.typ(at, t.Key())
		w.typ(at, t.Elem())
	case *types.Signature:
		produced := w.out
		w.out = false
		w.typeParams(at, t.TypeParams())
		for v := range t.Params().Variables() {
			w.typ(at, v.Type())
		}
		w.out = produced
		for v := range t.Results().Variables() {
			w.typ(at, v.Type())
		}
		w.out = produced
	case *types.Struct:
		outer := w.out
		w.out = false
		for f := range t.Fields() {
			if f.Exported() || f.Embedded() {
				w.typ(at+"."+f.Name(), f.Type())
			}
		}
		w.out = outer
	case *types.Interface:
		outer := w.out
		w.out = false
		for m := range t.Methods() {
			if m.Exported() {
				w.typ(at+"."+m.Name(), m.Type())
			}
		}
		w.out = outer
		for e := range t.EmbeddedTypes() {
			w.typ(at, e)
		}
	case *types.Union:
		for term := range t.Terms() {
			w.typ(at, term.Type())
		}
	}
}
