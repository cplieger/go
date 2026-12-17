package httpwire_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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

// lowerBodyWriter is a wrapper with no Unwrap that keeps its own header and
// forwards it under lowercase keys with each body write, but no status.
type lowerBodyWriter struct {
	w http.ResponseWriter
	h http.Header
}

func (l lowerBodyWriter) Header() http.Header { return l.h }
func (lowerBodyWriter) WriteHeader(int)       {}
func (l lowerBodyWriter) Write(p []byte) (int, error) {
	for k, v := range l.h {
		l.w.Header()[strings.ToLower(k)] = v
	}
	return l.w.Write(p)
}

// lowerHeaderWriter is a wrapper with no Unwrap that copies its header
// under lowercase keys at its status and passes neither the status nor a
// body on.
type lowerHeaderWriter struct {
	w http.ResponseWriter
	h http.Header
}

func (l lowerHeaderWriter) Header() http.Header       { return l.h }
func (lowerHeaderWriter) Write(p []byte) (int, error) { return len(p), nil }
func (l lowerHeaderWriter) WriteHeader(int) {
	for k, v := range l.h {
		l.w.Header()[strings.ToLower(k)] = v
	}
}

// markingGuard sets the mark's field to the token of the row's first
// refusal on the answer's header as it admits, as app code holding the
// server's writer between the API's entry and the row could.
type markingGuard struct {
	auditingGuard
	h http.Header
}

func (g markingGuard) Admit(r *http.Request, scheme string, a httpwire.Access, head bool) httpwire.Admission {
	g.h.Set("Httpwire-Refusal", "1")
	return g.auditingGuard.Admit(r, scheme, a, head)
}

// selfWriter is a writer whose Unwrap answers itself.
type selfWriter struct{ http.ResponseWriter }

func (s selfWriter) Unwrap() http.ResponseWriter { return s }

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

// A mark set on the answer's header after the API's entry and before the
// row is no refusal of the row's, also when it spells a token a refusal
// the row wrote takes: the row's refusal goes out alone and is handed as
// written.
func TestAMarkSetBeforeTheRowIsDropped(t *testing.T) {
	c, calls, rec := auditCase(t, session, notOwned)
	c.opts["guard"] = httpwire.WithGuard(markingGuard{auditingGuard{calls: calls, rec: rec}, rec.Header()})
	catalog := c.tb.Catalog
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request) error {
		catalog.WriteError(discardWriter{http.Header{}}, r, &httpwire.Error{Code: codeSignedOut, Message: "signed out"})
		catalog.WriteError(w, r, &httpwire.Error{Code: codeNotOwned, Message: "another caller started the job"})
		return nil
	})
	c.mustBuild(t).ServeHTTP(rec, request(http.MethodPost, "/api/archive", "", "Cookie", "sid=s1"))
	want := []refusalCall{{row: "archive.export", code: codeNotOwned, message: "another caller started the job", kind: httpwire.ShapeSession}}
	if rec.Code != http.StatusForbidden || !slices.EqualFunc(*calls, want, equalCall) || rec.Result().Header["Httpwire-Refusal"] != nil {
		t.Errorf("answered %d %q with %q; Refused saw %+v, want 403, %+v and no mark", rec.Code, rec.Body, rec.Result().Header, *calls, want)
	}
}

// A refusal whose mark reaches the row's writer under another spelling of
// its key, with its body and no status, after the answer started, aborts
// that answer.
func TestALateRefusalUnderAnotherSpellingAborts(t *testing.T) {
	c := newCatalog(t)
	api, _ := producerAPI(t, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
		c.WriteError(lowerBodyWriter{w: w, h: http.Header{}}, r, &httpwire.Error{Code: "not_found", Message: "gone"})
	})
	srv, cl := serveOver(t, api)
	if status, body, err := post(t, cl, srv.URL+"/api/archive"); err == nil {
		t.Errorf("a client read %d %q whole, want the answer aborted", status, body)
	}
}

