package httpwiretest

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/internal/wirelink"
)

// Sentinels fails t unless the exported Err* vars and the exported error
// types that the package in the working directory declares (its non-test
// files for this build, as go test sets the directory) are exactly the keys
// of owner.Sentinels and owner.Types, and owner passes every owner check
// Derive makes but the catalog's, so a sentinel or error type with no code
// fails the owner package's own test. An exported error type is an
// exported package-level type whose Error() string method the files
// declare, on a value or a pointer receiver.
func Sentinels(t testing.TB, owner *httpwire.Owner) {
	t.Helper()
	if owner == nil {
		t.Fatal("httpwiretest: Sentinels of a nil owner")
		return
	}
	sentinels, types := declared(t)
	held(t, owner.Name, "", sentinels, slices.Sorted(maps.Keys(owner.Sentinels)), "Sentinels")
	held(t, owner.Name, "type ", types, slices.Sorted(maps.Keys(owner.Types)), "Types")
	for _, err := range wirelink.OwnerProblems(owner) {
		t.Error(err)
	}
}

// held fails t for each name declared lacks from listed, and each listed
// name the package does not declare.
func held(t testing.TB, owner, kind string, declared, listed []string, field string) {
	t.Helper()
	for _, name := range declared {
		if !slices.Contains(listed, name) {
			t.Errorf("httpwiretest: owner %q: the package declares %s%s, which its %s lack", owner, kind, name, field)
		}
	}
	for _, name := range listed {
		if !slices.Contains(declared, name) {
			t.Errorf("httpwiretest: owner %q: its %s name %s, which the package does not declare", owner, field, name)
		}
	}
}

// declared parses the files, since Go cannot list a package's vars or types
// by reflection, and answers its Err* vars and its error types.
func declared(t testing.TB) (sentinels, types []string) {
	t.Helper()
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatalf("httpwiretest: Sentinels: reading the package: %v", err)
		return nil, nil
	}
	fset := token.NewFileSet()
	exported, withError := map[string]bool{}, map[string]bool{}
	for _, name := range slices.Concat(pkg.GoFiles, pkg.CgoFiles) {
		file, err := parser.ParseFile(fset, filepath.Join(pkg.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("httpwiretest: Sentinels: %v", err)
			return nil, nil
		}
		sentinels = append(sentinels, sentinelsOf(file)...)
		typesOf(file, exported, withError)
	}
	for name := range exported {
		if withError[name] {
			types = append(types, name)
		}
	}
	if len(sentinels) == 0 && len(types) == 0 {
		t.Fatalf("httpwiretest: Sentinels: the package in %s declares no exported Err* var and no exported error type", pkg.Dir)
	}
	slices.Sort(sentinels)
	slices.Sort(types)
	return sentinels, types
}

// sentinelsOf is file's package-level Err* vars.
func sentinelsOf(file *ast.File) []string {
	var names []string
	for _, decl := range file.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.VAR {
			for _, spec := range gen.Specs {
				names = append(names, errNames(spec)...)
			}
		}
	}
	return names
}

func errNames(spec ast.Spec) []string {
	vs, ok := spec.(*ast.ValueSpec)
	if !ok {
		return nil
	}
	var names []string
	for _, id := range vs.Names {
		if strings.HasPrefix(id.Name, "Err") {
			names = append(names, id.Name)
		}
	}
	return names
}

// typesOf adds file's exported package-level types to exported, and each
// type it declares an Error() string method on to withError.
func typesOf(file *ast.File, exported, withError map[string]bool) {
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if ts, ok := spec.(*ast.TypeSpec); ok && ts.Name.IsExported() {
					exported[ts.Name.Name] = true
				}
			}
		case *ast.FuncDecl:
			if name := errorReceiver(d); name != "" {
				withError[name] = true
			}
		}
	}
}

// errorReceiver is the receiver type's name when d is Error() string.
func errorReceiver(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) != 1 || d.Name.Name != "Error" || d.Type.Params.NumFields() != 0 || d.Type.Results.NumFields() != 1 {
		return ""
	}
	if res, ok := d.Type.Results.List[0].Type.(*ast.Ident); !ok || res.Name != "string" {
		return ""
	}
	recv := d.Recv.List[0].Type
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	if id, ok := recv.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}
