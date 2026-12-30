package storetest

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/sqlitestore"
	_ "modernc.org/sqlite" // the driver of the copy in memory
)

// Rules reports each table of a file that breaks a rule no start checks. The
// parts are the file's own, the libraries first and the app last.
//
//   - Every table is STRICT, or SQLite stores a text in a number's column.
//   - The tables of a library begin with the name of its part.
//   - A key column named id is AUTOINCREMENT, or SQLite gives the number of a
//     deleted row to a new one.
//   - A search table keeps its text in a table (content='notes'), or the file
//     holds every text twice.
func Rules(t testing.TB, parts ...sqlitestore.Part) {
	t.Helper()
	var known []string
	for i, p := range parts {
		s := lookAt(t, DB(t, parts[:i+1]...))
		for _, name := range s.tables(t) {
			if slices.Contains(known, name) {
				continue
			}
			known = append(known, name)
			if i < len(parts)-1 && name != p.Name && !strings.HasPrefix(name, p.Name+"_") {
				t.Errorf("storetest: the table %s of the part %s does not begin with its name", name, p.Name)
			}
		}
		if i == len(parts)-1 {
			s.rules(t)
		}
	}
}

// Schema compares the tables, indexes, views and triggers of db with the text in
// file, so that a change of them is seen where the code is read. Run the tests
// with UPDATE_GOLDEN=1 to write the file.
func Schema(t testing.TB, db *sqlitestore.DB, file string) {
	t.Helper()
	var out strings.Builder
	for _, o := range lookAt(t, db).things {
		out.WriteString(o.text + ";\n")
	}
	golden(t, file, []byte(out.String()))
}

// Rows compares the rows of these tables with the text in file, one line for
// each. After [Folder] it shows what an update makes of the rows of the last
// release. Run the tests with UPDATE_GOLDEN=1 to write the file.
func Rows(t testing.TB, db *sqlitestore.DB, file string, tables ...string) {
	t.Helper()
	var out bytes.Buffer
	err := db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		for _, table := range tables {
			fmt.Fprintf(&out, "# %s\n", table)
			lines, err := sqlitestore.All(ctx, tx, line, "select * from "+quote(table))
			if err != nil {
				return err
			}
			slices.Sort(lines)
			for _, l := range lines {
				out.WriteString(l + "\n")
			}
		}
		return nil
	})
	if err != nil {
		t.Errorf("storetest: read the rows: %v", err)
		return
	}
	golden(t, file, out.Bytes())
}

// line is a row as column=value, each kind of value written in its own way: 1,
// 1.0, "1", x'31', NULL.
func line(r *sql.Rows) (string, error) {
	names, err := r.Columns()
	if err != nil {
		return "", err
	}
	values, at := make([]any, len(names)), make([]any, len(names))
	for i := range values {
		at[i] = &values[i]
	}
	if err := r.Scan(at...); err != nil {
		return "", err
	}
	cells := make([]string, len(names))
	for i, v := range values {
		s := fmt.Sprint(v)
		switch v := v.(type) {
		case nil:
			s = "NULL"
		case []byte:
			s = fmt.Sprintf("x'%x'", v)
		case string:
			s = strconv.Quote(v)
		case float64:
			if s = strconv.FormatFloat(v, 'g', -1, 64); !strings.ContainsAny(s, ".eIN") {
				s += ".0"
			}
		}
		cells[i] = names[i] + "=" + s
	}
	return strings.Join(cells, " "), nil
}

func golden(t testing.TB, file string, got []byte) {
	t.Helper()
	const how = "run the test with UPDATE_GOLDEN=1 to write it, and read the change"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, got, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file) // #nosec G304 -- the test names its own golden file
	if err != nil {
		t.Errorf("storetest: %v; %s", err, how)
		return
	}
	if !bytes.Equal(got, want) {
		t.Errorf("storetest: %s differs; %s\ngot:\n%s\nwant:\n%s", file, how, got, want)
	}
}

type thing struct{ kind, name, text string }

