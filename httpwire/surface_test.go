package httpwire_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/importer"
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
// A type travels onward when it is a result here and httpserver's own
// exported surface takes it as a parameter or a field.
func TestTheSurfaceNamesNoHTTPServerType(t *testing.T) {
	pkgs := exportedPackages(t, "github.com/cplieger/go/httpwire", "github.com/cplieger/go/httpwire/httpwiretest", httpserverPath+"/v3")
	takes := httpserverTakes(pkgs[2])
	var sites []string
	for _, pkg := range pkgs[:2] {
		w := surfaceWalk{pkg: pkg.Name()}
		w.scope(pkg.Scope())
		for _, s := range w.sites {
			if s.result && takes[s.named] {
				continue
			}
			sites = append(sites, s.at+": "+s.named)
		}
	}
	slices.Sort(sites)
	for _, s := range sites {
		t.Errorf("%s names an httpserver type", s)
	}
}

// httpserverTakes answers each httpserver type its exported surface names
// as a parameter or a struct field, which a caller hands to httpserver.
func httpserverTakes(pkg *types.Package) map[string]bool {
	w := surfaceWalk{pkg: pkg.Name()}
	w.scope(pkg.Scope())
	takes := map[string]bool{}
	for _, s := range w.sites {
		if !s.result {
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
	result    bool // named in a function's results
}

// surfaceWalk records each httpserver type an exported declaration names.
// It never enters a named type: another package's is not this surface, and
// one of this package's is walked at its own declaration.
type surfaceWalk struct {
	pkg    string
	sites  []surfaceSite
	result bool // walking a function's results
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
			w.typ(at, obj.Type())
			continue
		}
		w.typeParams(at, named.TypeParams())
		w.typ(at, named.Underlying())
		for m := range named.Methods() {
			if m.Exported() {
				w.typ(at+"."+m.Name(), m.Type())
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
			w.sites = append(w.sites, surfaceSite{at, obj.Pkg().Name() + "." + obj.Name(), w.result})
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
		w.typ(at, t.Elem())
	case *types.Map:
		w.typ(at, t.Key())
		w.typ(at, t.Elem())
	case *types.Signature:
		w.typeParams(at, t.TypeParams())
		outer := w.result
		for v := range t.Params().Variables() {
			w.result = false
			w.typ(at, v.Type())
		}
		for v := range t.Results().Variables() {
			w.result = true
			w.typ(at, v.Type())
		}
		w.result = outer
	case *types.Struct:
		for f := range t.Fields() {
			if f.Exported() || f.Embedded() {
				w.typ(at+"."+f.Name(), f.Type())
			}
		}
	case *types.Interface:
		for m := range t.Methods() {
			if m.Exported() {
				w.typ(at+"."+m.Name(), m.Type())
			}
		}
		for e := range t.EmbeddedTypes() {
			w.typ(at, e)
		}
	case *types.Union:
		for term := range t.Terms() {
			w.typ(at, term.Type())
		}
	}
}
