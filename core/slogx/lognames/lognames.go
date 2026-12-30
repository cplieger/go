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
	"strconv"
	"strings"
	"testing"
)

// name is <area>.<object>.<event>, lower case, with at least one dot.
var name = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+$`)

// row is the name that a row of a table begins with.
var row = regexp.MustCompile("(?m)^\\| *`([a-z][a-z0-9_]*(?:\\.[a-z][a-z0-9_]*)+)`")

// at is where the message stands among the arguments of slog's calls.
var at = map[string]int{
	"Debug": 0, "Info": 0, "Warn": 0, "Error": 0,
	"DebugContext": 1, "InfoContext": 1, "WarnContext": 1, "ErrorContext": 1,
	"Log": 2, "LogAttrs": 2,
}

// Check reads the Go source below dir, but for tests and testdata, and reports each log line
// whose message is no name, or whose detail is the text of an error.
//
// It knows a log line by its call: Info and its like with a constant as the message, or with a
// parameter, whose callers it then looks at in the same package. A message that is put together
// while the program runs is reported too: what changes belongs into a field.
//
// The pages are the Markdown files that list the lines for whoever reads the log. Each name has
// to stand in one of them, in code marks. A row of a table that begins with a name of the same
// area, which no line has, is reported as well.
func Check(t testing.TB, dir string, pages ...string) {
	t.Helper()
	found, names, lines, err := look(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) > 0 {
		unlisted, err := compare(names, pages)
		if err != nil {
			t.Fatal(err)
		}
		found = append(found, unlisted...)
	}
	for _, f := range found {
		t.Error(f)
	}
	if lines == 0 {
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

// look is Check without a test: what is wrong, the names with a place of each, and how many
// lines it saw.
func look(dir string) (found []string, names map[string]string, lines int, err error) {
	names = map[string]string{}
	files := map[string][]*ast.File{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && path != dir && (d.Name() == "testdata" || d.Name() == "vendor" || d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".")):
			return filepath.SkipDir
		case d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("lognames: %w", err)
		}
		if forTests(f) {
			return nil
		}
		files[filepath.Dir(path)] = append(files[filepath.Dir(path)], f)
		return nil
	})
	if err != nil {
		return nil, nil, 0, err
	}
	for _, of := range files {
		p := &folder{fset: fset, files: of, constants: map[string]string{}, passes: map[passed]bool{}, names: names}
		p.check()
		found, lines = append(found, p.found...), lines+p.lines
	}
	slices.Sort(found)
	return slices.Compact(found), names, lines, nil
}

// forTests tells a file that imports testing, such as a package that helps the tests of others.
// Its t.Error is no log line.
func forTests(f *ast.File) bool {
	return slices.ContainsFunc(f.Imports, func(i *ast.ImportSpec) bool { return i.Path.Value == `"testing"` })
}

// folder is one package.
type folder struct {
	fset      *token.FileSet
	constants map[string]string
	// passes are the parameters that a function hands on as the message of a line.
	passes map[passed]bool
	// names are those of all folders.
	names map[string]string
	found []string
	files []*ast.File
	lines int
}

type passed struct {
	function string
	at       int
}

func (p *folder) check() {
	for _, f := range p.files {
		for _, d := range f.Decls {
			p.collect(d)
		}
	}
	p.each(func(in *ast.FuncDecl, call *ast.CallExpr, called string) {
		i, logs := at[called]
		if fun, method := call.Fun.(*ast.SelectorExpr); !logs || !method || ofAnother(in, fun.X) || len(call.Args) <= i || !p.isLine(in, call.Args[i]) && !variable(call, called, i) {
			return
		}
		p.lines++
		p.message(in, call.Args[i])
		p.detail(call)
	})
	p.follow()
}

// follow looks at the callers of a function that hands a parameter on: each is a log call of
// its own, and can hand on a parameter itself.
func (p *folder) follow() {
	for done := map[passed]bool{}; len(done) < len(p.passes); {
		for one := range p.passes {
			if done[one] {
				continue
			}
			done[one] = true
			p.each(func(in *ast.FuncDecl, call *ast.CallExpr, called string) {
				if called == one.function && len(call.Args) > one.at {
					p.message(in, call.Args[one.at])
					p.detail(call)
				}
			})
		}
	}
}

// collect keeps the constant strings of a declaration.
func (p *folder) collect(d ast.Decl) {
	g, ok := d.(*ast.GenDecl)
	if !ok || g.Tok != token.CONST {
		return
	}
	for _, s := range g.Specs {
		v, ok := s.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, n := range v.Names {
			if i < len(v.Values) {
				if text, ok := literal(v.Values[i]); ok {
					p.constants[n.Name] = text
				}
			}
		}
	}
}

// each calls do for every call of the package, with the function it stands in.
func (p *folder) each(do func(in *ast.FuncDecl, call *ast.CallExpr, called string)) {
	for _, f := range p.files {
		for _, d := range f.Decls {
			in, _ := d.(*ast.FuncDecl)
			ast.Inspect(d, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					switch fun := call.Fun.(type) {
					case *ast.Ident:
						do(in, call, fun.Name)
					case *ast.SelectorExpr:
						do(in, call, fun.Sel.Name)
					}
				}
				return true
			})
		}
	}
}

// isLine tells a log line from another method called Error or Log by its message.
func (p *folder) isLine(in *ast.FuncDecl, message ast.Expr) bool {
	if _, ok := p.text(message); ok {
		return true
	}
	if _, ok := parameter(in, message); ok {
		return true
	}
	switch x := message.(type) {
	case *ast.BinaryExpr:
		return x.Op == token.ADD && (p.isLine(in, x.X) || p.isLine(in, x.Y))
	case *ast.CallExpr:
		s, ok := x.Fun.(*ast.SelectorExpr)
		return ok && strings.HasPrefix(s.Sel.Name, "Sprint")
	}
	return false
}

// ofAnother tells a method of something that is no logger: a parameter whose type has no Log
// in its name, such as the f of f.Warn(code).
func ofAnother(in *ast.FuncDecl, of ast.Expr) bool {
	id, ok := of.(*ast.Ident)
	if !ok || in == nil {
		return false
	}
	other := false
	ast.Inspect(in, func(n ast.Node) bool {
		if f, ok := n.(*ast.FuncType); ok {
			for _, field := range f.Params.List {
				if slices.ContainsFunc(field.Names, func(n *ast.Ident) bool { return n.Name == id.Name }) {
					other = !strings.Contains(typeName(field.Type), "Log")
				}
			}
		}
		return true
	})
	return other
}

func typeName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return typeName(x.X)
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.Ident:
		return x.Name
	}
	return ""
}

// variable tells a log line whose message is a variable from another method of the name: slog's
// own names end in Context or Attrs, and the others have the name of a field after the message.
func variable(call *ast.CallExpr, called string, i int) bool {
	if _, ok := call.Args[i].(*ast.Ident); !ok {
		return false
	}
	if strings.HasSuffix(called, "Context") || strings.HasSuffix(called, "Attrs") {
		return true
	}
	if of, ok := call.Fun.(*ast.SelectorExpr).X.(*ast.Ident); len(call.Args) == i+1 || ok && of.Name == "http" {
		return false // of http.Error, whose text stands there
	}
	_, field := literal(call.Args[i+1])
	return field
}

func (p *folder) message(in *ast.FuncDecl, e ast.Expr) {
	if text, ok := p.text(e); ok {
		if !name.MatchString(text) {
			p.say(e, "the message %q is no name like store.export.failed; what it says belongs into the field detail", text)
		} else if at := p.fset.Position(e.Pos()).String(); p.names[text] == "" || at < p.names[text] {
			p.names[text] = at
		}
		return
	}
	if i, ok := parameter(in, e); ok {
		p.passes[passed{in.Name.Name, i}] = true
		return
	}
	p.say(e, "the message is put together while the program runs; what changes belongs into a field")
}

// detail refuses the text of an error as the sentence for a person.
func (p *folder) detail(call *ast.CallExpr) {
	for i, a := range call.Args {
		if attr, ok := a.(*ast.CallExpr); ok {
			p.detail(attr) // of slog.String and its like
		}
		key, ok := literal(a)
		if !ok || key != "detail" || i+1 >= len(call.Args) {
			continue
		}
		ast.Inspect(call.Args[i+1], func(n ast.Node) bool {
			if isError(n) {
				p.say(n, "detail is the text of an error, which belongs into the field error")
			}
			return true
		})
	}
}

func isError(n ast.Node) bool {
	switch x := n.(type) {
	case *ast.Ident:
		return x.Name == "err"
	case *ast.SelectorExpr:
		return x.Sel.Name == "Error"
	}
	return false
}

// text is a constant string.
func (p *folder) text(e ast.Expr) (string, bool) {
	if text, ok := literal(e); ok {
		return text, true
	}
	if id, ok := e.(*ast.Ident); ok {
		text, ok := p.constants[id.Name]
		return text, ok
	}
	if sum, ok := e.(*ast.BinaryExpr); ok && sum.Op == token.ADD {
		a, first := p.text(sum.X)
		b, second := p.text(sum.Y)
		return a + b, first && second
	}
	return "", false
}

func literal(e ast.Expr) (string, bool) {
	if b, ok := e.(*ast.BasicLit); ok && b.Kind == token.STRING {
		text, err := strconv.Unquote(b.Value)
		return text, err == nil
	}
	return "", false
}

// parameter is the place of e among the parameters of in, when it is one of type string.
func parameter(in *ast.FuncDecl, e ast.Expr) (int, bool) {
	id, ok := e.(*ast.Ident)
	if !ok || in == nil {
		return 0, false
	}
	i := 0
	for _, field := range in.Type.Params.List {
		for _, n := range field.Names {
			if t, ok := field.Type.(*ast.Ident); ok && t.Name == "string" && n.Name == id.Name {
				return i, true
			}
			i++
		}
		if len(field.Names) == 0 {
			i++
		}
	}
	return 0, false
}

func (p *folder) say(at ast.Node, format string, args ...any) {
	p.found = append(p.found, p.fset.Position(at.Pos()).String()+": "+fmt.Sprintf(format, args...))
}
