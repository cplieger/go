package httpwire_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// TestBuiltInCodesAreExported holds the package's exported errcode.Code
// constants to NewCatalog's built-in codes, one name per code, so a new
// built-in code fails until it is exported.
func TestBuiltInCodesAreExported(t *testing.T) {
	names := exportedCodes(t)
	var got []errcode.Code
	for code := range names {
		got = append(got, code)
	}
	slices.Sort(got)
	if want := httpwire.CatalogCodes(newCatalog(t)); !slices.Equal(got, want) {
		t.Errorf("exported codes = %v\nwant NewCatalog's built-in codes %v", got, want)
	}
	for code, name := range names {
		if want := "Code" + goCase(code); len(name) != 1 || name[0] != want {
			t.Errorf("%q is exported as %v, want %s alone", code, name, want)
		}
	}
}

// exportedCodes answers each exported errcode.Code constant the package's
// non-test files declare, by its value.
func exportedCodes(t *testing.T) map[errcode.Code][]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[errcode.Code][]string{}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
				addCodes(t, out, g)
			}
		}
	}
	return out
}

func addCodes(t *testing.T, out map[errcode.Code][]string, g *ast.GenDecl) {
	t.Helper()
	for _, s := range g.Specs {
		v, ok := s.(*ast.ValueSpec)
		if sel, isSel := v.Type.(*ast.SelectorExpr); !ok || !isSel || sel.Sel.Name != "Code" || sel.X.(*ast.Ident).Name != "errcode" {
			continue
		}
		for i, n := range v.Names {
			if !n.IsExported() {
				continue
			}
			lit, isLit := v.Values[i].(*ast.BasicLit)
			if !isLit || lit.Kind != token.STRING {
				t.Errorf("%s is no string literal", n.Name)
				continue
			}
			code, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			out[errcode.Code(code)] = append(out[errcode.Code(code)], n.Name)
		}
	}
}

// goCase spells code's words in Go's MixedCaps, an initialism (with any
// digits after it) upper case, as Go's naming conventions write HTTP and UI.
func goCase(code errcode.Code) string {
	var b strings.Builder
	for word := range strings.SplitSeq(string(code), "_") {
		if slices.Contains([]string{"http", "https", "ui"}, strings.TrimRightFunc(word, unicode.IsDigit)) {
			b.WriteString(strings.ToUpper(word))
			continue
		}
		b.WriteString(strings.ToUpper(word[:1]) + word[1:])
	}
	return b.String()
}
