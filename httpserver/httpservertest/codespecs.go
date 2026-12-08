// Package httpservertest holds the test helpers for code built on httpserver.
// It sits apart from httpserver so that package imports no testing.
package httpservertest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

var (
	// Derived from the types themselves, so a module path, a package or a
	// major-version change cannot leave a match silently false.
	codePkgPath = reflect.TypeFor[errcode.Code]().PkgPath()
	codeName    = reflect.TypeFor[errcode.Code]().Name()

	// httpserver's own path, for the root-writer check.
	httpserverPath = reflect.TypeFor[httpserver.ErrorResponse]().PkgPath()
)

// rootWriters are the httpserver functions that write the codes they are
// given.
var rootWriters = map[string]bool{"WriteError": true, "NewErrorResponse": true}

// CheckCodeSpecs fails t unless specs holds exactly the codes the package in
// dir writes, naming each missing from specs and each key nothing writes. It
// type-checks dir's non-test files as go build selects them, so the package
// must compile. A code is a string constant expression passed as an
// errcode.Code argument to WriteError, NewErrorResponse, a function the
// package declares or a func value, or set in an errcode.Code field of any
// struct literal, or listed in an errcode.Code slice or array a struct field
// holds; another package's functions do not write, and neither does a map key.
//
// It also checks that a code is answered with one status, failing t for each
// call writing a constant code with a constant status other than its Spec
// Status. The status is the argument for the callee's int parameter right
// before its errcode.Code parameter, as in WriteError's
// (w, r, status, code, msg); a callee shaped otherwise, a non-constant status
// and a code set in a struct literal are not status-checked.
//
// The errcode and httpserver types it looks for are the ones this package was
// built with, so a code reaching dir through another major of either module is
// a different type and is not seen as written. The failure for a key no writer
// answers names that cause too, since such a code looks exactly like a code
// nothing writes.
func CheckCodeSpecs(t testing.TB, dir string, specs map[errcode.Code]errcode.Spec) {
	t.Helper()
	scan, err := scanCodes(t.Context(), dir)
	if err != nil {
		t.Fatalf("CheckCodeSpecs: %v", err)
	}
	written := scan.written
	for _, w := range scan.statuses {
		if spec, ok := specs[w.code]; ok && spec.Status != w.status {
			t.Errorf("%s writes code %q with status %d, but its errcode.Spec Status is %d", w.at, w.code, w.status, spec.Status)
		}
	}
	for _, code := range slices.Sorted(maps.Keys(written)) {
		if _, ok := specs[code]; !ok {
			t.Errorf("%s writes code %q, which CodeSpecs does not hold", written[code], code)
		}
	}
	for _, code := range slices.Sorted(maps.Keys(specs)) {
		if _, ok := written[code]; !ok {
			t.Errorf("CodeSpecs holds %q, which no writer in %s answers, either because nothing writes it or because a dependency pinned to another major of errcode or httpserver writes it as a code type this check does not match", code, dir)
		}
	}
}

// codeScan holds one type-checked package and the codes found in it so far.
type codeScan struct {
	fset     *token.FileSet
	info     *types.Info
	pkg      *types.Package
	written  map[errcode.Code]string
	statuses []statusWrite
}

// statusWrite is one call writing a constant code with a constant status.
type statusWrite struct {
	code   errcode.Code
	at     string
	status int
}

// scanCodes type-checks the package in dir and records each code its
// non-test files write, with the position of its first occurrence, and the
// constant statuses they write codes with.
func scanCodes(ctx context.Context, dir string) (*codeScan, error) {
	listed, err := listPackage(ctx, dir)
	if err != nil {
		return nil, err
	}
	s := &codeScan{
		fset:    token.NewFileSet(),
		info:    &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}},
		written: make(map[errcode.Code]string),
	}
	files := make([]*ast.File, 0, len(listed.root.GoFiles))
	for _, name := range listed.root.GoFiles {
		f, perr := parser.ParseFile(s.fset, filepath.Join(listed.root.Dir, name), nil, parser.SkipObjectResolution)
		if perr != nil {
			return nil, perr
		}
		files = append(files, f)
	}
	conf := types.Config{
		Importer: importer.ForCompiler(s.fset, "gc", listed.lookup),
		Sizes:    types.SizesFor("gc", runtime.GOARCH),
	}
	if s.pkg, err = conf.Check(listed.root.ImportPath, s.fset, files, s.info); err != nil {
		return nil, fmt.Errorf("type-check %s: %w", dir, err)
	}
	for _, f := range files {
		ast.Inspect(f, s.visit)
	}
	return s, nil
}

