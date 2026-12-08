package sse

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpserver/v3/httpservertest"
)

func TestCodeSpecs_matchesSource(t *testing.T) {
	httpservertest.CheckCodeSpecs(t, ".", CodeSpecs())
}

func TestCodeSpecs_hubRefusals(t *testing.T) {
	specs := CodeSpecs()
	tests := []struct {
		code       errcode.Code
		wantStatus int
		wantNoEff  bool
	}{
		{code: "sse_unavailable", wantStatus: http.StatusServiceUnavailable, wantNoEff: true},
		{code: "streaming_unsupported", wantStatus: http.StatusInternalServerError, wantNoEff: false},
	}
	for _, tt := range tests {
		t.Run(string(tt.code), func(t *testing.T) {
			spec, ok := specs[tt.code]
			if !ok {
				t.Fatalf("CodeSpecs() has no %q", tt.code)
			}
			if spec.Status != tt.wantStatus || spec.NoEffect != tt.wantNoEff {
				t.Errorf("CodeSpecs()[%q] = status %d NoEffect %v, want %d %v", tt.code, spec.Status, spec.NoEffect, tt.wantStatus, tt.wantNoEff)
			}
			if spec.Remediation == "" {
				t.Errorf("CodeSpecs()[%q] has no remediation", tt.code)
			}
		})
	}
}

func TestCodeSpecs_returnsACopy(t *testing.T) {
	CodeSpecs()["sse_unavailable"] = errcode.Spec{}
	if CodeSpecs()["sse_unavailable"].Status != http.StatusServiceUnavailable {
		t.Error("a write to CodeSpecs()'s map reached the next call")
	}
}

// refusal is one call a recordingResponder saw.
type refusal struct {
	r      *http.Request
	code   errcode.Code
	status int
}

type recordingResponder struct{ calls []refusal }

func (rr *recordingResponder) respond(w http.ResponseWriter, r *http.Request, status int, code errcode.Code, _ string) {
	rr.calls = append(rr.calls, refusal{r: r, code: code, status: status})
	w.WriteHeader(status)
}

// hubRefusal makes h refuse one request with code, for each refusal a hub
// writes before a stream upgrades.
type hubRefusal struct {
	serve func(t *testing.T, h *Hub, r *http.Request) *httptest.ResponseRecorder
	code  errcode.Code
}

var quiet = WithLogger(slog.New(slog.DiscardHandler))

var hubRefusals = []hubRefusal{
	{code: "streaming_unsupported", serve: func(_ *testing.T, h *Hub, r *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.Serve(noFlush{rec}, r)
		return rec
	}},
	{code: "sse_unavailable", serve: func(t *testing.T, h *Hub, r *http.Request) *httptest.ResponseRecorder {
		if err := h.Shutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		h.Serve(rec, r)
		return rec
	}},
}

// noFlush hides the recorder's Flush, so Serve finds no http.Flusher.
type noFlush struct{ rec *httptest.ResponseRecorder }

func (n noFlush) Header() http.Header         { return n.rec.Header() }
func (n noFlush) Write(b []byte) (int, error) { return n.rec.Write(b) }
func (n noFlush) WriteHeader(code int)        { n.rec.WriteHeader(code) }

func TestWithErrors_hubRefusalsGoThroughTheResponder(t *testing.T) {
	for _, tt := range hubRefusals {
		t.Run(string(tt.code), func(t *testing.T) {
			var rr recordingResponder
			h := mustNew(t, quiet, WithErrors(rr.respond))
			r := httptest.NewRequest(http.MethodGet, "/events", http.NoBody)
			rec := tt.serve(t, h, r)
			want := []refusal{{r: r, code: tt.code, status: CodeSpecs()[tt.code].Status}}
			if !slices.Equal(rr.calls, want) {
				t.Fatalf("responder calls = %+v, want %+v", rr.calls, want)
			}
			if rec.Body.Len() != 0 {
				t.Errorf("body = %q, want only what the responder wrote", rec.Body)
			}
		})
	}
}

func TestWithErrors_absentOrNilAnswersWriteError(t *testing.T) {
	options := map[string][]Option{"absent": {quiet}, "nil": {quiet, WithErrors(nil)}}
	for _, tt := range hubRefusals {
		for name, opts := range options {
			t.Run(string(tt.code)+"_"+name, func(t *testing.T) {
				ctx := httpserver.WithRequestID(t.Context(), "req-1")
				r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/events", http.NoBody)
				got := tt.serve(t, mustNew(t, opts...), r)

				want := httptest.NewRecorder()
				httpserver.WriteError(want, r, got.Code, tt.code, wantMessage[tt.code])
				if got.Code != CodeSpecs()[tt.code].Status {
					t.Errorf("status = %d, want %d", got.Code, CodeSpecs()[tt.code].Status)
				}
				if got.Body.String() != want.Body.String() {
					t.Errorf("body = %s, want %s", got.Body, want.Body)
				}
				if got.Header().Get("Content-Type") != want.Header().Get("Content-Type") {
					t.Errorf("Content-Type = %q, want %q", got.Header().Get("Content-Type"), want.Header().Get("Content-Type"))
				}
			})
		}
	}
}

