package httpwire_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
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

// panickingGuard is an auditing guard whose Admit records whether the
// answer's header holds a mark, then panics, before any row.
type panickingGuard struct {
	auditingGuard
	h      http.Header
	marked *bool
}

func (g panickingGuard) Admit(*http.Request, string, httpwire.Access, bool) httpwire.Admission {
	*g.marked = g.h["Httpwire-Refusal"] != nil
	panic("the guard failed")
}

// selfWriter is a writer whose Unwrap answers itself, and panics past a
// budget of calls, so a walk with no bound fails at once.
type selfWriter struct {
	http.ResponseWriter
	calls *int
}

func (s selfWriter) Unwrap() http.ResponseWriter {
	if *s.calls++; *s.calls > 1000 {
		panic("Unwrap called past its budget")
	}
	return s
}

// copyingWriter is a wrapper with no Unwrap that keeps its own header and
// copies it onto the writer it wraps before each status and each body
// write it passes on.
type copyingWriter struct {
	w http.ResponseWriter
	h http.Header
}

func (c copyingWriter) Header() http.Header { return c.h }

func (c copyingWriter) WriteHeader(code int) {
	maps.Copy(c.w.Header(), c.h)
	c.w.WriteHeader(code)
}

func (c copyingWriter) Write(p []byte) (int, error) {
	maps.Copy(c.w.Header(), c.h)
	return c.w.Write(p)
}

// earlyWriter is a wrapper with no Unwrap that writes through the header
// of the writer it wraps and sends a 103 before each status it passes on.
type earlyWriter struct{ http.ResponseWriter }

func (e earlyWriter) WriteHeader(code int) {
	e.ResponseWriter.WriteHeader(http.StatusEarlyHints)
	e.ResponseWriter.WriteHeader(code)
}

// boundaryFront is the writer in front of the API in the boundary matrix:
// it notes each status, body write and flush at which its header held the
// mark's field under any spelling.
type boundaryFront struct {
	*sentWatch
	marked []string
}

func (f *boundaryFront) WriteHeader(code int) {
	f.note("a status")
	f.sentWatch.WriteHeader(code)
}

func (f *boundaryFront) Write(p []byte) (int, error) {
	f.note("a write")
	return f.sentWatch.Write(p)
}

func (f *boundaryFront) Flush() {
	f.note("a flush")
	f.sentWatch.Flush()
}

func (f *boundaryFront) note(at string) {
	for k := range f.Header() {
		if strings.EqualFold(k, "Httpwire-Refusal") {
			f.marked = append(f.marked, at)
		}
	}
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
	front.ServeHTTP(rec, request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1"))
	want := []refusalCall{{row: "archive.export", code: codeNotOwned, message: "another caller started the job", kind: httpwire.ShapeSession}}
	if rec.Code != http.StatusForbidden || !slices.EqualFunc(*calls, want, equalCall) || rec.Result().Header["Httpwire-Refusal"] != nil {
		t.Errorf("answered %d %q with %q; Refused saw %+v, want 403, %+v and no mark", rec.Code, rec.Body, rec.Result().Header, *calls, want)
	}
}

// A mark set in front of the API is off the header before the guard runs,
// so a panic before any row leaves none for a recoverer in front of the
// API to send.
func TestAMarkFromInFrontIsGoneBeforeAPanic(t *testing.T) {
	c, calls, rec := auditCase(t, session, notOwned)
	var marked bool
	c.opts["guard"] = httpwire.WithGuard(panickingGuard{auditingGuard{calls: calls, rec: rec}, rec.Header(), &marked})
	api := c.mustBuild(t)
	front := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Httpwire-Refusal", "1")
		defer func() {
			if recover() != nil {
				w.WriteHeader(http.StatusInternalServerError)
			}
		}()
		api.ServeHTTP(w, r)
	})
	front.ServeHTTP(rec, request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1"))
	if marked || rec.Code != http.StatusInternalServerError || rec.Result().Header["Httpwire-Refusal"] != nil {
		t.Errorf("the guard saw a mark: %v; answered %d with %q, want no mark at the guard, then 500 and no mark", marked, rec.Code, rec.Result().Header)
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
	c.mustBuild(t).ServeHTTP(rec, request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1"))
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
		w.(http.Flusher).Flush()
		c.WriteError(lowerBodyWriter{w: w, h: http.Header{}}, r, &httpwire.Error{Code: "not_found", Message: "gone"})
	})
	srv, cl := serveOver(t, api)
	if status, body, err := post(t, cl, srv.URL+"/api/archive/export"); status != http.StatusOK || string(body) != "PK" || err == nil {
		t.Errorf("a client read %d %q, %v, want 200 PK cut short", status, body, err)
	}
}