// listedPackage is what go list reports of one package.
type listedPackage struct {
	Error      *struct{ Err string }
	ImportMap  map[string]string
	ImportPath string
	Dir        string
	Export     string
	GoFiles    []string
	CgoFiles   []string
	DepOnly    bool
}

// listing is the package in a directory and the export data of everything it
// imports.
type listing struct {
	exports map[string]string // import path: export data file
	root    listedPackage
}

// listPackage runs go list in dir for its package and the export data of its
// dependencies, which go list builds through the build cache.
func listPackage(ctx context.Context, dir string) (*listing, error) {
	cmd := exec.CommandContext(ctx, "go", "list", "-deps", "-export", "-e", "-json=ImportPath,Dir,GoFiles,CgoFiles,Export,ImportMap,Error,DepOnly", ".")
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list in %s: %w: %s", dir, err, bytes.TrimSpace(stderr.Bytes()))
	}
	l := &listing{exports: make(map[string]string)}
	found := false
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var p listedPackage
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("go list in %s: %w", dir, err)
		}
		if p.DepOnly {
			l.exports[p.ImportPath] = p.Export
			continue
		}
		l.root, found = p, true
	}
	switch {
	case !found:
		return nil, fmt.Errorf("go list names no package in %s", dir)
	case l.root.Error != nil:
		return nil, fmt.Errorf("go list in %s: %s", dir, l.root.Error.Err)
	case len(l.root.CgoFiles) > 0:
		return nil, fmt.Errorf("%s uses cgo, which CheckCodeSpecs cannot type-check", dir)
	case len(l.root.GoFiles) == 0:
		return nil, fmt.Errorf("no non-test Go files in %s", dir)
	}
	return l, nil
}

// lookup opens the export data of the package path names, path as the
// package's source writes it.
func (l *listing) lookup(path string) (io.ReadCloser, error) {
	if mapped, ok := l.root.ImportMap[path]; ok {
		path = mapped
	}
	file := l.exports[path]
	if file == "" {
		return nil, fmt.Errorf("go list built no export data for %s", path)
	}
	return os.Open(file)
}

// visit records the codes a call or a composite literal writes.
func (s *codeScan) visit(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.CallExpr:
		s.collectCall(n)
	case *ast.CompositeLit:
		s.collectFields(n)
	}
	return true
}

// collectCall records each constant passed as an errcode.Code argument of call
// when its callee writes codes, and the constant status passed beside it.
func (s *codeScan) collectCall(call *ast.CallExpr) {
	if tv := s.info.Types[call.Fun]; tv.IsType() || tv.IsBuiltin() || !s.writer(call.Fun) {
		return
	}
	sig, ok := s.info.TypeOf(call.Fun).Underlying().(*types.Signature)
	if !ok {
		return
	}
	for i, arg := range call.Args {
		param, packed := paramOf(sig, i, call.Ellipsis.IsValid())
		if !isCode(param) {
			continue
		}
		s.record(arg)
		if !packed && i > 0 && isInt(sig.Params().At(i-1).Type()) {
			s.recordStatus(call.Args[i-1], arg)
		}
	}
}

// paramOf is the type argument i of a call through sig takes, nil past the
// parameters, and whether it is packed into a variadic slice.
func paramOf(sig *types.Signature, i int, spread bool) (types.Type, bool) {
	params := sig.Params()
	last := params.Len() - 1
	switch {
	case sig.Variadic() && i >= last && !spread:
		if slice, ok := params.At(last).Type().(*types.Slice); ok {
			return slice.Elem(), true
		}
		return nil, true
	case i <= last:
		return params.At(i).Type(), sig.Variadic() && i == last
	}
	return nil, false
}

