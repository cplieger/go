package httpwire_test

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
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
	declared := packageDecls(t)
	for _, name := range []string{"KeepWritten", "WithSpoolDir", "OutcomeOversize"} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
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

// packageDecls answers each top-level name the package's non-test files
// declare, with the file declaring it.
func packageDecls(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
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
				out[name] = path
			}
		}
	}
	return out
}

func declaredNames(d ast.Decl) []string {
	var names []string
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil {
			names = append(names, d.Name.Name)
		}
	case *ast.GenDecl:
		for _, s := range d.Specs {
			switch s := s.(type) {
			case *ast.ValueSpec:
				for _, n := range s.Names {
					names = append(names, n.Name)
				}
			case *ast.TypeSpec:
				names = append(names, s.Name.Name)
			}
		}
	}
	return names
}

// A Raw or Redirect row binds only through BindProducer, whose error
// return reports a failure after the answer started.
func TestBindRawIsGone(t *testing.T) {
	if path, ok := packageDecls(t)["BindRaw"]; ok {
		t.Errorf("%s: BindRaw is still declared", path)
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
	if path, ok := packageDecls(t)["Mount"]; ok {
		t.Errorf("%s: Mount is still declared", path)
	}
}

// An open check's answer is its app's own type: the server holds no
// Checked answer to rules, and no corpus pins one.
func TestOpenCheckIsGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{
		"Checked", "SourceCheck", "CheckAnswer", "CheckSame", "CheckUpdated", "CheckGone", "CheckError",
		"NotStored", "NotStoredSuperseded", "NotStoredUnwritable",
	} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
	for _, path := range []string{"web/testdata/checked.json", "testdata/openapi/checked.json"} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still present (stat: %v)", path, err)
		}
	}
}

// A person action is named by the row that lists it, so httpwire holds no
// set of names.
func TestPersonActionConstantsAreGone(t *testing.T) {
	declared := packageDecls(t)
	for _, name := range []string{
		"PersonSignInMethods", "PersonTrustedProxies", "PersonKeyRotate",
		"PersonAdminAccount", "PersonSecretRetarget", "PersonAccountsArchive",
		"wholeRowActions", "inRowActions", "isInRowAction",
	} {
		if path, ok := declared[name]; ok {
			t.Errorf("%s: %s is still declared", path, name)
		}
	}
}