// A refusal a wrapper discards after the answer's headers went out leaves
// no mark under any spelling for a buffering wrapper in front of the API to
// copy out.
func TestADiscardedRefusalLeavesNoMark(t *testing.T) {
	c := newCatalog(t)
	api, _ := producerAPI(t, nil, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
		c.WriteError(lowerHeaderWriter{w: w, h: http.Header{}}, r, &httpwire.Error{Code: "not_found", Message: "gone"})
	})
	srv, cl := serveOver(t, http.TimeoutHandler(api, time.Minute, "timed out"))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/api/archive/export", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	expectSession(req)
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header["Httpwire-Refusal"] != nil {
		t.Errorf("answered %d with %q, want 200 and no mark", resp.StatusCode, resp.Header)
	}
}

// A declared length's last byte, which the writer holds until the producer
// returns, goes out with no mark a wrapper left on the header after
// discarding its refusal.
func TestTheHeldLastByteCarriesNoMark(t *testing.T) {
	c, calls, rec := auditCase(t, session, notOwned)
	catalog := c.tb.Catalog
	c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Length", "2")
		_, _ = w.Write([]byte("PK"))
		catalog.WriteError(lowerHeaderWriter{w: w, h: http.Header{}}, r, refusal403())
		return nil
	})
	front := &boundaryFront{sentWatch: rec}
	c.mustBuild(t).ServeHTTP(front, request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1"))
	if rec.Code != http.StatusOK || rec.Body.String() != "PK" || len(*calls) != 0 || len(front.marked) > 0 {
		t.Errorf("answered %d %q, Refused saw %+v, the mark at %v; want 200 PK, no call and no mark", rec.Code, rec.Body, *calls, front.marked)
	}
}

// refusal403 is the auditing fixture's 403 refusal.
func refusal403() *httpwire.Error { return &httpwire.Error{Code: codeNotOwned, Message: "not yours"} }

// A guard holding the answer's header that sets the mark after the API's
// entry and panics before any row leaves no mark for a recoverer in front
// of the API to send.
func TestAMarkSetAfterTheEntryIsGoneAfterAPanic(t *testing.T) {
	c, calls, rec := auditCase(t, session, notOwned)
	c.opts["guard"] = httpwire.WithGuard(markThenPanicGuard{auditingGuard{calls: calls, rec: rec}, rec.Header()})
	api := c.mustBuild(t)
	front := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recover() != nil {
				w.WriteHeader(http.StatusInternalServerError)
			}
		}()
		api.ServeHTTP(w, r)
	})
	front.ServeHTTP(rec, request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1"))
	if rec.Code != http.StatusInternalServerError || rec.Result().Header["Httpwire-Refusal"] != nil {
		t.Errorf("answered %d with %q, want 500 and no mark", rec.Code, rec.Result().Header)
	}
}

// markThenPanicGuard sets the mark's field on the answer's header as it
// admits, then panics.
type markThenPanicGuard struct {
	auditingGuard
	h http.Header
}

func (g markThenPanicGuard) Admit(*http.Request, string, httpwire.Access, bool) httpwire.Admission {
	g.h.Set("Httpwire-Refusal", "1")
	panic("the guard failed")
}