var wantMessage = map[errcode.Code]string{
	"streaming_unsupported": "streaming not supported",
	"sse_unavailable":       "sse unavailable",
}

func TestWithErrors_handlerRefusalsGoThroughTheResponder(t *testing.T) {
	var rr recordingResponder
	h := mustNew(t, quiet, withEpoch(testEpoch), WithErrors(rr.respond))
	scope, err := h.ScopeHandler(func(*http.Request, any) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	digest := mustDigestHandler(t, h, func(context.Context, []Held) ([]State, error) { return nil, nil })

	connect := httptest.NewRequest(http.MethodGet, "/events", http.NoBody)
	connect.Header.Set(scopeHeader, `[""]`)
	h.Serve(httptest.NewRecorder(), connect, WithRequestScope("p"))
	scopeGet := httptest.NewRequest(http.MethodGet, "/scope", http.NoBody)
	scope.ServeHTTP(httptest.NewRecorder(), scopeGet)
	digestGet := httptest.NewRequest(http.MethodGet, "/digest", http.NoBody)
	digest.ServeHTTP(httptest.NewRecorder(), digestGet)

	want := []refusal{
		{r: connect, code: "sse_scope", status: http.StatusBadRequest},
		{r: scopeGet, code: "scope_method", status: http.StatusMethodNotAllowed},
		{r: digestGet, code: "digest_method", status: http.StatusMethodNotAllowed},
	}
	if !slices.Equal(rr.calls, want) {
		t.Errorf("responder calls = %+v, want %+v", rr.calls, want)
	}
}

// Only the option and its default may name httpserver's envelope writers or
// net/http's Error, so every refusal a writer adds goes through the hub's responder.
func TestWithErrors_noWriterBypassesTheResponder(t *testing.T) {
	type writerPkg struct {
		name    string
		writers map[string]bool
	}
	banned := map[string]writerPkg{
		"github.com/cplieger/go/httpserver/v3": {name: "httpserver", writers: map[string]bool{"WriteError": true, "NewErrorResponse": true, "ErrorResponse": true}},
		"net/http":                             {name: "http", writers: map[string]bool{"Error": true}},
	}
	allowed := map[string]bool{"errors.go": true, "config.go": true}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || allowed[name] {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		qualifiers := map[string]writerPkg{}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			pkg, ok := banned[p]
			if !ok {
				continue
			}
			qualifier := pkg.name
			if imp.Name != nil {
				qualifier = imp.Name.Name
			}
			qualifiers[qualifier] = pkg
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			x, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			if pkg, ok := qualifiers[x.Name]; ok && pkg.writers[sel.Sel.Name] {
				t.Errorf("%s: %s.%s bypasses the hub's responder; write through h.cfg.errs", fset.Position(sel.Pos()), pkg.name, sel.Sel.Name)
			}
			return true
		})
	}
}

// An httpserver type in an exported signature ties every sse release to
// httpserver's major, so the exported surface of sse and its public packages
// names errcode and sse's own types instead.
func TestExportedSurface_namesNoHTTPServerType(t *testing.T) {
	const httpserverPath = "github.com/cplieger/go/httpserver/v3"
	fset := token.NewFileSet()
	for _, dir := range []string{".", "feedwire", "ssetest"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			qualifier := ""
			for _, imp := range f.Imports {
				if p, _ := strconv.Unquote(imp.Path.Value); p == httpserverPath {
					qualifier = "httpserver"
					if imp.Name != nil {
						qualifier = imp.Name.Name
					}
				}
			}
			if qualifier == "" {
				continue
			}
			for _, n := range exportedSignatures(f) {
				ast.Inspect(n, func(n ast.Node) bool {
					if sel, ok := n.(*ast.SelectorExpr); ok {
						if x, ok := sel.X.(*ast.Ident); ok && x.Name == qualifier {
							t.Errorf("%s: exported surface names httpserver.%s", fset.Position(sel.Pos()), sel.Sel.Name)
						}
					}
					return true
				})
			}
		}
	}
}

// exportedSignatures returns the type expressions a caller of f's exported
// identifiers sees: function and method signatures, type definitions, and
// the declared type of each exported var or const.
func exportedSignatures(f *ast.File) []ast.Node {
	var out []ast.Node
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Name.IsExported() && (d.Recv == nil || exportedReceiver(d.Recv)) {
				out = append(out, d.Type)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if s.Name.IsExported() {
						out = append(out, s.Type)
					}
				case *ast.ValueSpec:
					if s.Type != nil && slices.ContainsFunc(s.Names, (*ast.Ident).IsExported) {
						out = append(out, s.Type)
					}
				}
			}
		}
	}
	return out
}

func exportedReceiver(recv *ast.FieldList) bool {
	typ := recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if idx, ok := typ.(*ast.IndexExpr); ok {
		typ = idx.X
	}
	id, ok := typ.(*ast.Ident)
	return ok && id.IsExported()
}
