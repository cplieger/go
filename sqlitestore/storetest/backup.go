package storetest

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/sqlitestore"
)

// Backup makes a backup of db and compares what is in it with the text in file,
// a line for each table: its columns, "= NULL" behind one that the backup holds
// no value of, or "no rows" for a table it leaves out. So whoever adds a table
// or a column sees where the change is read that it goes into the backups. Fill
// every table first, with a value in each column: an empty table fails the test,
// and a column without a value is marked "never filled". An FTS5 search table
// stands there as the tables SQLite makes for it: <name>_content holds a text of
// its own, and <name>_docsize has rows when the backup keeps its index. Run the
// tests with UPDATE_GOLDEN=1 to write the file.
//
// The backup itself fails where a rule of a table does not take what a backup
// changes in one of the rows filled, such as a check on a column that has to be
// NULL there.
func Backup(t testing.TB, db *sqlitestore.DB, file string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backup.db")
	if err := db.Backup(t.Context(), path); err != nil {
		t.Errorf("storetest: make a backup of the filled tables: %v", err)
		return
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	backup, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatalf("storetest: open the backup: %v", err)
	}
	defer func() { _ = backup.Close() }()

	s := lookAt(t, db)
	for _, table := range s.ask(t, "select name from pragma_table_list v where schema = 'main' and type = 'virtual' and not exists (select 1 from pragma_table_list where schema = 'main' and name = v.name || '_docsize')") {
		t.Errorf("storetest: Backup cannot tell what a backup holds of the virtual table %s", table)
	}
	var out strings.Builder
	read := func(ctx context.Context, tx *sqlitestore.Tx) error {
		for _, table := range s.ask(t, "select name from pragma_table_list where schema = 'main' and (type = 'table' or type = 'shadow' and (name like '%\\_content' escape '\\' or name like '%\\_docsize' escape '\\')) and name not like 'sqlite\\_%' escape '\\' order by name") {
			columns := s.ask(t, "select name from pragma_table_xinfo(?) order by cid", table)
			mine, mineErr := filled(ctx, tx, table, columns)
			theirs, theirsErr := filled(ctx, backup, table, columns)
			if failed := errors.Join(mineErr, theirsErr); failed != nil {
				return failed
			}
			if mine[0] == 0 {
				t.Errorf("storetest: the table %s is empty, so its backup shows nothing: fill it first", table)
			}
			out.WriteString(inBackup(table, columns, mine, theirs) + "\n")
		}
		return nil
	}
	if err := db.Read(t.Context(), read); err != nil {
		t.Errorf("storetest: read the backup: %v", err)
		return
	}
	golden(t, file, []byte(out.String()))
}

// filled counts the rows of a table, and for each column those with a value.
func filled(ctx context.Context, q sqlitestore.Queryer, table string, columns []string) ([]int, error) {
	counts := make([]string, 0, 1+len(columns))
	counts = append(counts, "count(*)")
	for _, c := range columns {
		counts = append(counts, "count("+quote(c)+")")
	}
	n, _, err := sqlitestore.One(ctx, q, func(r *sql.Rows) ([]int, error) {
		n := make([]int, len(counts))
		at := make([]any, len(counts))
		for i := range n {
			at[i] = &n[i]
		}
		err := r.Scan(at...)
		return n, err
	}, "select "+strings.Join(counts, ", ")+" from "+quote(table))
	return n, err
}

func inBackup(table string, columns []string, mine, theirs []int) string {
	if theirs[0] == 0 {
		return table + ": no rows"
	}
	cells := make([]string, len(columns))
	for i, c := range columns {
		cells[i] = c
		switch {
		case theirs[i+1] > 0:
		case mine[i+1] > 0:
			cells[i] += " = NULL"
		default:
			cells[i] += " never filled"
		}
	}
	return table + ": " + strings.Join(cells, ", ")
}
