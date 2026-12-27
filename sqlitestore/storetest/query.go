package storetest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/sqlitestore"
)

// Queries compiles every SQL statement in the Go files of these folders against
// the tables of db, without running one, and reports each that SQLite refuses: a
// table or a column that is not there, or a mistake in the SQL. A statement is a
// constant text that begins with select, insert, update, delete, replace or
// with; one that the code puts together from pieces is not found, so hand it to
// [Compile]. Test files are left out. It fails where a folder holds no statement
// at all.
//
// It also refuses "or replace": that deletes the row that is in the way, with
// everything that hangs on it. Write "on conflict do update" instead.
func Queries(t testing.TB, db *sqlitestore.DB, folders ...string) {
	t.Helper()
	for _, dir := range folders {
		found, err := statements(dir)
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

// NoScan reports a statement that would read one of these tables from end to
// end, by SQLite's own plan for it. Name the tables that grow. The plan does not
// know how many rows there are, so an empty table does for the test.
func NoScan(t testing.TB, db *sqlitestore.DB, statement string, tables ...string) {
	t.Helper()
	plan, err := explain(t.Context(), db, "explain query plan ", statement)
	if err != nil {
		t.Errorf("storetest: the plan of a statement: %v\n%s", err, statement)
		return
	}
	for _, step := range plan {
		for _, table := range tables {
			// "SCAN notes" reads all rows, "SCAN notes USING INDEX i" all of an index.
			if rest, ok := strings.CutPrefix(step, "SCAN "+table); ok && (rest == "" || rest[0] == ' ') {
				t.Errorf("storetest: a statement reads all of %s: %s\n%s", table, step, statement)
			}
		}
	}
}

var (
	isStatement = regexp.MustCompile(`(?is)^\s*(select|insert|update|delete|replace|with)\s`)
	replaces    = regexp.MustCompile(`(?is)^\s*replace\s|\bor\s+replace\b`)
)

func compile(ctx context.Context, db *sqlitestore.DB, statement string) error {
	if replaces.MatchString(statement) {
		return errors.New("it replaces a row, which deletes what hangs on it: use on conflict do update")
	}
	_, err := explain(ctx, db, "explain ", statement)
	return err
}

// missing is how the driver says that a statement SQLite has compiled still
// lacks a value: "missing argument with index 2", `missing named argument "id"`.
// A place with a number, ?2, is called a named one.
var missing = regexp.MustCompile(`(?m)^missing (?:argument with index \d+|named argument "(?:\d+|(.+))")$`)

// explain returns the last column of what SQLite says about a statement, with
// NULL for every value the statement asks for.
func explain(ctx context.Context, db *sqlitestore.DB, how, statement string) (lines []string, err error) {
	var args []any
	for {
		err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
			lines, err = sqlitestore.All(ctx, tx, lastColumn, how+statement, args...)
			return err
		})
		if err == nil {
			return lines, nil
		}
		m := missing.FindStringSubmatch(err.Error())
		switch {
		case m == nil:
			return nil, err
		case m[1] == "":
			args = append(args, nil)
		default:
			args = append(args, sql.Named(m[1], nil))
		}
	}
}

func lastColumn(r *sql.Rows) (string, error) {
	names, err := r.Columns()
	if err != nil {
		return "", err
	}
	all := make([]any, len(names))
	for i := range all {
		all[i] = new(any)
	}
	var last sql.NullString
	all[len(all)-1] = &last
	err = r.Scan(all...)
	return last.String, err
}

type statement struct{ at, sql string }

// statements are the SQL texts in the Go files of dir.
func statements(dir string) ([]statement, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fs.ErrNotExist
	}
	var found []statement
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		more, err := statementsIn(name)
		if err != nil {
			return nil, err
		}
		found = append(found, more...)
	}
	return found, nil
}

func statementsIn(name string) (found []statement, err error) {
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, name, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	ast.Inspect(file, func(n ast.Node) bool {
		e, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		text, ok := constant(e)
		if ok && isStatement.MatchString(text) {
			found = append(found, statement{at: fmt.Sprintf("%s:%d", filepath.Base(name), files.Position(e.Pos()).Line), sql: text})
		}
		return !ok // the pieces of a text are not statements of their own
	})
	return found, nil
}

// constant is the text of a string literal, or of several joined with +.
func constant(e ast.Expr) (string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(e.Value)
		return s, err == nil
	case *ast.ParenExpr:
		return constant(e.X)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		a, ok := constant(e.X)
		if !ok {
			return "", false
		}
		b, ok := constant(e.Y)
		return a + b, ok
	}
	return "", false
}