// Each wrapper fixture below, at each boundary the Raw fixture's producer
// reaches after it, meets the mark's one rule (refusalMark): the
// first output carrying the refusal's header judges it, a return with no
// output after it takes it off, and no mark reaches the client, a flush in
// front of the API or a recoverer there. The row is archive.export, a Raw
// producer whose final headers wait for its first body byte.
func TestEveryBoundaryMeetsTheMarksRule(t *testing.T) {
	type outcome struct {
		code            string // a refusal's code; "" for a body of its own
		body            string
		status          int
		handed, aborted bool
	}
	var (
		sent    = outcome{"fixture_not_owned", "", http.StatusForbidden, true, false}
		cut     = outcome{"fixture_not_owned", "", http.StatusForbidden, true, true}
		failed  = outcome{"internal_error", "", http.StatusInternalServerError, false, false}
		empty   = outcome{"", "", http.StatusOK, false, false}
		pk      = outcome{"", "PK", http.StatusOK, false, false}
		pkCut   = outcome{"", "PK", http.StatusOK, false, true}
		refusal = func() *httpwire.Error { return &httpwire.Error{Code: codeNotOwned, Message: "not yours"} }
	)
	// Each fixture writes the refusal through its wrapper of w.
	fixtures := []struct {
		name  string
		write func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request)
	}{
		{"straight", func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) { c.WriteError(w, r, refusal()) }},
		{"copying", func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) {
			c.WriteError(copyingWriter{w: w, h: http.Header{}}, r, refusal())
		}},
		{"lower", func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) {
			c.WriteError(lowerWriter{w: w, h: http.Header{}}, r, refusal())
		}},
		{"lower body", func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) {
			c.WriteError(lowerBodyWriter{w: w, h: http.Header{}}, r, refusal())
		}},
		{"lower header", func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) {
			c.WriteError(lowerHeaderWriter{w: w, h: http.Header{}}, r, refusal())
		}},
		{"discard", func(c *httpwire.Catalog, _ http.ResponseWriter, r *http.Request) {
			c.WriteError(discardWriter{http.Header{}}, r, refusal())
		}},
		{"early", func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) {
			c.WriteError(earlyWriter{w}, r, refusal())
		}},
		{"merged", func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) {
			c.WriteError(discardWriter{w.Header()}, r, &httpwire.Error{Code: codeSignedOut, Message: "signed out"})
			c.WriteError(w, r, refusal())
		}},
		{"echo", func(c *httpwire.Catalog, w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Httpwire-Refusal", "echoed")
			c.WriteError(w, r, refusal())
		}},
	}
	started := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write([]byte("PK"))
		w.(http.Flusher).Flush()
	}
	flush := func(w http.ResponseWriter) { w.(http.Flusher).Flush() }
	// Each boundary is what the producer does before and after the fixture,
	// with the outcome for each fixture in the order above; tail is what a
	// sent refusal's envelope is followed by.
	boundaries := []struct {
		name          string
		before, after func(w http.ResponseWriter)
		tail          string
		want          []outcome
	}{
		{"then returns", nil, nil, "", []outcome{sent, sent, sent, failed, empty, empty, sent, failed, sent}},
		{"then flushes", nil, flush, "", []outcome{sent, sent, sent, failed, failed, empty, sent, failed, sent}},
		{"then writes", nil, func(w http.ResponseWriter) { _, _ = w.Write([]byte("PK")) }, "PK", []outcome{sent, sent, sent, failed, failed, pk, sent, failed, sent}},
		{"then panics", nil, func(http.ResponseWriter) { panic("the producer failed") }, "", []outcome{cut, cut, cut, failed, failed, failed, cut, failed, cut}},
		{"after the answer started", started, nil, "", []outcome{pkCut, pkCut, pkCut, pkCut, pk, pk, pkCut, pkCut, pkCut}},
		{"after the answer started, then flushes", started, flush, "", []outcome{pkCut, pkCut, pkCut, pkCut, pkCut, pk, pkCut, pkCut, pkCut}},
	}
	for _, b := range boundaries {
		for i, fx := range fixtures {
			want := b.want[i]
			t.Run(fx.name+" "+b.name, func(t *testing.T) {
				c, calls, rec := auditCase(t, session, notOwned)
				catalog := c.tb.Catalog
				c.binds["archive.export"] = httpwire.BindProducer("archive.export", func(w http.ResponseWriter, r *http.Request) error {
					if b.before != nil {
						b.before(w)
					}
					fx.write(catalog, w, r)
					if b.after != nil {
						b.after(w)
					}
					return nil
				})
				api, front := c.mustBuild(t), &boundaryFront{sentWatch: rec}
				aborted := func() (aborted bool) {
					defer func() {
						if v := recover(); v != nil {
							if v != http.ErrAbortHandler {
								panic(v)
							}
							front.note("a recoverer")
							aborted = true
						}
					}()
					api.ServeHTTP(front, request(http.MethodPost, "/api/archive/export", "", "Cookie", "sid=s1"))
					return false
				}()
				front.note("the end")
				for k := range rec.Result().Header {
					if strings.EqualFold(k, "Httpwire-Refusal") {
						front.marked = append(front.marked, "the client")
					}
				}
				body := rec.Body.String()
				bodyOK := body == want.body
				if want.code != "" {
					tail := ""
					if want.handed {
						tail = b.tail
					}
					bodyOK = envelopeThen(body, want.code, tail)
				}
				var handed []refusalCall
				if want.handed {
					handed = []refusalCall{{row: "archive.export", code: codeNotOwned, message: "not yours", kind: httpwire.ShapeSession}}
				}
				if rec.Code != want.status || !bodyOK || aborted != want.aborted || !slices.EqualFunc(*calls, handed, equalCall) {
					t.Errorf("answered %d %q, aborted %v, Refused saw %+v; want %d %q%s, aborted %v, handed %v", rec.Code, body, aborted, *calls, want.status, want.code, want.body, want.aborted, want.handed)
				}
				if len(front.marked) > 0 {
					t.Errorf("the mark reached the front of the API at %v", front.marked)
				}
			})
		}
	}
}

