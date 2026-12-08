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

// knownHTTPServer is the httpserver types httpwire still names until it
// keys its codes by errcode; that move leaves this set empty.
var knownHTTPServer = map[string]bool{"httpserver.ErrorCode": true, "httpserver.CodeSpec": true}

// An app pins httpwire and httpserver apart, so no exported identifier of
// httpwire or httpwiretest names an httpserver type.
func TestTheSurfaceNamesNoHTTPServerType(t *testing.T) {
	pkgs := exportedPackages(t, "github.com/cplieger/go/httpwire", "github.com/cplieger/go/httpwire/httpwiretest")
	var sites []string
	known := map[string]bool{}
	for _, pkg := range pkgs {
		w := surfaceWalk{pkg: pkg.Name()}
		w.scope(pkg.Scope())
		for _, s := range w.sites {
			if knownHTTPServer[s.named] {
				known[s.named] = true
			} else {
				sites = append(sites, s.at+": "+s.named)
			}
		}
	}
	slices.Sort(sites)
	for _, s := range sites {
		t.Errorf("%s names an httpserver type", s)
	}
	for name := range knownHTTPServer {
		if !known[name] {
			t.Errorf("no exported identifier names %s any more; drop it from knownHTTPServer", name)
		}
	}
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

type surfaceSite struct{ at, named string }

// surfaceWalk records each httpserver type an exported declaration names.
// It never enters a named type: another package's is not this surface, and
// one of this package's is walked at its own declaration.
type surfaceWalk struct {
	pkg   string
	sites []surfaceSite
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
			w.sites = append(w.sites, surfaceSite{at, obj.Pkg().Name() + "." + obj.Name()})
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
		for v := range t.Params().Variables() {
			w.typ(at, v.Type())
		}
		for v := range t.Results().Variables() {
			w.typ(at, v.Type())
		}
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
