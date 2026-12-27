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
	"strings"
	"testing"

	"github.com/cplieger/go/sqlitestore"
	_ "modernc.org/sqlite" // the driver of the copy that Rules looks at
)

// Rules reports each table of a file that breaks a rule no start checks. The
// parts are the file's own, the libraries first and the app last.
//
//   - Every table is STRICT, or SQLite stores a text in a number's column.
//   - The tables of a library begin with the name of its part.
//   - A key column named id is AUTOINCREMENT, or SQLite gives the number of a
//     deleted row to a new one.
//   - What NoBackup and Secret name is there, a secret column may be NULL, and no
//     table of the backup points at one whose rows the backup leaves out.
//   - A search table keeps its text in a table (content='notes') and has its
//     option secure-delete on, or deleted words stay readable in the file.
func Rules(t testing.TB, parts ...sqlitestore.Part) {
	t.Helper()
	var known []string
	for i, p := range parts {
		s := lookAt(t, DB(t, parts[:i+1]...))
		for _, table := range s.tables {
			name := table.name
			if slices.Contains(known, name) {
				continue
			}
			known = append(known, name)
			if i < len(parts)-1 && name != p.Name && !strings.HasPrefix(name, p.Name+"_") {
				t.Errorf("storetest: the table %s of the part %s does not begin with its name", name, p.Name)
			}
		}
		if i == len(parts)-1 {
			s.rules(t, parts)
		}
	}
}

// Schema compares the tables, indexes, views and triggers of db with the text in
// file, so that a change of them is seen where the code is read. Run the tests
// with UPDATE_GOLDEN=1 to write the file.
func Schema(t testing.TB, db *sqlitestore.DB, file string) {
	t.Helper()
	golden(t, file, []byte(strings.Join(lookAt(t, db).texts, ";\n")+";\n"))
}

// Rows compares the rows of these tables with the text in file, one line for
// each, ordered by their columns. After [Folder] it shows that an update keeps
// what the last release stored. Run the tests with UPDATE_GOLDEN=1 to write the
// file.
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

// line is a row as column=value, a text in quotes.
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
		switch v := v.(type) {
		case nil:
			cells[i] = names[i] + "=NULL"
		case []byte:
			cells[i] = fmt.Sprintf("%s=x'%x'", names[i], v)
		case string:
			cells[i] = fmt.Sprintf("%s=%q", names[i], v)
		default:
			cells[i] = fmt.Sprintf("%s=%v", names[i], v)
		}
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

type table struct {
	name, text string
	virtual    bool
}

// look is the tables of a file, and an empty copy of them in memory, where
// SQLite answers questions the store's own reads may not ask.
type look struct {
	tables []table
	texts  []string // everything, as created
	copy   *sql.DB
	db     *sqlitestore.DB
}

func lookAt(t testing.TB, db *sqlitestore.DB) look {
	t.Helper()
	s := look{db: db}
	type thing struct{ kind, name, text string }
	var all []thing
	err := db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		all, err = sqlitestore.All(ctx, tx, func(r *sql.Rows) (o thing, err error) {
			err = r.Scan(&o.kind, &o.name, &o.text)
			return o, err
		}, `select type, name, sql from sqlite_schema
			where sql is not null and name not like 'sqlite\_%' escape '\' and name not like 'sqlitestore\_%' escape '\'
			order by type = 'table' desc, rowid`)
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
	var search []string
	for _, o := range all {
		if slices.ContainsFunc(search, func(v string) bool { return strings.HasPrefix(o.name, v+"_") }) {
			continue // a table SQLite made for a search table
		}
		virtual := strings.HasPrefix(strings.ToLower(o.text), "create virtual")
		if virtual {
			search = append(search, o.name)
		}
		if _, err := s.copy.ExecContext(t.Context(), o.text); err != nil {
			t.Fatalf("storetest: make %s in memory: %v", o.name, err)
		}
		s.texts = append(s.texts, o.text)
		if o.kind == "table" {
			s.tables = append(s.tables, table{name: o.name, text: o.text, virtual: virtual})
		}
	}
	return s
}

