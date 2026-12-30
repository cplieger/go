// Package lognames is a test over every log line of a program: its message is a name, and the
// sentence for a person stands in the field detail.
//
//	func TestLogNames(t *testing.T) { lognames.Check(t, "../..", "../../docs/logs.md") }
//
// A line reads store.export.failed error="..." detail="...". The name never changes with the
// case, so an alert and a search can rely on it.
package lognames

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// name is <area>.<object>.<event>, lower case, with at least one dot.
var name = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)

// row is the name that a row of a table begins with.
var row = regexp.MustCompile("(?m)^\\| *`([a-z][a-z0-9_]*(?:\\.[a-z][a-z0-9_]*)+)`")

// Check reads the Go source below dir and reports each log line whose message is no name, or
// whose detail is the text of an error. It leaves out tests, files that import testing, and
// the folders testdata, vendor and node_modules.
//
// It knows a logger by its name (log, logger, slog, or one that ends in Log or Logger) or by
// its type, and any other by the form of slog's calls: InfoContext and its like, or a constant
// message with the name of a field after it. A function that hands its parameter on as the
// message is followed to its callers in the same package, and a message that is read from the
// field of a struct to the values that the program gives to it. A message that is put together
// while the program runs is reported too: what changes belongs into a field.
//
// The pages are the Markdown files that list the lines for whoever reads the log. Each name has
// to stand in one of them, in code marks. A row of a table that begins with a name of the same
// area, which no line has, is reported as well.
func Check(t testing.TB, dir string, pages ...string) {
	t.Helper()
	p, err := look(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) > 0 {
		unlisted, err := compare(p.names, pages)
		if err != nil {
			t.Fatal(err)
		}
		p.found = append(p.found, unlisted...)
	}
	for _, f := range p.found {
		t.Error(f)
	}
	if p.lines == 0 {
		t.Errorf("lognames: no log line below %s, so nothing was checked", dir)
	}
}

// compare holds the names, each with its place in the code, against the pages.
func compare(names map[string]string, pages []string) (found []string, err error) {
	var all strings.Builder
	for _, page := range pages {
		b, err := os.ReadFile(page) // #nosec G304 -- the test names its own page
		if err != nil {
			return nil, fmt.Errorf("lognames: %w", err)
		}
		all.Write(append(b, '\n'))
	}
	text, where := all.String(), strings.Join(pages, ", ")
	areas := map[string]bool{}
	for n, at := range names {
		area, _, _ := strings.Cut(n, ".")
		areas[area] = true
		if !strings.Contains(text, "`"+n+"`") {
			found = append(found, fmt.Sprintf("%s: %s is not listed in %s", at, n, where))
		}
	}
	for _, m := range row.FindAllStringSubmatch(text, -1) {
		if area, _, _ := strings.Cut(m[1], "."); names[m[1]] == "" && areas[area] {
			found = append(found, fmt.Sprintf("%s is listed in %s, and no log line has it", m[1], where))
		}
	}
	slices.Sort(found)
	return found, nil
}

// program is what look saw: what is wrong, the names with a place of each, and how many lines.
type program struct {
	fset      *token.FileSet
	names     map[string]string
	constants map[string]constant // by package.name
	// strings are the types that are one, such as type event string.
	strings map[string]bool
	// owners are the structs with a field of the name, each with the field's type, and tables
	// those of them that a line reads its message from, true once they are followed.
	owners map[string][][2]string
	tables map[table]bool
	found  []string
	lines  int
}

type constant struct {
	value ast.Expr
	of    string // the package it stands in
}

func look(dir string) (*program, error) {
	p := &program{fset: token.NewFileSet(), names: map[string]string{}, constants: map[string]constant{}, strings: map[string]bool{"string": true}, owners: map[string][][2]string{}, tables: map[table]bool{}}
	folders := map[string]*folder{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && path != dir && leftOut(d.Name()):
			return filepath.SkipDir
		case d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
			return nil
		}
		file, err := parser.ParseFile(p.fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("lognames: %w", err)
		}
		if forTests(file) {
			return nil
		}
		f := folders[filepath.Dir(path)]
		if f == nil {
			f = &folder{program: p, of: file.Name.Name, fields: map[string][]string{}, variables: map[string][]string{}, called: map[*ast.FuncLit]helper{}, passes: map[helper]bool{}, methods: map[string][]string{}}
			folders[filepath.Dir(path)] = f
		}
		f.collect(file)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, f := range folders {
		f.check()
	}
	p.follow(folders)
	slices.Sort(p.found)
	p.found = slices.Compact(p.found)
	return p, nil
}

// follow judges what hands a message on, a helper or a field, until nothing new is found.
func (p *program) follow(folders map[string]*folder) {
	for again := true; again; {
		again = false
		for _, f := range folders {
			for _, h := range unseen(f.passes) {
				again = true
				f.follow(h)
			}
		}
		for _, t := range unseen(p.tables) {
			again = true
			for _, f := range folders {
				f.values(t)
			}
		}
	}
}

// note puts k among what is to be followed.
func note[K comparable](all map[K]bool, k K) {
	if _, known := all[k]; !known {
		all[k] = false
	}
}

// unseen gives what is not followed yet, false in all, and marks it.
func unseen[K comparable](all map[K]bool) (found []K) {
	for k, seen := range all {
		if !seen {
			found = append(found, k)
			all[k] = true
		}
	}
	return found
}

func leftOut(folder string) bool {
	return folder == "testdata" || folder == "vendor" || folder == "node_modules" || strings.HasPrefix(folder, ".")
}

// forTests tells a file that imports testing, such as a package that helps the tests of others.
// Its t.Error is no log line.
func forTests(f *ast.File) bool {
	return slices.ContainsFunc(f.Imports, func(i *ast.ImportSpec) bool { return i.Path.Value == `"testing"` })
}

// text is a constant string of the package of.
func (p *program) text(of string, e ast.Expr) (string, bool) { return p.resolve(of, e, 9) }

// resolve is text through at most deep constants, since a name can hide one of the same name.
func (p *program) resolve(of string, e ast.Expr, deep int) (string, bool) {
	if deep == 0 {
		return "", false
	}
	switch x := e.(type) {
	case *ast.BasicLit:
		return literal(x)
	case *ast.ParenExpr:
		return p.resolve(of, x.X, deep)
	case *ast.BinaryExpr:
		a, first := p.resolve(of, x.X, deep-1)
		b, second := p.resolve(of, x.Y, deep-1)
		return a + b, first && second
	case *ast.Ident:
		c := p.constants[of+"."+x.Name]
		return p.resolve(c.of, c.value, deep-1)
	case *ast.SelectorExpr:
		if from, ok := x.X.(*ast.Ident); ok {
			c := p.constants[from.Name+"."+x.Sel.Name]
			return p.resolve(c.of, c.value, deep-1)
		}
	}
	return "", false
}

func (p *program) say(at ast.Node, format string, args ...any) {
	p.found = append(p.found, p.fset.Position(at.Pos()).String()+": "+fmt.Sprintf(format, args...))
}
