package unpack

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestErrorsAreBuiltFromConstants holds every error text the module builds to a constant. In each package's non-test
// files fmt, log and log/slog are not imported, and errors.New and the xz and zstd corrupt literals' what take a
// string literal. The canary tests check the chains.
func TestErrorsAreBuiltFromConstants(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	for _, dir := range []string{".", "xz", "zstd", filepath.Join("internal", "ingress")} {
		names, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(names) == 0 {
			t.Fatalf("no Go files in %s: %v", dir, err)
		}
		for _, name := range names {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range f.Imports {
				if p, _ := strconv.Unquote(imp.Path.Value); p == "fmt" || p == "log" || p == "log/slog" {
					t.Errorf("%s imports %s", name, p)
				}
			}
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if isCall(n, "errors", "New") {
						if len(n.Args) != 1 || !isString(n.Args[0]) {
							t.Errorf("%s: %s takes a non-literal", fset.Position(n.Pos()), render(n.Fun))
						}
					}
				case *ast.CompositeLit:
					if isIdent(n.Type, "corrupt") {
						for _, e := range n.Elts {
							if kv, ok := e.(*ast.KeyValueExpr); ok && isIdent(kv.Key, "what") && !isString(kv.Value) {
								t.Errorf("%s: corrupt.what is not a string literal", fset.Position(kv.Pos()))
							}
						}
					}
				}
				return true
			})
		}
	}
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

func isCall(c *ast.CallExpr, pkg, fn string) bool {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	return ok && isIdent(sel.X, pkg) && sel.Sel.Name == fn
}

func isString(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	return ok && lit.Kind == token.STRING
}

func render(e ast.Expr) string {
	if sel, ok := e.(*ast.SelectorExpr); ok {
		return render(sel.X) + "." + sel.Sel.Name
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return "a call"
}

// TestRefusal_DropsTheError pins the projection: the context's error wins, then a decoder's dictionary refusal
// rebuilt with the maxDict it was given, and anything else is a corrupt stream that keeps nothing of err, another
// *LimitError a decoder or source built included.
func TestRefusal_DropsTheError(t *testing.T) {
	t.Parallel()
	var cancelled error
	s := &stream{ctxErr: func() error { return cancelled }, f: Xz, maxDict: 4096}
	for name, err := range map[string]error{
		"foreign":         errors.Join(errors.New("decoder at /secret/path"), &LimitError{Limit: MaxDict, At: 9}),
		"another limit":   &LimitError{Limit: MaxBytes, At: 9},
		"a typed nil":     (*LimitError)(nil),
		"a wrapped limit": fmt.Errorf("x: %w", &LimitError{Limit: MaxDict, At: 9}),
	} {
		if got := s.refusal(err); got != corrupt(Xz) || errors.Unwrap(got) != nil { //nolint:errorlint // the package's own value
			t.Errorf("%s: refusal = %#v, want a corrupt xz stream with no cause", name, got)
		}
	}
	if got := s.refusal(&LimitError{Limit: MaxDict, At: 9}); !isLimit(got, MaxDict, 4096) {
		t.Errorf("refusal = %#v, want *LimitError{MaxDict, 4096}", got)
	}
	if got := s.refusal(nil); got != nil {
		t.Errorf("refusal(nil) = %v, want nil", got)
	}
	cancelled = context.Canceled
	if got := s.refusal(errors.New("x")); got != context.Canceled { //nolint:errorlint // the context's own value
		t.Errorf("refusal = %v, want context.Canceled", got)
	}
}

func TestLimit_String(t *testing.T) {
	t.Parallel()
	for l, want := range map[Limit]string{0: "unknown", MaxBytes: "max_bytes", MaxDict: "max_dict", MaxDict + 1: "unknown", 255: "unknown"} {
		if got := l.String(); got != want {
			t.Errorf("Limit(%d).String() = %q, want %q", uint8(l), got, want)
		}
	}
}