// isInt reports whether t's underlying type is int.
func isInt(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Kind() == types.Int
}

// recordStatus keeps the status a call writes the code e names with, when
// both are constants.
func (s *codeScan) recordStatus(status, e ast.Expr) {
	sv, cv := s.info.Types[status].Value, s.info.Types[e].Value
	if sv == nil || cv == nil || sv.Kind() != constant.Int || cv.Kind() != constant.String {
		return
	}
	n, exact := constant.Int64Val(sv)
	if !exact {
		return
	}
	s.statuses = append(s.statuses, statusWrite{
		code: errcode.Code(constant.StringVal(cv)), status: int(n), at: s.fset.Position(e.Pos()).String(),
	})
}

// writer reports whether a call through fun writes the codes it is given: a
// root writer, a function or method the package declares, or a func value.
func (s *codeScan) writer(fun ast.Expr) bool {
	fun = ast.Unparen(fun)
	switch e := fun.(type) {
	case *ast.IndexExpr:
		fun = e.X
	case *ast.IndexListExpr:
		fun = e.X
	}
	var obj types.Object
	switch e := ast.Unparen(fun).(type) {
	case *ast.Ident:
		obj = s.info.Uses[e]
	case *ast.SelectorExpr:
		if sel, ok := s.info.Selections[e]; ok {
			obj = sel.Obj()
		} else {
			obj = s.info.Uses[e.Sel]
		}
	}
	f, ok := obj.(*types.Func)
	if !ok {
		return true
	}
	if f.Pkg() == s.pkg {
		return true
	}
	sig, _ := f.Type().(*types.Signature)
	return f.Pkg() != nil && f.Pkg().Path() == httpserverPath && rootWriters[f.Name()] && sig != nil && sig.Recv() == nil
}

// collectFields records the constants lit gives its errcode.Code fields, and
// the elements of an errcode.Code slice or array literal given to a field, in a
// struct of any package: a struct carries a code to the writer that answers
// it. A map literal's keys and a slice outside a struct are never codes
// written, since an app's spec map or code list would then hold itself.
func (s *codeScan) collectFields(lit *ast.CompositeLit) {
	st, ok := types.Unalias(s.info.TypeOf(lit)).Underlying().(*types.Struct)
	if !ok {
		return
	}
	for i, el := range lit.Elts {
		field, value := (*types.Var)(nil), el
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			key, ok := kv.Key.(*ast.Ident)
			if !ok {
				continue
			}
			field, value = fieldNamed(st, key.Name), kv.Value
		} else if i < st.NumFields() {
			field = st.Field(i)
		}
		switch {
		case field == nil:
		case isCode(field.Type()):
			s.record(value)
		case isCode(elemOf(field.Type())):
			s.recordElements(value)
		}
	}
}

// recordElements records each element of e when e is a slice or array
// composite literal.
func (s *codeScan) recordElements(e ast.Expr) {
	lit, ok := ast.Unparen(e).(*ast.CompositeLit)
	if !ok {
		return
	}
	for _, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			el = kv.Value
		}
		s.record(el)
	}
}

// elemOf is the element type of a slice or array type, else nil.
func elemOf(t types.Type) types.Type {
	switch u := types.Unalias(t).Underlying().(type) {
	case *types.Slice:
		return u.Elem()
	case *types.Array:
		return u.Elem()
	}
	return nil
}

func fieldNamed(st *types.Struct, name string) *types.Var {
	for f := range st.Fields() {
		if f.Name() == name {
			return f
		}
	}
	return nil
}

// isCode reports whether t is errcode.Code.
func isCode(t types.Type) bool {
	if t == nil {
		return false
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return false
	}
	obj := named.Obj()
	return obj.Name() == codeName && obj.Pkg() != nil && obj.Pkg().Path() == codePkgPath
}

// record adds the code e names when e is a constant of string value.
func (s *codeScan) record(e ast.Expr) {
	v := s.info.Types[e].Value
	if v == nil || v.Kind() != constant.String {
		return
	}
	c := errcode.Code(constant.StringVal(v))
	if _, seen := s.written[c]; !seen {
		s.written[c] = s.fset.Position(e.Pos()).String()
	}
}