var (
	ownText  = regexp.MustCompile(`(?i)\bcontent\s*=\s*['"]?\w`)
	countsOn = regexp.MustCompile(`(?i)\bautoincrement\b`)
	isSearch = regexp.MustCompile(`(?i)\busing\s+fts5\b`)
)

func (s look) rules(t testing.TB, parts []sqlitestore.Part) {
	t.Helper()
	var left []string // tables whose rows a backup leaves out
	for _, p := range parts {
		left = append(left, p.NoBackup...)
		for _, secret := range p.Secret {
			s.secret(t, secret)
		}
	}
	for _, name := range left {
		if !slices.ContainsFunc(s.tables, func(o table) bool { return o.name == name }) {
			t.Errorf("storetest: NoBackup names %s, and there is no such table", name)
		}
	}
	for _, o := range s.tables {
		switch {
		case !o.virtual:
			if err := s.ordinary(t, o, left); err != nil {
				t.Errorf("storetest: look at %s: %v", o.name, err)
			}
		case isSearch.MatchString(o.text):
			s.search(t, o)
		}
	}
}

func (s look) secret(t testing.TB, secret string) {
	t.Helper()
	name, column, _ := strings.Cut(secret, ".")
	notNull, err := s.numbers(t.Context(), `select "notnull" from pragma_table_info(?) where name = ?`, name, column)
	switch {
	case err != nil:
		t.Errorf("storetest: look at %s: %v", secret, err)
	case len(notNull) == 0:
		t.Errorf("storetest: Secret names %s, and there is no such column", secret)
	case notNull[0] != 0:
		t.Errorf("storetest: %s is a secret and may not be NULL, so no backup can leave it out", secret)
	}
}

func (s look) ordinary(t testing.TB, o table, left []string) error {
	t.Helper()
	ctx := t.Context()
	strict, err := s.numbers(ctx, `select strict from pragma_table_list where schema = 'main' and name = ?`, o.name)
	if err != nil {
		return err
	}
	if !slices.Equal(strict, []int{1}) {
		t.Errorf("storetest: the table %s is not strict", o.name)
	}
	// One INTEGER key named id: a number of our own, not another service's.
	own, err := s.numbers(ctx, `select count(*) from pragma_table_info(?1) having count(*) filter (where pk > 0) = 1
		and count(*) filter (where pk > 0 and name = 'id' and type = 'INTEGER' collate nocase) = 1`, o.name)
	if err != nil {
		return err
	}
	if len(own) > 0 && !countsOn.MatchString(o.text) {
		t.Errorf("storetest: %s.id is not autoincrement, so a new row can get the number of a deleted one", o.name)
	}
	if slices.Contains(left, o.name) {
		return nil
	}
	targets, err := texts(ctx, s.copy, `select "table" from pragma_foreign_key_list(?)`, o.name)
	for _, target := range targets {
		if slices.Contains(left, target) {
			t.Errorf("storetest: %s points at %s, whose rows a backup leaves out", o.name, target)
		}
	}
	return err
}

func (s look) search(t testing.TB, o table) {
	t.Helper()
	if !ownText.MatchString(o.text) {
		t.Errorf("storetest: the search table %s keeps its own text: name the table that has it, content='notes'", o.name)
	}
	var on []string
	err := s.db.Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		on, err = texts(ctx, tx, "select v from "+quote(o.name+"_config")+" where k = 'secure-delete'")
		return err
	})
	if err != nil {
		t.Errorf("storetest: look at %s: %v", o.name, err)
	} else if !slices.Equal(on, []string{"1"}) {
		t.Errorf("storetest: the search table %s keeps deleted words: insert into %[1]s(%[1]s, rank) values('secure-delete', 1)", o.name)
	}
}

func (s look) numbers(ctx context.Context, query string, args ...any) ([]int, error) {
	return sqlitestore.All(ctx, s.copy, func(r *sql.Rows) (n int, err error) { err = r.Scan(&n); return n, err }, query, args...)
}

func texts(ctx context.Context, q sqlitestore.Queryer, query string, args ...any) ([]string, error) {
	return sqlitestore.All(ctx, q, func(r *sql.Rows) (s string, err error) { err = r.Scan(&s); return s, err }, query, args...)
}

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
