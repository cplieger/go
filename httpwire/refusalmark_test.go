package httpwire_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// discardWriter is a wrapper with no Unwrap that keeps its own header and
// passes nothing on, as one that gave up on its handler does.
type discardWriter struct{ h http.Header }

func (d discardWriter) Header() http.Header       { return d.h }
func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }
func (discardWriter) WriteHeader(int)             {}

// lowerWriter is a wrapper with no Unwrap that keeps its own header and
// forwards it under lowercase keys with the status.
type lowerWriter struct {
	w http.ResponseWriter
	h http.Header
}

func (l lowerWriter) Header() http.Header         { return l.h }
func (l lowerWriter) Write(p []byte) (int, error) { return l.w.Write(p) }
func (l lowerWriter) WriteHeader(code int) {
	for k, v := range l.h {
		l.w.Header()[strings.ToLower(k)] = v
	}
	l.w.WriteHeader(code)
}

// A refusal's mark set in front of the API is dropped as the API takes the
// answer over: the row's refusal goes out and is handed as written, and no
// mark reaches the client.
func TestAMarkFromInFrontOfTheAPIIsDropped(t *testing.T) {
	c, calls, rec := auditCase(t, session, notOwned)
	api := c.mustBuild(t)
	front := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Httpwire-Refusal", "1")
		api.ServeHTTP(w, r)
	})
	front.ServeHTTP(rec, request(http.MethodPost, "/api/archive", "", "Cookie", "sid=s1"))
	want := []refusalCall{{row: "archive.export", code: codeNotOwned, message: "another caller started the job", kind: httpwire.ShapeSession}}
	if rec.Code != http.StatusForbidden || !slices.EqualFunc(*calls, want, equalCall) || rec.Result().Header["Httpwire-Refusal"] != nil {
		t.Errorf("answered %d %q with %q; Refused saw %+v, want 403, %+v and no mark", rec.Code, rec.Body, rec.Result().Header, *calls, want)
	}
}

// WriteError reaches no writer of the API's but through the request's
// mark: it, and every function of the package it or they call by name,
// names neither the row's writer type nor a lookup of it, but markFor,
// which reads the writer's mark alone through rowWriter, which reads
// nothing of the writer, and the mark holds no writer. So no refusal a
// handler writes from a goroutine of its own reads or writes the row's
// writer through those calls, which -race could only see in the instant
// two goroutines meet. A call through a function value is not followed.
func TestARefusalReachesNoWriterButThroughTheMark(t *testing.T) {
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string][]*ast.FuncDecl{}
	var mark *ast.StructType
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				funcs[d.Name.Name] = append(funcs[d.Name.Name], d)
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if ts, ok := s.(*ast.TypeSpec); ok && ts.Name.Name == "handlerMark" {
						mark, _ = ts.Type.(*ast.StructType)
					}
				}
			}
		}
	}
	if mark == nil || len(funcs["WriteError"]) != 1 || len(funcs["markFor"]) != 1 || len(funcs["rowWriter"]) != 1 {
		t.Fatal("found no handlerMark, WriteError, markFor or rowWriter to check")
	}
	ast.Inspect(funcs["rowWriter"][0].Body, func(n ast.Node) bool {
		// http.ResponseWriter names a type, no field.
		if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name != "Unwrap" && !isIdent(s.X, "http") {
			t.Errorf("%s: rowWriter reads %s", fset.Position(s.Pos()), s.Sel.Name)
		}
		return true
	})
	if names := namedIn(mark); names["wireWriter"] {
		t.Error("handlerMark holds a wireWriter")
	}
	seen := map[*ast.FuncDecl]bool{}
	queue := funcs["WriteError"]
	for len(queue) > 0 {
		fd := queue[0]
		queue = queue[1:]
		if seen[fd] || receiverIs(fd, "wireWriter") {
			continue
		}
		seen[fd] = true
		if fd.Name.Name == "markFor" {
			checkMarkFor(t, fset, fd)
			continue
		}
		for name := range namedIn(fd.Body) {
			if name == "wireWriter" || name == "rowWriter" {
				t.Errorf("%s: %s, which WriteError reaches, names %s", fset.Position(fd.Pos()), fd.Name.Name, name)
			}
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				queue = append(queue, funcs[fn.Name]...)
			case *ast.SelectorExpr:
				for _, m := range funcs[fn.Sel.Name] {
					if m.Recv != nil {
						queue = append(queue, m)
					}
				}
			}
			return true
		})
	}
}

// checkMarkFor holds markFor to reading the mark of the writer rowWriter
// finds, and nothing else of it: aw is named three times, where rowWriter
// answers it, where it is compared to nil and where its mark is read, and
// nothing else selects from a writer.
func checkMarkFor(t *testing.T, fset *token.FileSet, fd *ast.FuncDecl) {
	t.Helper()
	uses := 0
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			if n.Name == "aw" {
				uses++
			}
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && id.Name != "aw" || n.Sel.Name != "mark" {
				t.Errorf("%s: markFor reads %s", fset.Position(n.Pos()), n.Sel.Name)
			}
		}
		return true
	})
	if uses != 3 {
		t.Errorf("%s: markFor names its writer %d times, want 3: the lookup, the nil check and the mark", fset.Position(fd.Pos()), uses)
	}
}

// isIdent reports whether e is the identifier name.
func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

// namedIn is every identifier n holds.
func namedIn(n ast.Node) map[string]bool {
	out := map[string]bool{}
	ast.Inspect(n, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			out[id.Name] = true
		}
		return true
	})
	return out
}

// receiverIs reports whether fd is a method of type name.
func receiverIs(fd *ast.FuncDecl, name string) bool {
	if fd.Recv == nil || len(fd.Recv.List) != 1 {
		return false
	}
	t := fd.Recv.List[0].Type
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	id, ok := t.(*ast.Ident)
	return ok && id.Name == name
}

// A status that arrives with no refusal's mark is no refusal, whatever its
// code: a producer's WriteHeader(0) or a repeated status after its answer
// started leaves that answer as it went out.
func TestAStatusWithNoMarkIsNoRefusal(t *testing.T) {
	for name, code := range map[string]int{"WriteHeader(0)": 0, "a repeated 200": http.StatusOK, "a later 403": http.StatusForbidden} {
		t.Run(name, func(t *testing.T) {
			api, _ := producerAPI(t, nil, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write([]byte("PK"))
				w.WriteHeader(code)
				_, _ = w.Write([]byte("!"))
			})
			srv, cl := serveOver(t, api)
			if status, body, err := post(t, cl, srv.URL+"/api/archive"); err != nil || status != http.StatusOK || string(body) != "PK!" {
				t.Errorf("a client read %d %q, %v, want 200 PK!", status, body, err)
			}
		})
	}
}
