package httpwire_test

import (
	"bufio"
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// ownedFields are the fields a write path owns, as binder.md lists them.
var ownedFields = []string{
	"Wire-Version", "X-Request-Id", "Account-Hint", "Cache-Control", "Content-Type", "X-Content-Type-Options", "Location", "ETag",
	"Content-Length", "Transfer-Encoding", "Retry-After", "Allow", "Upgrade", "Connection", "Sec-WebSocket-Version", "WWW-Authenticate", "Feed-Position",
	"Content-Security-Policy",
}

// A field a write path owns is written through put alone, which merges
// every spelling of it first: the put calls name exactly ownedFields, and
// outside field.go, a Set, Add or Del, an index assignment or a delete on
// any map but a request's own (r.Header, r.Trailer) may name only a field
// no put call names, by a literal or a constant this check reads, which an
// answer header's index assignment and delete must use too.
func TestAnAnswerFieldIsWrittenThroughPut(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	consts := stringConsts(files)
	name := func(e ast.Expr) (string, bool) {
		switch e := e.(type) {
		case *ast.BasicLit:
			s, err := strconv.Unquote(e.Value)
			return http.CanonicalHeaderKey(s), err == nil
		case *ast.Ident:
			s, ok := consts[e.Name]
			return http.CanonicalHeaderKey(s), ok
		case *ast.SelectorExpr:
			if x, ok := e.X.(*ast.Ident); ok && x.Name == "httpserver" && e.Sel.Name == "HeaderRequestID" {
				return http.CanonicalHeaderKey(httpserver.HeaderRequestID), true
			}
		}
		return "", false
	}
	owned := map[string]bool{}
	for _, f := range files {
		for _, lit := range putValues(f) {
			if n, ok := name(lit.Elts[0]); ok {
				owned[n] = true
			} else {
				t.Errorf("%s: a put names its field by an expression this check cannot read", fset.Position(lit.Pos()))
			}
		}
	}
	want := map[string]bool{}
	for _, f := range ownedFields {
		want[http.CanonicalHeaderKey(f)] = true
	}
	if !maps.Equal(owned, want) {
		t.Errorf("the put calls name %q, want binder.md's owned fields %q", slices.Sorted(maps.Keys(owned)), ownedFields)
	}
	for _, f := range files {
		if fset.Position(f.Pos()).Filename == "field.go" {
			continue
		}
		header := headerVars(f)
		// keyed checks a write of an answer map x under key: an owned field
		// fails, and so does a key this check cannot read on a header.
		keyed := func(at ast.Node, what string, x, key ast.Expr) {
			if requestMap(x) {
				return
			}
			switch n, known := name(key); {
			case !known && header(x):
				t.Errorf("%s: %s of an answer header names its field by an expression this check cannot read", fset.Position(at.Pos()), what)
			case known && owned[n]:
				t.Errorf("%s: %s of %s, a field a put owns, outside put", fset.Position(at.Pos()), what, n)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if as, ok := n.(*ast.AssignStmt); ok {
				for _, lhs := range as.Lhs {
					if ix, ok := lhs.(*ast.IndexExpr); ok {
						keyed(ix, "an index assignment", ix.X, ix.Index)
					}
				}
				return true
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "delete" && len(call.Args) == 2 {
				keyed(call, "a delete", call.Args[0], call.Args[1])
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !headerShaped(sel.Sel.Name, len(call.Args)) || requestMap(sel.X) {
				return true
			}
			switch n, known := name(call.Args[0]); {
			case !known:
				t.Errorf("%s: %s names its field by an expression this check cannot read", fset.Position(call.Pos()), sel.Sel.Name)
			case owned[n]:
				t.Errorf("%s: %s of %s, a field a put owns, outside put", fset.Position(call.Pos()), sel.Sel.Name, n)
			}
			return true
		})
	}
}

// Each entry where httpwire meets an answer's header takes it over before
// anything else reads or writes it: in ServeHTTP, the writer WriteError
// calls and the listener responder, the first call that uses the header is
// takeOver.
func TestEachEntryTakesTheHeaderOverFirst(t *testing.T) {
	fset := token.NewFileSet()
	for file, fn := range map[string]string{"api.go": "ServeHTTP", "catalog.go": "writeError", "responder.go": "ListenerResponder"} {
		f, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		var body ast.Node
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == fn {
				body = fd.Body
			}
		}
		if fn == "ListenerResponder" {
			body = returnedFunc(body)
		}
		if body == nil {
			t.Fatalf("%s: no %s to check", file, fn)
		}
		if got := firstHeaderUse(body); got != "takeOver" {
			t.Errorf("%s: %s first uses the answer's header in %q, want takeOver", file, fn, got)
		}
	}
}

// returnedFunc is the body of the function literal n returns.
func returnedFunc(n ast.Node) ast.Node {
	var out ast.Node
	ast.Inspect(n, func(n ast.Node) bool {
		if ret, ok := n.(*ast.ReturnStmt); ok && len(ret.Results) == 1 {
			if lit, ok := ret.Results[0].(*ast.FuncLit); ok {
				out = lit.Body
			}
		}
		return out == nil
	})
	return out
}

// firstHeaderUse names the first use in n, in source order, of an answer's
// header: a call taking w.Header() or a variable assigned from it, a
// method of either, an index of either, or a bare Header call.
func firstHeaderUse(n ast.Node) string {
	isHeader := headerCall
	vars := map[string]bool{}
	uses := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return isHeader(e) || ok && vars[id.Name]
	}
	found := ""
	ast.Inspect(n, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		switch n := n.(type) {
		case *ast.IndexExpr:
			if uses(n.X) {
				found = "an index"
				return false
			}
		case *ast.AssignStmt:
			if len(n.Lhs) == 1 && len(n.Rhs) == 1 && isHeader(n.Rhs[0]) {
				if id, ok := n.Lhs[0].(*ast.Ident); ok {
					vars[id.Name] = true
					return false
				}
			}
		case *ast.CallExpr:
			name := ""
			switch fun := n.Fun.(type) {
			case *ast.Ident:
				name = fun.Name
			case *ast.SelectorExpr:
				name = fun.Sel.Name
				if uses(fun.X) {
					found = name
					return false
				}
			}
			if slices.ContainsFunc(n.Args, uses) || isHeader(n) {
				found = name
				return false
			}
		}
		return true
	})
	return found
}

