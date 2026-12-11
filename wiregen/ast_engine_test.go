package wiregen

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/wiregen/v3/testdata/crossref"
	"golang.org/x/tools/go/packages"
)

// White-box (package wiregen) unit tests for the unexported AST-walk helpers
// in ast_engine.go. Shared helpers and package-path constants live in
// wiregen_internal_test.go.

// TestNewASTEngine_discoversEnumsWithoutRegisteredTypes pins that an enum
// registered with no type loads its own package and discovers its members.
func TestNewASTEngine_discoversEnumsWithoutRegisteredTypes(t *testing.T) {
	r := &Registry{}
	r.Enums = []EnumRef{StringEnum[crossref.Color]()}

	out := mustGen(t, r.typesFile)
	checkContains(t, "enum-discovery", out, `export type Color = "red" | "green" | "blue";`)
}

// TestResolveStructFields_dashCommaFieldEmitted pins that a field tagged
// json:"-," (a field literally named "-") is emitted, while the bare json:"-"
// skip is handled separately. Because "-" is not a valid TS identifier it is
// emitted as a quoted property name ("-": ...); the bare form (-: ...) would be
// invalid TypeScript.
func TestResolveStructFields_dashCommaFieldEmitted(t *testing.T) {
	r := &Registry{}
	r.Types = []Type{{PkgPath: edgesPkg, Name: "DashComma"}}
	out := mustGen(t, r.typesFile)

	checkContains(t, "dash-comma", out, "export interface DashComma {")
	checkContains(t, "dash-comma", out, "  name: string;")
	checkContains(t, "dash-comma", out, "  \"-\": string;")
	checkNotContains(t, "dash-comma", out, "  -: string;")
}

// TestFieldDoc_scopedToDeclaringField pins that each field's JSDoc comes from
// that field's own declaration, not the first same-named field elsewhere in
// the package: Alpha.path and Beta.path must carry their own docs.
func TestFieldDoc_scopedToDeclaringField(t *testing.T) {
	r := &Registry{}
	r.Types = []Type{
		{PkgPath: crossrefPkg, Name: "Alpha"},
		{PkgPath: crossrefPkg, Name: "Beta"},
	}
	out := mustGen(t, r.typesFile)

	checkContains(t, "field-doc", out,
		"export interface Alpha {\n  /** AlphaPathDoc marks alpha. */\n  path: string;\n}")
	checkContains(t, "field-doc", out,
		"export interface Beta {\n  /** BetaPathDoc marks beta. */\n  path: string;\n}")
}

