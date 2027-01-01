package sealed

import (
	"go/ast"
	"go/build"
	"go/doc"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// valueOpener is the open half of a Sealer, the interface a store that
// only opens values reads through.
type valueOpener interface {
	Open(purpose Purpose, value string) (payload []byte, current bool, err error)
	OpenAtRest(purpose Purpose, value string) (payload []byte, current bool, err error)
}

var (
	_ valueOpener = (*Sealer)(nil)
	_ valueOpener = (*Opener)(nil)
)

// TestOpenerMethods checks that an Opener's methods are exactly the open
// half of a Sealer, Open, OpenExpiring and OpenAtRest, and the names of its
// keys, so no Seal, SealAtRest, Derive or MAC reaches a process that only
// reads the key file.
func TestOpenerMethods(t *testing.T) {
	typ := reflect.TypeFor[*Opener]()
	var names []string
	for m := range typ.Methods() {
		names = append(names, m.Name)
	}
	if want := []string{"KeyIDs", "Open", "OpenAtRest", "OpenExpiring"}; !slices.Equal(names, want) {
		t.Errorf("Opener's methods = %v, want %v", names, want)
	}
}

// TestNoExportedKeyChange reads the package's exported API as go doc
// builds it (go/doc over this build's non-test files) and checks that
// KeyFile's only exported methods are Close, Create, LongestTTL and Sealer,
// so the rotate-key command and RetireKey stay an app's only key changes,
// and that ErrRotationPending, whose only producer is unexported, is gone.
func TestNoExportedKeyChange(t *testing.T) {
	bp, err := build.Default.ImportDir(".", 0)
	if err != nil {
		t.Fatalf("ImportDir: %v", err)
	}
	fset := token.NewFileSet()
	files := make([]*ast.File, 0, len(bp.GoFiles))
	for _, name := range bp.GoFiles {
		f, err := parser.ParseFile(fset, filepath.Join(bp.Dir, name), nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files = append(files, f)
	}
	pkg, err := doc.NewFromFiles(fset, files, "github.com/cplieger/go/core/sealed")
	if err != nil {
		t.Fatalf("NewFromFiles: %v", err)
	}
	var methods []string
	for _, typ := range pkg.Types {
		if typ.Name != "KeyFile" {
			continue
		}
		for _, m := range typ.Methods {
			methods = append(methods, m.Name)
		}
	}
	slices.Sort(methods)
	if want := []string{"Close", "Create", "LongestTTL", "Sealer"}; !slices.Equal(methods, want) {
		t.Errorf("KeyFile's exported methods = %v, want %v", methods, want)
	}
	var vars []string
	for _, v := range pkg.Vars {
		vars = append(vars, v.Names...)
	}
	for _, typ := range pkg.Types {
		for _, v := range typ.Vars {
			vars = append(vars, v.Names...)
		}
	}
	if slices.Contains(vars, "ErrRotationPending") {
		t.Errorf("exported vars hold ErrRotationPending: %v", vars)
	}
}