// A refusal a wrapper discards after the answer's headers went out changes
// none of them for a buffering wrapper in front of the API to copy out: no
// field or mark it set reaches the client under any spelling.
func TestADiscardedLateRefusalChangesNoSentField(t *testing.T) {
	c := newCatalog(t)
	api, _ := producerAPI(t, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
		c.WriteError(lowerHeaderWriter{w: w, h: http.Header{}}, r, &httpwire.Error{Code: "not_found", Message: "gone"})
	})
	srv, cl := serveOver(t, http.TimeoutHandler(api, time.Minute, "timed out"))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/archive", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	expectSession(req)
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header["Content-Type"]; resp.StatusCode != http.StatusOK || len(ct) != 1 || ct[0] != "application/zip" || resp.Header["Httpwire-Refusal"] != nil {
		t.Errorf("answered %d with %q, want 200, application/zip alone and no mark", resp.StatusCode, resp.Header)
	}
}

// A refusal written outside any API, as a listener's writers write theirs,
// takes off a mark a middleware set before it.
func TestAListenerRefusalCarriesNoMark(t *testing.T) {
	rec := httptest.NewRecorder()
	rec.Header().Set("Httpwire-Refusal", "7")
	httpwire.ListenerResponder(newCatalog(t))(rec, httptest.NewRequest(http.MethodGet, "/x", nil), http.StatusNotFound, "not_found", "gone")
	if rec.Code != http.StatusNotFound || rec.Result().Header["Httpwire-Refusal"] != nil {
		t.Errorf("answered %d with %q, want 404 and no mark", rec.Code, rec.Result().Header)
	}
}

// WriteError through a writer whose Unwrap answers itself writes the
// refusal: the walk to the API's writer ends.
func TestWriteErrorEndsAnUnwrapThatLoops(t *testing.T) {
	rec := httptest.NewRecorder()
	newCatalog(t).WriteError(selfWriter{rec}, nil, &httpwire.Error{Code: "not_found", Message: "gone"})
	if rec.Code != http.StatusNotFound {
		t.Errorf("answered %d, want 404", rec.Code)
	}
}

// WriteError reaches no writer of the API's but through the request's
// mark: it, and every function of the package it or they call by name,
// names neither the row's writer type nor a lookup of it, but markFor,
// which reads the writer's mark alone through rowWriter, which reads
// nothing of the writer, and no field of the mark, or of a struct of the
// package one holds, is a writer. So no refusal a handler writes from a
// goroutine of its own reads or writes the row's writer through those
// calls, which -race could only see in the instant two goroutines meet. A
// call through a function value is not followed, and a field typed by a
// function or an interface holds no writer.
func TestARefusalReachesNoWriterButThroughTheMark(t *testing.T) {
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string][]*ast.FuncDecl{}
	structs := map[string]*ast.StructType{}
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
					if ts, ok := s.(*ast.TypeSpec); ok {
						if st, ok := ts.Type.(*ast.StructType); ok {
							structs[ts.Name.Name] = st
						}
					}
				}
			}
		}
	}
	if structs["handlerMark"] == nil || len(funcs["WriteError"]) != 1 || len(funcs["markFor"]) != 1 || len(funcs["rowWriter"]) != 1 {
		t.Fatal("found no handlerMark, WriteError, markFor or rowWriter to check")
	}
	ast.Inspect(funcs["rowWriter"][0].Body, func(n ast.Node) bool {
		// http.ResponseWriter names a type, no field.
		if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name != "Unwrap" && !isIdent(s.X, "http") {
			t.Errorf("%s: rowWriter reads %s", fset.Position(s.Pos()), s.Sel.Name)
		}
		return true
	})
	checkHoldsNoWriter(t, structs)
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

// checkHoldsNoWriter holds handlerMark, and each struct of the package its
// fields' types name, to no field whose type names wireWriter or
// http.ResponseWriter.
func checkHoldsNoWriter(t *testing.T, structs map[string]*ast.StructType) {
	t.Helper()
	queue, seen := []string{"handlerMark"}, map[string]bool{}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		st := structs[name]
		if st == nil || seen[name] {
			continue
		}
		seen[name] = true
		for _, f := range st.Fields.List {
			ast.Inspect(f.Type, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.FuncType, *ast.InterfaceType:
					return false
				case *ast.Ident:
					if n.Name == "wireWriter" || n.Name == "ResponseWriter" {
						t.Errorf("%s (handlerMark or a struct it reaches) holds a %s", name, n.Name)
					}
					queue = append(queue, n.Name)
				}
				return true
			})
		}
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