// look is what a file holds, and an empty copy of it in memory, where SQLite
// answers questions the store's own reads may not ask.
type look struct {
	things []thing // without what SQLite and the store make for themselves
	copy   *sql.DB
}

func lookAt(t testing.TB, db *sqlitestore.DB) (s look) {
	t.Helper()
	var all []thing
	err := db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		// Search tables first: making one makes its own tables too, which the
		// file lists as if they were the app's.
		all, err = sqlitestore.All(ctx, tx, func(r *sql.Rows) (o thing, err error) {
			err = r.Scan(&o.kind, &o.name, &o.text)
			return o, err
		}, `select type, name, sql from sqlite_schema
			where sql is not null and name not like 'sqlite\_%' escape '\' and name not like 'sqlitestore\_%' escape '\'
			order by sql like 'create virtual%' desc, type = 'table' desc, type = 'view' desc, type, name`)
		return err
	})
	if err != nil {
		t.Fatalf("storetest: read the tables: %v", err)
	}
	if s.copy, err = sql.Open("sqlite", ":memory:"); err != nil {
		t.Fatalf("storetest: open a copy in memory: %v", err)
	}
	s.copy.SetMaxOpenConns(1) // each connection has a memory of its own
	t.Cleanup(func() { _ = s.copy.Close() })
	for _, o := range all {
		if made := s.ask(t, "select 1 from sqlite_schema where name = ?", o.name); len(made) > 0 {
			continue
		}
		if _, err := s.copy.ExecContext(t.Context(), o.text); err != nil {
			t.Fatalf("storetest: make %s in memory: %v", o.name, err)
		}
		s.things = append(s.things, o)
	}
	return s
}

// ask returns the first column of a query on the copy.
func (s look) ask(t testing.TB, query string, args ...any) []string {
	t.Helper()
	all, err := texts(t.Context(), s.copy, query, args...)
	if err != nil {
		t.Fatalf("storetest: ask about the tables: %v", err)
	}
	return all
}

func (s look) tables(t testing.TB) []string {
	t.Helper()
	return s.ask(t, "select name from pragma_table_list where schema = 'main' and type in ('table', 'virtual') and name not like 'sqlite\\_%' escape '\\' order by name")
}

var (
	ownText  = regexp.MustCompile(`(?i)\bcontent\s*=\s*(''|""|['"]?\w)`)
	countsOn = regexp.MustCompile(`(?i)\bautoincrement\b`)
	isSearch = regexp.MustCompile(`(?i)\busing\s+fts5\b`)
)

func (s look) rules(t testing.TB) {
	t.Helper()
	for _, name := range s.ask(t, "select name from pragma_table_list where schema = 'main' and type = 'table' and not strict and name not like 'sqlite\\_%' escape '\\'") {
		t.Errorf("storetest: the table %s is not strict", name)
	}
	// One INTEGER key named id: a number of our own, not another service's. A
	// table without rowid gives no numbers.
	numbered := s.ask(t, `select l.name from pragma_table_list l, pragma_table_info(l.name) c
		where l.schema = 'main' and l.type = 'table' and not l.wr and c.pk > 0
		group by l.name having count(*) = 1 and lower(max(c.name)) = 'id' and upper(max(c.type)) = 'INTEGER'`)
	for _, o := range s.things {
		if slices.Contains(numbered, o.name) && !countsOn.MatchString(masked(o.text)) {
			t.Errorf("storetest: %s.id is not autoincrement, so a new row can get the number of a deleted one", o.name)
		}
		if isSearch.MatchString(o.text) && !ownText.MatchString(o.text) {
			t.Errorf("storetest: the search table %s keeps its own text: name the table that has it, content='notes'", o.name)
		}
	}
}

func texts(ctx context.Context, q sqlitestore.Queryer, query string, args ...any) ([]string, error) {
	return sqlitestore.All(ctx, q, func(r *sql.Rows) (s string, err error) { err = r.Scan(&s); return s, err }, query, args...)
}

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