// envelopeThen reports whether body is one valid error envelope of code,
// then a newline and tail.
func envelopeThen(body, code, tail string) bool {
	dec := json.NewDecoder(strings.NewReader(body))
	var raw json.RawMessage
	if dec.Decode(&raw) != nil {
		return false
	}
	env, err := httpwire.DecodeEnvelope(raw)
	return err == nil && string(env.Code) == code && body[dec.InputOffset():] == "\n"+tail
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
	newCatalog(t).WriteError(selfWriter{rec, new(int)}, nil, &httpwire.Error{Code: "not_found", Message: "gone"})
	if rec.Code != http.StatusNotFound {
		t.Errorf("answered %d, want 404", rec.Code)
	}
}

// WriteError reaches no writer of the API's but through the request's
// mark: it, and every function of the package it or they call by name,
// names neither the row's writer type nor a lookup of it, but markFor,
// which reads the writer's mark alone through rowWriter, which reads
// nothing of the writer, and no field of the mark, or of a type of the
// package one names, is a writer. So no refusal a handler writes from a
// goroutine of its own reads or writes the row's writer through those
// calls, which -race could only see in the instant two goroutines meet.
// Neither walk follows a function value, and the type walk stops at
// function and interface types.
func TestARefusalReachesNoWriterButThroughTheMark(t *testing.T) {
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string][]*ast.FuncDecl{}
	decls := map[string]ast.Expr{}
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
						decls[ts.Name.Name] = ts.Type
					}
				}
			}
		}
	}
	if decls["handlerMark"] == nil || len(funcs["WriteError"]) != 1 || len(funcs["markFor"]) != 1 || len(funcs["rowWriter"]) != 1 {
		t.Fatal("found no handlerMark, WriteError, markFor or rowWriter to check")
	}
	ast.Inspect(funcs["rowWriter"][0].Body, func(n ast.Node) bool {
		// http.ResponseWriter names a type, no field.
		if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name != "Unwrap" && !isIdent(s.X, "http") {
			t.Errorf("%s: rowWriter reads %s", fset.Position(s.Pos()), s.Sel.Name)
		}
		return true
	})
	checkHoldsNoWriter(t, decls)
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

// checkHoldsNoWriter holds the types reachable from handlerMark's fields
// (structs, containers and aliases of the package) to holding neither a
// wireWriter nor an http.ResponseWriter, short of a function or an
// interface type. It reads field types only, never field names.
func checkHoldsNoWriter(t *testing.T, decls map[string]ast.Expr) {
	t.Helper()
	queue, seen := []string{"handlerMark"}, map[string]bool{}
	var name string
	var visit func(n ast.Node) bool
	visit = func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncType, *ast.InterfaceType:
			return false
		case *ast.Field:
			ast.Inspect(n.Type, visit)
			return false
		case *ast.SelectorExpr:
			if isIdent(n.X, "http") && n.Sel.Name == "ResponseWriter" {
				t.Errorf("%s (handlerMark or a type it reaches) holds an http.ResponseWriter", name)
			}
			return false
		case *ast.Ident:
			if n.Name == "wireWriter" {
				t.Errorf("%s (handlerMark or a type it reaches) holds a wireWriter", name)
			}
			queue = append(queue, n.Name)
		}
		return true
	}
	for len(queue) > 0 {
		name = queue[0]
		queue = queue[1:]
		d := decls[name]
		if d == nil || seen[name] {
			continue
		}
		seen[name] = true
		ast.Inspect(d, visit)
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
			if status, body, err := post(t, cl, srv.URL+"/api/archive/export"); err != nil || status != http.StatusOK || string(body) != "PK!" {
				t.Errorf("a client read %d %q, %v, want 200 PK!", status, body, err)
			}
		})
	}
}
