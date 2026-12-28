package storetest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/sqlitestore"
)

// Queries compiles every SQL statement in the Go files of these folders against
// the tables of db, without running one, and reports each that SQLite refuses: a
// table or a column that is not there, or a mistake in the SQL. A statement is a
// constant text of that shape, joined from the package's own constants too. It
// finds no text that code puts together, by fmt or from a variable: hand that to
// [Compile]. Test files and the SQL of a [sqlitestore.Step] are left out, since
// an old step is right for the tables of its time. It fails where a folder holds
// no statement at all.
//
// It also refuses "or replace": that deletes the row that is in the way, with
// everything that hangs on it. Write "on conflict do update" instead.
func Queries(t testing.TB, db *sqlitestore.DB, folders ...string) {
	t.Helper()
	for _, dir := range folders {
		found, err := statementsIn(dir)
		if err != nil {
			t.Errorf("storetest: read %s: %v", dir, err)
			continue
		}
		if len(found) == 0 {
			t.Errorf("storetest: no SQL statement in %s", dir)
		}
		for _, s := range found {
			if err := compile(t.Context(), db, s.sql); err != nil {
				t.Errorf("%s: %v\n%s", s.at, err, s.sql)
			}
		}
	}
}

// Compile is [Queries] for statements the test names itself.
func Compile(t testing.TB, db *sqlitestore.DB, statements ...string) {
	t.Helper()
	for _, s := range statements {
		if err := compile(t.Context(), db, s); err != nil {
			t.Errorf("storetest: %v\n%s", err, s)
		}
	}
}

// NoScan reports a statement that walks through all of a table or of one of its
// indexes, in a trigger of the app too. Use it for the tables that grow. An
// empty table does for the test, since SQLite plans the same for it. Give the
// arguments where the plan hangs on them, as with like or an index on some rows
// only; the others are NULL. A walk that a limit ends early is reported as well,
// so leave such a statement out.
func NoScan(t testing.TB, db *sqlitestore.DB, table, statement string, args ...any) {
	t.Helper()
	program, err := explain(t.Context(), db, statement, args)
	var pages []string
	if err == nil {
		err = db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
			pages, err = texts(ctx, tx, "select rootpage from sqlite_schema where tbl_name = ? collate nocase and rootpage > 0", table)
			return err
		})
	}
	if err == nil && len(pages) == 0 {
		err = errors.New("there is no table " + table)
	}
	if err != nil {
		t.Errorf("storetest: %v\n%s", err, statement)
		return
	}
	open := map[string]bool{} // the cursors on the table
	for _, op := range program {
		switch op.code {
		case "Init": // the program of a trigger numbers its cursors anew
			clear(open)
		case "OpenRead", "OpenWrite", "ReopenIdx":
			open[op.p1] = op.p3 == "0" && slices.Contains(pages, op.p2)
		case "Rewind", "Last", "Count": // from the first row on, from the last one back
			if open[op.p1] {
				t.Errorf("storetest: a statement walks through all of %s\n%s", table, statement)
				return
			}
		}
	}
}

func compile(ctx context.Context, db *sqlitestore.DB, text string) error {
	for _, s := range split(text) {
		if replaces.MatchString(masked(s)) {
			return errors.New("it replaces a row, which deletes what hangs on it: use on conflict do update")
		}
		if _, err := explain(ctx, db, s, nil); err != nil {
			return err
		}
	}
	return nil
}

type op struct{ code, p1, p2, p3 string }

// missing is how the driver says that a statement SQLite has compiled still
// lacks a value: "missing argument with index 2", `missing named argument "id"`.
// A place with a number, ?2, is called a named one.
var missing = regexp.MustCompile(`(?m)^missing (?:argument with index \d+|named argument "(?:\d+|(.+))")$`)

// explain returns SQLite's program for one statement, with NULL for every value
// that args lacks. What the driver misses again although it was added, such as
// ":1", is an error.
func explain(ctx context.Context, db *sqlitestore.DB, statement string, args []any) (program []op, err error) {
	last := ""
	for {
		err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
			program, err = sqlitestore.All(ctx, tx, func(r *sql.Rows) (o op, err error) {
				var skip any
				err = r.Scan(&skip, &o.code, &o.p1, &o.p2, &o.p3, &skip, &skip, &skip)
				return o, err
			}, "explain "+statement, args...)
			return err
		})
		if err == nil {
			return program, nil
		}
		m := missing.FindStringSubmatch(err.Error())
		if len(m) == 0 || m[0] == last {
			return nil, err
		}
		last = m[0]
		if m[1] == "" {
			args = append(args, nil)
		} else {
			args = append(args, sql.Named(m[1], nil))
		}
	}
}

type statement struct{ at, sql string }

// statementsIn are the SQL texts in the Go files of dir, each once, where it
// stands and not where it is used.
func statementsIn(dir string) (found []statement, err error) {
	set := token.NewFileSet()
	files, err := parse(set, dir)
	if err != nil {
		return nil, err
	}
	// The type check works out the package's constants. What it says about the
	// packages it does not load is of no interest.
	info := types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
	conf := types.Config{Error: func(error) {}, Importer: noImports{}}
	_, _ = conf.Check(dir, set, files, &info)
	seen := map[string]bool{}
	note := func(e ast.Expr, s string) {
		if seen[s] || !isStatement.MatchString(masked(s)) {
			return
		}
		seen[s] = true
		at := set.Position(e.Pos())
		found = append(found, statement{at: fmt.Sprintf("%s:%d", filepath.Base(at.Filename), at.Line), sql: s})
	}
	for _, file := range files {
		ast.Inspect(file, func(n ast.Node) bool {
			e, ok := n.(ast.Expr)
			if !ok {
				return !putTogether(n)
			}
			if v := info.Types[e].Value; v != nil && v.Kind() == constant.String {
				note(e, constant.StringVal(v))
				return false
			}
			return !putTogether(n)
		})
	}
	return found, nil
}

// parse reads the Go files of dir, test files left out.
func parse(set *token.FileSet, dir string) ([]*ast.File, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	names = slices.DeleteFunc(names, func(n string) bool { return strings.HasSuffix(n, "_test.go") })
	if len(names) == 0 {
		return nil, fs.ErrNotExist
	}
	files := make([]*ast.File, len(names))
	for i, name := range names {
		if files[i], err = parser.ParseFile(set, name, nil, parser.SkipObjectResolution); err != nil {
			return nil, err
		}
	}
	return files, nil
}

type noImports struct{}

func (noImports) Import(string) (*types.Package, error) { return nil, errors.New("not loaded") }

// putTogether reports a node whose texts are pieces, or no statement for the
// tables of today.
func putTogether(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.BinaryExpr:
		return n.Op == token.ADD
	case *ast.KeyValueExpr:
		key, ok := n.Key.(*ast.Ident)
		return ok && key.Name == "SQL"
	case *ast.CallExpr:
		if f, ok := n.Fun.(*ast.SelectorExpr); ok {
			pkg, ok := f.X.(*ast.Ident)
			return ok && slices.Contains([]string{"fmt", "errors", "slog", "log"}, pkg.Name)
		}
	}
	return false
}