// stringConsts is each string constant files declare, by name.
func stringConsts(files []*ast.File) map[string]string {
	out := map[string]string{}
	for _, f := range files {
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, s := range g.Specs {
				v := s.(*ast.ValueSpec)
				for i, n := range v.Names {
					if i >= len(v.Values) {
						continue
					}
					if lit, ok := v.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						out[n.Name], _ = strconv.Unquote(lit.Value)
					}
				}
			}
		}
	}
	return out
}

// putValues is every fieldValue literal f passes to put: an argument of a
// put call, or one assigned to a variable a put call spreads.
func putValues(f *ast.File) []*ast.CompositeLit {
	spread := map[string]bool{}
	var out []*ast.CompositeLit
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if id, isID := callee(call, ok); isID && id == "put" && len(call.Args) > 1 {
			for _, a := range call.Args[1:] {
				if id, ok := a.(*ast.Ident); ok && call.Ellipsis.IsValid() {
					spread[id.Name] = true
				}
				out = append(out, fieldValues(a)...)
			}
		}
		return true
	})
	ast.Inspect(f, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok {
			for i, lhs := range as.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && spread[id.Name] && i < len(as.Rhs) {
					out = append(out, fieldValues(as.Rhs[i])...)
				}
			}
		}
		return true
	})
	return out
}