// TestPackagesError pins how packagesError reports a load: every error in the
// graph, positioned or not and a dependency's included, and otherwise a
// requested root that is missing or ill-typed.
func TestPackagesError(t *testing.T) {
	dep := &packages.Package{PkgPath: "example.com/dep", Errors: []packages.Error{{Msg: "could not load export data"}}}
	cases := []struct {
		name  string
		pkgs  []*packages.Package
		roots []string
		want  string
	}{
		{
			name: "errors with and without a position",
			pkgs: []*packages.Package{{
				PkgPath: "example.com/broken",
				Errors: []packages.Error{
					{Pos: "broken.go:3:9", Msg: "undefined: Foo"},
					{Pos: "", Msg: "could not import dep"},
				},
			}},
			roots: []string{"example.com/broken"},
			want: "wiregen: package example.com/broken: broken.go:3:9: undefined: Foo\n" +
				"wiregen: package example.com/broken: could not import dep",
		},
		{
			name: "a dependency's error",
			pkgs: []*packages.Package{{
				PkgPath:  "example.com/root",
				IllTyped: true,
				Imports:  map[string]*packages.Package{"example.com/dep": dep},
			}},
			roots: []string{"example.com/root"},
			want:  "wiregen: package example.com/dep: could not load export data",
		},
		{
			name:  "an empty load",
			roots: []string{"example.com/a", "example.com/b"},
			want: "wiregen: package example.com/a: the load returned no package\n" +
				"wiregen: package example.com/b: the load returned no package",
		},
		{
			name:  "an ill-typed root with no error",
			pkgs:  []*packages.Package{{PkgPath: "example.com/root", IllTyped: true}},
			roots: []string{"example.com/root"},
			want:  "wiregen: package example.com/root: type-checking failed with no error reported",
		},
		{
			name:  "a clean load",
			pkgs:  []*packages.Package{{PkgPath: "example.com/root"}},
			roots: []string{"example.com/root"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ""
			if err := packagesError(tc.pkgs, tc.roots); err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Errorf("packagesError =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

// TestLoadPackages_stdlibRoot loads a standard-library root beside a module
// root that reaches it through export data, and checks the module root sees
// the root's one package.
func TestLoadPackages_stdlibRoot(t *testing.T) {
	roots := []string{"time", "github.com/cplieger/go/httpwire"}
	pkgs, err := loadUncached(t.Context(), roots)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := packagesError(pkgs, roots); err != nil {
		t.Fatalf("load: %v", err)
	}
	byPath := make(map[string]*types.Package)
	note := func(pkg *types.Package) {
		if prev, ok := byPath[pkg.Path()]; ok && prev != pkg {
			t.Errorf("two packages for %s", pkg.Path())
		}
		byPath[pkg.Path()] = pkg
	}
	packages.Visit(pkgs, nil, func(p *packages.Package) {
		if p.Types == nil {
			return
		}
		note(p.Types)
		for _, imp := range p.Types.Imports() {
			note(imp)
		}
	})
	root := pkgs[slices.IndexFunc(pkgs, func(p *packages.Package) bool { return p.PkgPath == "time" })]
	if byPath["time"] != root.Types {
		t.Errorf("the time package the others import is not the time root's")
	}
	if byPath["context"] == nil {
		t.Fatal("no loaded package imports context, which reads time from export data")
	}
}

// TestLoadPackages_Race loads two module roots that share standard-library
// imports and, run under -race, checks each root is type-checked.
func TestLoadPackages_Race(t *testing.T) {
	roots := []string{"github.com/cplieger/go/wiregen/v3/testdata/maps", "github.com/cplieger/go/httpwire"}
	pkgs, err := loadUncached(t.Context(), roots)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := packagesError(pkgs, roots); err != nil {
		t.Fatalf("load: %v", err)
	}
	for _, p := range pkgs {
		if p.Types == nil || !p.Types.Complete() || p.TypesInfo == nil || len(p.TypesInfo.Defs) == 0 {
			t.Errorf("root %s is not type-checked", p.PkgPath)
		}
	}
}

// TestNewASTEngine_emptyLoad pins that a load answering no packages and a nil
// error fails Generate with the missing root instead of panicking.
func TestNewASTEngine_emptyLoad(t *testing.T) {
	load := loadPackages
	t.Cleanup(func() { loadPackages = load })
	loadPackages = func(context.Context, []string) ([]*packages.Package, error) { return nil, nil }

	r := &Registry{Enums: []EnumRef{{Type: Type{PkgPath: crossrefPkg, Name: "Color"}}}}
	_, err := newASTEngine(t.Context(), mustGenerator(t, r))
	want := "wiregen: package " + crossrefPkg + ": the load returned no package"
	if err == nil || err.Error() != want {
		t.Errorf("newASTEngine error = %v, want %q", err, want)
	}
}

// TestResolveNamedField_taggedFieldDominatesUntaggedAtEqualDepth pins that
// resolveNamedField marks whether a field's wire name came from an explicit
// json tag, and that encoding/json's equal-depth promotion tiebreak then keeps
// the tagged field over an untagged one. Two fields are promoted at the same
// depth under the same wire name "shared": a tagged string field and an
// untagged number field. The tagged field must win, so the surviving field
// carries the string type.
func TestResolveNamedField_taggedFieldDominatesUntaggedAtEqualDepth(t *testing.T) {
	e := &astEngine{gen: mustGenerator(t, &Registry{}), sizes: types.SizesFor("gc", "amd64")}
	tagged := types.NewField(token.NoPos, nil, "Renamed", types.Typ[types.String], false)
	untagged := types.NewField(token.NoPos, nil, "shared", types.Typ[types.Int], false)

	tf := e.resolveNamedField(tagged, parseJSONTag(`json:"shared"`), 1, nil, nil)
	uf := e.resolveNamedField(untagged, parseJSONTag(""), 1, nil, nil)

	got := dedupJSONFields([]fieldInfo{tf, uf})
	if len(got) != 1 {
		t.Fatalf("dedupJSONFields kept %d fields, want 1: %+v", len(got), got)
	}
	if got[0].TSType != tsString {
		t.Errorf("equal-depth survivor TSType = %q, want %q (the tagged field must dominate the untagged one)",
			got[0].TSType, tsString)
	}
}

// TestFindFieldDoc_resolvesFromDeclaringPackage pins that findFieldDoc reads a
// field's JSDoc from the package where the field is DECLARED — looked up in
// allPkgs by the field's own package path — not from the fallback package (the
// enclosing type's package). This is the cross-package embedded-field path: the
// field's declaration and its doc comment live in a different package than the
// type that embeds it, so the fallback package does not contain the field.
func TestFindFieldDoc_resolvesFromDeclaringPackage(t *testing.T) {
	const src = `package decl

type Embedded struct {
	// FieldComment documents Tag.
	Tag string
}`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "decl.go", src, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse fixture source: %v", err)
	}
	pos := fieldNamePos(t, file, "Tag")

	declPkg := types.NewPackage("example.com/decl", "decl")
	field := types.NewVar(pos, declPkg, "Tag", types.Typ[types.String])

	allPkgs := map[string]*packages.Package{
		"example.com/decl": {PkgPath: "example.com/decl", Syntax: []*ast.File{file}},
	}
	// fallback is the enclosing type's package; it does NOT declare Tag.
	fallback := &packages.Package{PkgPath: "example.com/outer"}

	got := findFieldDoc(field, fallback, allPkgs)
	want := "/** FieldComment documents Tag. */\n"
	if got != want {
		t.Errorf("findFieldDoc = %q, want %q (doc must come from the declaring package, not the fallback)", got, want)
	}
}

// fieldNamePos returns the position of the struct-field name identifier `name`
// in file, matching how fieldDocAtPos scopes a doc comment to its field.
func fieldNamePos(t *testing.T, file *ast.File, name string) token.Pos {
	t.Helper()
	var pos token.Pos
	ast.Inspect(file, func(n ast.Node) bool {
		field, ok := n.(*ast.Field)
		if !ok {
			return true
		}
		for _, id := range field.Names {
			if id.Name == name {
				pos = id.Pos()
				return false
			}
		}
		return true
	})
	if !pos.IsValid() {
		t.Fatalf("field %q not found in fixture source", name)
	}
	return pos
}

// A tool directive in a Go doc comment never reaches the generated JSDoc,
// whatever the tool, while a comment that only looks like one stays.
func TestCommentToJSDoc_dropsToolDirectives(t *testing.T) {
	group := func(lines ...string) *ast.CommentGroup {
		cg := &ast.CommentGroup{}
		for _, l := range lines {
			cg.List = append(cg.List, &ast.Comment{Text: l})
		}
		return cg
	}
	// gofmt puts a "//" line between a type's doc text and its directive.
	if got, want := commentToJSDoc(group("/* Foo is a block doc. */")), "/** Foo is a block doc. */\n"; got != want {
		t.Errorf("block doc = %q, want %q", got, want)
	}
	if got, want := commentToJSDoc(group("/*\n * Foo is a starred block.\n * Second line.\n */")),
		"/**\n * * Foo is a starred block.\n * * Second line.\n */\n"; got != want {
		t.Errorf("starred block doc = %q, want %q", got, want)
	}
	if got, want := commentToJSDoc(group("// KiroDoc is one doc row.", "//", "//deadset:ignore DS1403 -- read by the template")),
		"/** KiroDoc is one doc row. */\n"; got != want {
		t.Errorf("gofmt-shaped doc = %q, want %q", got, want)
	}
	got := commentToJSDoc(group(
		"// Name is the user's display name.",
		"//",
		"// It is shown in the header.",
		"//nolint:unused // kept for the wire",
		"// nolint:lll",
		"// nolint",
		"// #nosec G101 -- not a secret",
		"//nolint",
		"//#nosec",
		"// #nosecG101",
		"//go:generate stringer",
		"//line foo.go:10",
		"//export Name",
		"//TODO:x stays, since capitals are not a directive",
		"//note: lowercase prose stays, since a space follows the colon",
		"//:x stays",
		"//x: stays",
		"// nolintable fields stay",
		"// lint:ignore stays, staticcheck reads only //lint:",
	))
	want := "/**\n" +
		" * Name is the user's display name.\n" +
		" *\n" +
		" * It is shown in the header.\n" +
		" * TODO:x stays, since capitals are not a directive\n" +
		" * note: lowercase prose stays, since a space follows the colon\n" +
		" * :x stays\n" +
		" * x: stays\n" +
		" * nolintable fields stay\n" +
		" * lint:ignore stays, staticcheck reads only //lint:\n" +
		" */\n"
	if got != want {
		t.Errorf("commentToJSDoc =\n%s\nwant\n%s", got, want)
	}
}

// TestSplitFileEnumOrder pins an enum's constants, which its deadset edges
// list, split over two files to physical file name, then offset, whatever order the files were parsed in: go list sorts
// a package's files by name, but go/packages parses them concurrently, so
// raw token.Pos order follows whichever file the file set took first. A
// //line directive renames a position, so ordering by it would move a
// constant by the name it gives, or by the checkout's directory when that
// name is absolute.
func TestSplitFileEnumOrder(t *testing.T) {
	for _, c := range []struct{ dir, directive string }{
		{"/p", ""},
		{"/p", "//line z.go:1\n"},
		{"/a/repo", "//line /m/generated.go:1\n"},
		{"/z/repo", "//line /m/generated.go:1\n"},
	} {
		t.Run(c.dir+" "+strings.TrimSpace(c.directive), func(t *testing.T) {
			fset := token.NewFileSet()
			var files []*ast.File
			for _, f := range []struct{ name, src string }{
				{c.dir + "/b.go", "package p\n\nconst (\n\tB1 Kind = \"b1\"\n\tB2 Kind = \"b2\"\n)\n"},
				{c.dir + "/a.go", "package p\n\ntype Kind string\n\n" + c.directive + "const A Kind = \"a\"\n"},
			} {
				af, err := parser.ParseFile(fset, f.name, f.src, 0)
				if err != nil {
					t.Fatal(err)
				}
				files = append(files, af)
			}
			tp, err := (&types.Config{}).Check("p", fset, files, nil)
			if err != nil {
				t.Fatal(err)
			}
			pkg := &packages.Package{PkgPath: "p", Fset: fset, Types: tp, CompiledGoFiles: []string{c.dir + "/a.go", c.dir + "/b.go"}}
			kind := tp.Scope().Lookup("Kind").Type()
			consts, err := memberNames(EnumRef{Type: Type{PkgPath: "p", Name: "Kind"}}, typedConsts(pkg, kind), []string{"b2", "b1", "a"})
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"A", "B1", "B2"}; !slices.Equal(consts, want) {
				t.Errorf("constants = %v, want %v", consts, want)
			}
		})
	}
}
