package wiregen

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
	"golang.org/x/tools/go/packages"
)

// refPages renders both encodings of the reference of doc.
func refPages(t *testing.T, doc []byte) (html, md string) {
	t.Helper()
	html, err := refHTML(doc)
	if err != nil {
		t.Fatal(err)
	}
	if md, err = refMD(doc); err != nil {
		t.Fatal(err)
	}
	return html, md
}

// reverseKeys re-encodes doc with every object's members in reverse order,
// walking the decoder's tokens so no map decides the order.
func reverseKeys(t *testing.T, doc []byte) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	next := func() json.Token {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	var value func() []byte
	value = func() []byte {
		switch tok := next().(type) {
		case json.Delim:
			var parts [][]byte
			for dec.More() {
				if tok == '[' {
					parts = append(parts, value())
					continue
				}
				key, _ := json.Marshal(next())
				parts = append(parts, append(append(key, ':'), value()...))
			}
			next()
			if tok == '[' {
				return append(append([]byte{'['}, bytes.Join(parts, []byte{','})...), ']')
			}
			slices.Reverse(parts)
			return append(append([]byte{'{'}, bytes.Join(parts, []byte{','})...), '}')
		default:
			b, err := json.Marshal(tok)
			if err != nil {
				t.Fatal(err)
			}
			return b
		}
	}
	return value()
}

// TestReferenceDeterminism: the reference is the same bytes on every
// render, whatever order the document's members or the table's rows and
// areas come in. Go randomizes each map range, so an unsorted walk shows as
// a difference between renders; TestReferenceNoMapRange is the guard that
// does not depend on chance.
func TestReferenceDeterminism(t *testing.T) {
	doc, err := os.ReadFile("testdata/golden/table/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	html, md := refPages(t, doc)
	for i := range 20 {
		if h, m := refPages(t, doc); h != html || m != md {
			t.Fatalf("render %d differs from the first", i+2)
		}
	}

	// The page names the hash of the bytes it was built from, which
	// reordering changes; every other byte must stay.
	reversed := reverseKeys(t, doc)
	h, m := refPages(t, reversed)
	from, to := httpwire.WireVersion(reversed), httpwire.WireVersion(doc)
	if strings.ReplaceAll(h, from, to) != html || strings.ReplaceAll(m, from, to) != md {
		t.Error("a document with every object's members reversed renders other bytes")
	}

	render := func(tbl *httpwire.Table) (string, string) {
		t.Helper()
		d, err := httpwire.Derive(tbl, table.GuardCodes)
		if err != nil {
			t.Fatalf("Derive: %v", err)
		}
		dir := t.TempDir()
		r := &Registry{Table: d, OpenAPI: OpenAPIInfo{Title: "Fixture", Version: "1.0.0"}}
		_, files, err := r.render(t.Context(), []Option{
			WithOpenAPIFiles(filepath.Join(dir, "openapi.json")),
			WithReferenceFiles(filepath.Join(dir, "r.html"), filepath.Join(dir, "r.md")),
		})
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		got := map[string]string{}
		for _, f := range files {
			got[f.role] = f.content
		}
		return got[roleReferenceHTML], got[roleReferenceMD]
	}
	h, m = render(table.Table())
	shuffled := table.Table()
	slices.Reverse(shuffled.Endpoints)
	slices.Reverse(shuffled.Areas)
	if h2, m2 := render(shuffled); h2 != h || m2 != m {
		t.Error("a table with its rows and areas reversed renders another reference")
	}
}

// TestReferenceNoMapRange fails on a range over a map, or a maps.Keys,
// maps.Values or maps.All call, in the renderer's files outside sortedKeys,
// since each walks in an order Go randomizes.
func TestReferenceNoMapRange(t *testing.T) {
	files := []string{"reference.go", "reference_html.go", "reference_md.go", "slug.go", "markdown.go"}
	pkgs, err := packages.Load(&packages.Config{
		Context: t.Context(),
		Mode:    packages.NeedName | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
	}, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 1 || len(pkgs[0].Errors) > 0 {
		t.Fatalf("loading the package: %v", pkgs)
	}
	pkg := pkgs[0]
	var seen []string
	for _, f := range pkg.Syntax {
		name := filepath.Base(pkg.Fset.File(f.Pos()).Name())
		if !slices.Contains(files, name) {
			continue
		}
		seen = append(seen, name)
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Name.Name == "sortedKeys" {
				continue
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.RangeStmt:
					if _, ok := pkg.TypesInfo.TypeOf(n.X).Underlying().(*types.Map); ok {
						t.Errorf("%s: a range over a map; walk sortedKeys", pkg.Fset.Position(n.Pos()))
					}
				case *ast.SelectorExpr:
					if id, ok := n.X.(*ast.Ident); ok {
						if pn, ok := pkg.TypesInfo.Uses[id].(*types.PkgName); ok && pn.Imported().Path() == "maps" && slices.Contains([]string{"Keys", "Values", "All"}, n.Sel.Name) {
							t.Errorf("%s: maps.%s walks in a random order; walk sortedKeys", pkg.Fset.Position(n.Pos()), n.Sel.Name)
						}
					}
				}
				return true
			})
		}
	}
	slices.Sort(seen)
	if want := slices.Sorted(slices.Values(files)); !slices.Equal(seen, want) {
		t.Errorf("the renderer's files found = %v, want %v", seen, want)
	}
}