// callee names the function call calls when it is a plain identifier.
func callee(call *ast.CallExpr, ok bool) (string, bool) {
	if !ok {
		return "", false
	}
	id, ok := call.Fun.(*ast.Ident)
	if !ok {
		return "", false
	}
	return id.Name, true
}

// headerVars reports whether an expression of f is an answer header: a
// Header() call or a variable f assigns one to.
func headerVars(f *ast.File) func(ast.Expr) bool {
	vars := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == len(as.Rhs) {
			for i, rhs := range as.Rhs {
				if id, ok := as.Lhs[i].(*ast.Ident); ok && headerCall(rhs) {
					vars[id.Name] = true
				}
			}
		}
		return true
	})
	return func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return headerCall(e) || ok && vars[id.Name]
	}
}

// headerCall reports whether e is a call of a Header method with no
// arguments.
func headerCall(e ast.Expr) bool {
	c, ok := e.(*ast.CallExpr)
	if !ok || len(c.Args) != 0 {
		return false
	}
	sel, ok := c.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Header"
}

// fieldValues is every fieldValue literal under n, standing alone or as an
// element of a []fieldValue literal.
func fieldValues(n ast.Node) []*ast.CompositeLit {
	isFieldValue := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == "fieldValue"
	}
	var out []*ast.CompositeLit
	ast.Inspect(n, func(n ast.Node) bool {
		lit, ok := n.(*ast.CompositeLit)
		switch {
		case !ok:
		case isFieldValue(lit.Type):
			out = append(out, lit)
		case lit.Type != nil:
			if at, ok := lit.Type.(*ast.ArrayType); ok && isFieldValue(at.Elt) {
				for _, e := range lit.Elts {
					out = append(out, e.(*ast.CompositeLit))
				}
			}
		}
		return true
	})
	return out
}

// headerShaped reports whether a call of method with n arguments has the
// shape of http.Header's Set, Add or Del.
func headerShaped(method string, n int) bool {
	return (method == "Set" || method == "Add") && n == 2 || method == "Del" && n == 1
}

// requestMap reports whether x is a request's own header map, a Header or
// Trailer field, which no answer is written to.
func requestMap(x ast.Expr) bool {
	sel, ok := x.(*ast.SelectorExpr)
	return ok && (sel.Sel.Name == "Header" || sel.Sel.Name == "Trailer")
}

// stale is what a middleware in front of an API leaves on a field a write
// path owns: a length a client would hold the body to, a chunked coding,
// else a value no write path sends and no request id can be.
func stale(name string) string {
	switch name {
	case "Content-Length":
		return "1"
	case "Transfer-Encoding":
		return "chunked"
	}
	return "stale!"
}

// inheriting is a middleware in front of h that leaves each of names and
// both framing fields on the answer under spell, their canonical or their
// lowercase key: a stale value, a trailer under http.TrailerPrefix, and a
// Trailer declaration naming each of them. It also leaves X-Inherited, a
// field no answer sends as a header, as a trailer and in the declaration
// alone.
func inheriting(h http.Handler, spell func(string) string, names []string) http.Handler {
	names = append([]string{"Content-Length", "Transfer-Encoding"}, names...)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd[http.TrailerPrefix+spell("X-Inherited")] = []string{"stale!"}
		declared := []string{spell("X-Inherited")}
		for _, n := range names {
			hd[spell(n)] = []string{stale(n)}
			hd[http.TrailerPrefix+spell(n)] = []string{stale(n)}
			declared = append(declared, spell(n))
		}
		hd[spell("Trailer")] = []string{strings.Join(declared, ", ")}
		h.ServeHTTP(w, r)
	})
}

// Wants a field takes besides its one exact value or "" for none.
const (
	once  = "\x00one value, not the stale one"
	maybe = "\x00no value, or one that is not the stale one"
)

