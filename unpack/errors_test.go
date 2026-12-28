package unpack

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// TestErrorsAreBuiltFromConstants holds every error text the module builds to a constant. In each package's non-test
// files fmt, log and log/slog are not imported, and errors.New, a reason conversion and the xz corrupt
// literals' what take a string literal. The canary tests check the chains.
func TestErrorsAreBuiltFromConstants(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	for _, dir := range []string{".", "xz", "rar", "internal/seal", "internal/process"} {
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
					if isCall(n, "errors", "New") || isIdent(n.Fun, "reason") {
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

// TestProject_DropsTheError pins the projection: the context's error wins, then the limit the budget raised, then the
// source's failure, and anything else is a corrupt stream that keeps nothing of err.
func TestProject_DropsTheError(t *testing.T) {
	t.Parallel()
	var cancelled error
	b := &budget{ctxErr: func() error { return cancelled }, lim: Limits{MaxBytes: 9}, f: Xz}
	foreign := errors.Join(errors.New("decoder at /secret/path"), &LimitError{Limit: MaxDict, At: 9})
	if err := b.project(foreign); err.Error() != "unpack: corrupt xz stream" || errors.Unwrap(err) != nil {
		t.Errorf("project = %#v, want a corrupt xz stream with no cause", err)
	}
	b.limit(MaxBytes, 9)
	b.limit(MaxDict, 1) // the first limit raised wins
	if err := b.project(foreign); !isLimit(err, MaxBytes, 9) {
		t.Errorf("project = %#v, want the raised *LimitError{MaxBytes, 9}", err)
	}
	b.fault, b.in = nil, &ingress{}
	b.in.failed.Store(true)
	if err := b.project(foreign); !errors.Is(err, ErrSource) {
		t.Errorf("project = %#v, want the source's failure, which the parser hid", err)
	}
	cancelled = context.Canceled
	if err := b.project(foreign); err != context.Canceled { //nolint:errorlint // the context's own value
		t.Errorf("project = %v, want context.Canceled", err)
	}
}

func TestLimit_String(t *testing.T) {
	t.Parallel()
	for l, want := range map[Limit]string{0: "unknown", MaxBytes: "max_bytes", MaxEntries: "max_entries", MaxEntryBytes: "max_entry_bytes", MaxDict: "max_dict", MaxDict + 1: "unknown", 255: "unknown"} {
		if got := l.String(); got != want {
			t.Errorf("Limit(%d).String() = %q, want %q", uint8(l), got, want)
		}
	}
}

// TestDestFailed_KeepsOnlyTheErrno pins the reduction of a destination error: the errno survives for errors.Is,
// the *fs.PathError and its path do not.
func TestDestFailed_KeepsOnlyTheErrno(t *testing.T) {
	t.Parallel()
	err := destFailed(4, &fs.PathError{Op: "openat", Path: "SECRET/name", Err: syscall.EEXIST})
	if !errors.Is(err, fs.ErrExist) || !errors.Is(err, syscall.EEXIST) {
		t.Errorf("destFailed = %v, want EEXIST reachable", err)
	}
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		t.Error("destFailed kept the *fs.PathError")
	}
	if _, ok := errors.AsType[*os.LinkError](destFailed(4, &os.LinkError{Op: "link", Old: "a", New: "b", Err: syscall.EEXIST})); ok {
		t.Error("destFailed kept the *os.LinkError")
	}
	if got, want := err.Error(), "unpack: entry 4: "+syscall.EEXIST.Error(); got != want || strings.Contains(got, "SECRET") {
		t.Errorf("destFailed = %q, want %q", got, want)
	}
}