// answerPath is one way an answer is written: the handler a server runs
// behind inheriting, the request a client sends it (as HTTP/1.0 when
// http10), how many times, and what each answer must be. fields holds each
// field the path owns and what it must carry; runs, when set, counts the
// handler's runs across the rounds, and exact, when set, gives the values
// a field must carry that come from the fixture's document.
type answerPath struct {
	serve   func(t *testing.T) http.Handler
	request func(t *testing.T) *http.Request
	http10  bool
	rounds  int
	status  int
	body    func(string) bool
	fields  map[string]string
	runs    func() int
	exact   func(t *testing.T) map[string]string
}

func bodyIs(want string) func(string) bool { return func(b string) bool { return b == want } }

func bodyHolds(part string) func(string) bool {
	return func(b string) bool { return strings.Contains(b, part) }
}

// stamped are the fields the row writer sets on every answer of a row the
// fixture session reads or writes, plus more.
func stamped(more map[string]string) map[string]string {
	out := map[string]string{"Wire-Version": once, "X-Request-Id": once, "Account-Hint": fixtureExpect, "Cache-Control": "no-store"}
	maps.Copy(out, more)
	return out
}

func answerPaths() map[string]answerPath {
	session := func(method, target, body string) func(*testing.T) *http.Request {
		return func(*testing.T) *http.Request {
			r := request(method, target, body)
			expectSession(r)
			return r
		}
	}
	nudged := func(s httpwire.Status[nudge]) func(*testing.T) http.Handler {
		return func(t *testing.T) http.Handler { api, _ := statusAPI(t, s); return api }
	}
	raw := func(h http.HandlerFunc) func(*testing.T) http.Handler {
		return func(t *testing.T) http.Handler { api, _ := producerAPI(t, nil, h); return api }
	}
	// keyed serves a fresh keyed fixture after edit, and counts row's runs
	// on the one it served last.
	keyed := func(row string, edit func(*keyedFixture)) (func(*testing.T) http.Handler, func() int) {
		var kf *keyedFixture
		return func(t *testing.T) http.Handler {
			kf = newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			if edit != nil {
				edit(kf)
			}
			return kf.api
		}, func() int { return kf.runsOf(row) }
	}
	keptServe, keptRuns := keyed("users.register", func(kf *keyedFixture) { kf.location, kf.etag = "/api/users/ada", `"u1"` })
	plainServe, plainRuns := keyed("jobs.quick", nil)
	refusedServe, refusedRuns := keyed("jobs.quick", func(kf *keyedFixture) {
		kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			return jobAnswer{}, keepRefusal(ctx, kf.commit, &httpwire.Error{Code: "queue_full", Message: "the queue is full", RetryAfter: 7 * time.Second})
		}
	})
	keyedRequest := func(target, body string) func(*testing.T) *http.Request {
		return func(t *testing.T) *http.Request {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			return kf.request(http.MethodPost, target, body, testKey("matrix"))
		}
	}
	described := func(t *testing.T) http.Handler {
		api, err := catalogNew(t, "/api", true, true)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return api
	}
	json := map[string]string{"Content-Type": "application/json", "X-Content-Type-Options": "nosniff"}
	refusal := map[string]string{"Content-Type": "application/json", "X-Content-Type-Options": "nosniff", "X-Request-Id": once, "Cache-Control": "no-store"}
	return map[string]answerPath{
		"a JSON answer": {
			serve: nudged(httpwire.Status[nudge]{Code: http.StatusOK, Body: nudge{At: 7}, ETag: `"n1"`}), request: session(http.MethodGet, "/api/events/wait", ""),
			status: http.StatusOK, body: bodyIs("{\"at\":7}\n"), fields: stamped(with(json, map[string]string{"ETag": `"n1"`, "Location": ""})),
		},
		"a bodyless JSON answer": {
			serve: nudged(httpwire.Status[nudge]{Code: http.StatusNoContent, ETag: `"n2"`}), request: session(http.MethodGet, "/api/events/wait", ""),
			status: http.StatusNoContent, body: bodyIs(""), fields: stamped(map[string]string{"ETag": `"n2"`, "Location": "", "Content-Type": ""}),
		},
		"a Changes row's answer": {
			serve: func(t *testing.T) http.Handler { return newCase(t).mustBuild(t) }, request: session(http.MethodGet, "/api/jobs", ""),
			status: http.StatusOK, body: bodyHolds(`"a"`), fields: stamped(with(json, map[string]string{"Feed-Position": `store=1;epoch="a"`, "ETag": "", "Location": ""})),
		},
		"a Raw answer": {
			serve: raw(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/zip")
				_, _ = w.Write([]byte("PK"))
			}), request: session(http.MethodPost, "/api/archive/export", ""),
			status: http.StatusOK, body: bodyIs("PK"), fields: stamped(map[string]string{"Content-Type": "application/zip"}),
		},
		"a Stream answer": {
			serve: func(t *testing.T) http.Handler { return newCase(t).mustBuild(t) }, request: session(http.MethodGet, "/api/stream", ""),
			status: http.StatusOK, body: bodyIs("event: changed\ndata: {}\n\n"),
			fields: stamped(map[string]string{"Content-Type": "text/event-stream", "Cache-Control": "no-store, no-transform"}),
		},
		"a Redirect": {
			serve: func(t *testing.T) http.Handler {
				c := newCase(t)
				c.binds["auth.sso"] = bindHandler("auth.sso", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Location", "/signed-in")
					w.WriteHeader(http.StatusFound)
				}))
				return c.mustBuild(t)
			}, request: session(http.MethodGet, "/api/sso", ""),
			status: http.StatusFound, body: bodyIs(""), fields: stamped(map[string]string{"Location": "/signed-in", "Account-Hint": maybe}),
		},
		"a handler's refusal": {
			serve: func(t *testing.T) http.Handler {
				c := newCase(t)
				cat := c.tb.Catalog
				c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					cat.WriteError(w, r, &httpwire.Error{Code: httpwire.CodeInternalError, Message: "failed"})
				}))
				return c.mustBuild(t)
			}, request: session(http.MethodPost, "/api/archive/export", ""),
			status: http.StatusInternalServerError, body: bodyHolds(`"internal_error"`), fields: stamped(refusal),
		},
		"the binder's 405": {
			serve: func(t *testing.T) http.Handler { return newCase(t).mustBuild(t) }, request: session(http.MethodDelete, "/api/jobs", ""),
			status: http.StatusMethodNotAllowed, body: bodyHolds(`"method_not_allowed"`),
			fields: with(stamped(refusal), map[string]string{"Allow": once, "Account-Hint": ""}),
		},
		"an HTTP/1.0 Raw request": {
			serve: func(t *testing.T) http.Handler { return newCase(t).mustBuild(t) }, request: session(http.MethodPost, "/api/archive/export", ""), http10: true,
			status: http.StatusUpgradeRequired, body: bodyHolds(`"http11_required"`),
			fields: with(stamped(refusal), map[string]string{"Upgrade": "HTTP/1.1", "Connection": "Upgrade, close", "Account-Hint": ""}),
		},
		"the guard's refusal": {
			serve: func(t *testing.T) http.Handler { return newCase(t).mustBuild(t) },
			request: func(*testing.T) *http.Request {
				return request(http.MethodGet, "/api/jobs", "", "Refuse", "yes")
			},
			status: http.StatusUnauthorized, body: bodyHolds(`"auth_required"`),
			fields: with(stamped(refusal), map[string]string{"WWW-Authenticate": `Cookie realm="fixture"`, "Account-Hint": maybe}),
		},
		"a kept answer and its replay": {
			serve: keptServe, runs: keptRuns, request: keyedRequest("/api/users/register", `{"name":"ada"}`),
			rounds: 2, status: http.StatusCreated, body: bodyHolds(`"ada"`),
			fields: stamped(with(json, map[string]string{"Location": "/api/users/ada", "ETag": `"u1"`, "Retry-After": "", "Account-Hint": maybe})),
		},
		"a kept answer with no validator and its replay": {
			serve: plainServe, runs: plainRuns, request: keyedRequest("/api/jobs/quick", `{"kind":"a","size":1}`),
			rounds: 2, status: http.StatusOK, body: bodyHolds(`"a-1"`),
			fields: stamped(with(json, map[string]string{"Location": "", "ETag": "", "Retry-After": "", "Account-Hint": maybe})),
		},
		"a kept refusal and its replay": {
			serve: refusedServe, runs: refusedRuns, request: keyedRequest("/api/jobs/quick", `{"kind":"a","size":1}`),
			rounds: 2, status: http.StatusServiceUnavailable, body: bodyHolds(`"queue_full"`),
			fields: stamped(with(refusal, map[string]string{"Retry-After": "7", "ETag": "", "Location": "", "Account-Hint": maybe})),
		},
		"the document": {
			serve: described, request: session(http.MethodGet, "/api/openapi.json", ""),
			status: http.StatusOK, body: bodyHolds(`"openapi"`), fields: stamped(with(json, map[string]string{"Account-Hint": maybe})),
		},
		"the reference page": {
			serve: described, request: session(http.MethodGet, "/api"+httpwire.ReferencePath, ""),
			status: http.StatusOK, body: bodyHolds("<h1>fixture</h1>"),
			fields: stamped(map[string]string{
				"Content-Type": "text/html; charset=utf-8", "X-Content-Type-Options": "nosniff", "Content-Security-Policy": once, "Account-Hint": maybe,
			}),
		},
		"the API catalog": {
			serve: described, request: session(http.MethodGet, httpwire.APICatalogPath, ""),
			status: http.StatusOK, body: bodyHolds(`"linkset"`),
			fields: stamped(map[string]string{
				"Content-Type": `application/linkset+json; profile="https://www.rfc-editor.org/info/rfc9727"`, "X-Content-Type-Options": "nosniff", "Account-Hint": maybe,
			}),
		},
		"a WriteError outside an API": {
			serve: func(*testing.T) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					builtins.WriteError(w, r, &httpwire.Error{Code: httpwire.CodeNotFound, Message: "no such thing"})
				})
			}, request: session(http.MethodGet, "/anywhere", ""),
			status: http.StatusNotFound, body: bodyHolds(`"not_found"`), fields: refusal,
		},
		"a listener refusal": {
			serve: func(t *testing.T) http.Handler {
				respond := documentAPI(t, "/b", documentDoc("/b")).Responder()
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					respond(w, r, http.StatusTeapot, httpwire.CodeHostNotAllowed, "not served")
				})
			}, request: session(http.MethodGet, "/b/jobs", ""),
			status: http.StatusForbidden, body: bodyHolds(`"host_not_allowed"`),
			fields: with(refusal, map[string]string{"Wire-Version": once, "Account-Hint": ""}),
			exact: func(*testing.T) map[string]string {
				return map[string]string{"Wire-Version": "1.0"}
			},
		},
		"a handler's refusal keeping its Allow and WWW-Authenticate": {
			serve: func(t *testing.T) http.Handler {
				c := newCase(t)
				cat := c.tb.Catalog
				c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Allow", "POST")
					w.Header().Set("WWW-Authenticate", `Cookie realm="archive"`)
					cat.WriteError(w, r, &httpwire.Error{Code: httpwire.CodeInternalError, Message: "failed"})
				}))
				return c.mustBuild(t)
			}, request: session(http.MethodPost, "/api/archive/export", ""),
			status: http.StatusInternalServerError, body: bodyHolds(`"internal_error"`),
			fields: with(stamped(refusal), map[string]string{"Allow": "POST", "WWW-Authenticate": `Cookie realm="archive"`}),
		},
	}
}

// with is a copy of base with more set over it.
func with(base, more map[string]string) map[string]string {
	out := maps.Clone(base)
	maps.Copy(out, more)
	return out
}

// Every write path owns the fields it writes, and the entry points where
// httpwire takes an answer over (ServeHTTP, WriteError outside an API, a
// listener responder) own its framing: whatever a middleware in front left
// on each of them under its canonical or its lowercase key, as a header, a
// trailer or a Trailer declaration, the answer a client reads carries each
// field once with the path's value, or none, carries no trailer and no
// Trailer declaration at all, and is framed once by its own body; a replay
// round runs no handler.
func TestEveryWritePathOwnsItsFields(t *testing.T) {
	spellings := map[string]func(string) string{"canonical": http.CanonicalHeaderKey, "lowercase": strings.ToLower}
	for name, p := range answerPaths() {
		for spelling, spell := range spellings {
			t.Run(name+", "+spelling, func(t *testing.T) {
				srv := httptest.NewServer(gateHandler(inheriting(p.serve(t), spell, slices.Sorted(maps.Keys(p.fields)))))
				t.Cleanup(srv.Close)
				for round := range max(p.rounds, 1) {
					checkPathAnswer(t, round, p, srv)
				}
				if p.runs != nil && p.runs() != 1 {
					t.Errorf("the handler ran %d times over %d rounds, want once", p.runs(), max(p.rounds, 1))
				}
			})
		}
	}
}

func checkPathAnswer(t *testing.T, round int, p answerPath, srv *httptest.Server) {
	t.Helper()
	r := p.request(t)
	raw := sendRaw(t, srv, r, p.http10)
	head, _, _ := strings.Cut(raw, "\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(strings.NewReader(raw)), r)
	if err != nil {
		t.Fatalf("round %d: a client refused the answer %q: %v", round, raw, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != p.status || !p.body(string(body)) {
		t.Errorf("round %d: a client read %d %q, %v from\n%s\nwant %d and the path's body", round, resp.StatusCode, body, err, raw, p.status)
	}
	framing := slices.Concat(wireFields(head, "Content-Length"), wireFields(head, "Transfer-Encoding"))
	if bad := misframed(head); p.status == http.StatusNoContent && framing != nil || p.status != http.StatusNoContent && bad != "" {
		t.Errorf("round %d: answered\n%s\nwant it framed once (a 204 by neither field): %s", round, head, bad)
	}
	if decl := wireFields(head, "Trailer"); decl != nil || len(resp.Trailer) != 0 {
		t.Errorf("round %d: answered the declaration %q and the trailers %q, want neither", round, decl, resp.Trailer)
	}
	fields := maps.Clone(p.fields)
	if p.exact != nil {
		maps.Copy(fields, p.exact(t))
	}
	for f, want := range fields {
		got := wireFields(head, f)
		var ok bool
		switch want {
		case once:
			ok = len(got) == 1 && got[0] != "" && got[0] != stale(f)
		case maybe:
			ok = len(got) == 0 || len(got) == 1 && got[0] != stale(f)
		case "":
			ok = got == nil
		default:
			ok = slices.Equal(got, []string{want})
		}
		if !ok {
			t.Errorf("round %d: %s went out as %q, want %q", round, f, got, strings.TrimPrefix(want, "\x00"))
		}
	}
}

// sendRaw is all srv sends r, written as a client writes it, as HTTP/1.0
// when http10.
func sendRaw(t *testing.T, srv *httptest.Server, r *http.Request, http10 bool) string {
	t.Helper()
	if !http10 {
		return rawAnswer(t, srv, r)
	}
	var b bytes.Buffer
	if err := r.Write(&b); err != nil {
		t.Fatal(err)
	}
	line, rest, _ := strings.Cut(b.String(), "\r\n")
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, strings.Replace(line, "HTTP/1.1", "HTTP/1.0", 1)+"\r\n"+rest); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
