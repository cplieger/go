package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/go/sqlitestore"
)

// Update brings the text of an [Settings.Export] by an older version of the app into the form
// of today, for [Settings.Import]. It goes through the steps that the app has got since, as a
// backup does, in a file of its own beside db. A text of this version comes back as it is.
//
// What a step puts into every new file stays out, unless the text says something of it, so
// that Import does not write it over what is there today.
//
// tables are those of the export. The rows of one with a function are not the table's own, so
// no step reaches them: they come back unchanged, and the app's [TakeRows] reads the form of
// the version before too.
//
// Each text that cannot come in is [ErrOtherForm]. It is [sqlitestore.ErrNewer] too when a
// newer version wrote it, [sqlitestore.ErrEdited] when this version has given up or changed
// a step that it has gone through, so a version in between may take it, and
// [sqlitestore.ErrRule] when its own version or a later step does not take what is in it.
func (s *Settings) Update(ctx context.Context, db *sqlitestore.DB, text []byte, tables map[string]GiveRows) ([]byte, error) {
	in, err := parse(text)
	if err != nil {
		return nil, err
	}
	other := fmt.Errorf("%w (%.40q)", ErrOtherForm, in.Version)
	steps, is := in.stepsOf()
	if in.App != s.app || !is {
		return nil, other
	}
	var here file
	if err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error { return here.stand(ctx, tx) }); err != nil || maps.Equal(here.Steps, in.Steps) {
		return text, err
	}
	begin := func(in *file) *update {
		return &update{in: in, out: file{Form: form, App: s.app, Sections: map[string]json.RawMessage{}, Secrets: map[string][]string{}, Tables: map[string][]map[string]any{}}, db: db, columns: tables, other: other, filled: map[string]bool{}}
	}
	u, before, after := begin(&in), begin(&file{}), begin(&file{})
	nothing := func(context.Context, *sqlitestore.Tx) error { return nil }
	if err = db.AtSteps(ctx, steps, nothing, before.read); err == nil {
		err = db.AtSteps(ctx, steps, u.fill, u.read)
	}
	if err == nil {
		err = db.AtSteps(ctx, steps, nothing, after.read)
	}
	switch {
	case errors.Is(err, sqlitestore.ErrNewer), errors.Is(err, sqlitestore.ErrRule):
		return nil, fmt.Errorf("%w: %w", other, err)
	case err != nil:
		return nil, err
	}
	u.leaveOut(&before.out, &after.out)
	return u.out.text()
}

// update is a text on its way into the form of today.
type update struct {
	in      *file
	db      *sqlitestore.DB
	columns map[string]GiveRows // nil for a table that has gone out with its own columns
	other   error
	filled  map[string]bool // the tables that have taken their rows of the text
	out     file
}

// leaveOut takes out what the text does not name and every new file has. before and after are
// two new files, made on both sides of the text's own.
func (u *update) leaveOut(before, after *file) {
	for name, rows := range u.out.Tables {
		if _, said := u.in.Tables[name]; !said && inEach(rows, before.Tables[name], after.Tables[name]) {
			delete(u.out.Tables, name)
		}
	}
	for name, body := range u.out.Sections {
		if _, said := u.in.Sections[name]; !said && inEach(fields(body), fields(before.Sections[name]), fields(after.Sections[name])) {
			delete(u.out.Sections, name)
		}
	}
}

// inEach reports that new files have these rows too, in any order. A column that differs
// between two of them, such as a random id or the time, says nothing.
func inEach(rows, before, after []map[string]any) bool {
	if len(rows) != len(before) {
		return false
	}
	same := map[string]bool{}
	for _, row := range before {
		for name := range row {
			one := map[string]bool{name: true}
			same[name] = slices.Equal(sorted(before, one), sorted(after, one))
		}
	}
	return slices.Equal(sorted(rows, same), sorted(before, same))
}

// sorted are the values of some columns, a text for each row.
func sorted(rows []map[string]any, of map[string]bool) []string {
	all := make([]string, len(rows))
	for i, row := range rows {
		row = maps.Clone(row)
		maps.DeleteFunc(row, func(name string, _ any) bool { return !of[name] })
		all[i] = fmt.Sprintf("%#v", row)
	}
	slices.Sort(all)
	return all
}

// fields is a section as one row, and no row when there is none.
func fields(body json.RawMessage) []map[string]any {
	var row map[string]any
	if json.Unmarshal(body, &row) != nil {
		return nil
	}
	return []map[string]any{row}
}

// stepsOf is how many steps of each part the text has gone through.
func (f *file) stepsOf() (steps map[string]int, is bool) {
	steps = map[string]int{}
	for part, at := range f.Steps {
		n, _, _ := strings.Cut(at, " ")
		var err error
		if steps[part], err = strconv.Atoi(n); err != nil || steps[part] < 0 {
			return nil, false
		}
	}
	_, is = steps[partName]
	return steps, is
}

// agree says that a text was written after these steps. A part that it does not name has none.
func agree(text, then map[string]string) bool {
	for part, at := range then {
		if said, is := text[part]; is && said != at || !is && !strings.HasPrefix(at, "0 ") {
			return false
		}
	}
	return true
}

// fill puts what the text has into the tables of its version.
func (u *update) fill(ctx context.Context, tx *sqlitestore.Tx) error {
	var then file
	if err := then.stand(ctx, tx); err != nil {
		return err
	}
	if !agree(u.in.Steps, then.Steps) {
		return fmt.Errorf("%w: %w", u.other, sqlitestore.ErrEdited)
	}
	if _, err := tx.ExecContext(ctx, "delete from settings_secrets"); err != nil {
		return err
	}
	for name, body := range u.in.Sections {
		if _, err := tx.ExecContext(ctx, "insert or replace into settings_sections(name, body, tag, was, mark, who, at) values(?, ?, ?, '', '', '', 0)", name, string(body), newTag()); err != nil {
			return err
		}
	}
	var secrets []map[string]any
	for section, names := range u.in.Secrets {
		for _, name := range names { // that there was one, and no text
			secrets = append(secrets, map[string]any{"section": section, "name": name, "binding": 0, "at": 0})
		}
	}
	columns, err := columnsOf(ctx, tx, "settings_secrets")
	if err == nil {
		err = insertAll(ctx, tx, "settings_secrets", columns, secrets)
	}
	for name, rows := range u.in.Tables {
		if err == nil {
			err = u.refill(ctx, tx, name, rows)
		}
	}
	return err
}

// refill puts the rows of the text in the place of those that a step has made. A table that the
// app does not name today is filled too, since a later step can move its rows into another.
func (u *update) refill(ctx context.Context, tx *sqlitestore.Tx, table string, rows []map[string]any) error {
	give, named := u.columns[table]
	if give != nil || !named && (strings.HasPrefix(table, partName+"_") || strings.HasPrefix(table, "sqlite")) {
		return nil
	}
	columns, err := columnsOf(ctx, tx, table)
	if err != nil {
		return err
	}
	for _, row := range rows {
		for name := range row {
			if _, is := columns[name]; !is {
				columns = nil
			}
		}
	}
	switch {
	case len(columns) > 0:
	case named:
		return u.other // that version had no such table or column
	default:
		return nil // its rows had a form of the app's own
	}
	u.filled[table] = true
	if _, err := tx.ExecContext(ctx, "delete from "+quoted(table)); err != nil {
		return err
	}
	return insertAll(ctx, tx, table, columns, rows)
}

func quoted(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

// read takes everything out again. The sections come as the steps have left them: what does
// not fit is for Import to say.
func (u *update) read(ctx context.Context, tx *sqlitestore.Tx) error {
	err := u.out.stand(ctx, tx)
	if err == nil {
		err = sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
			var name, body string
			e := r.Scan(&name, &body)
			u.out.Sections[name] = json.RawMessage(body)
			return e
		}, "select name, body from settings_sections")
	}
	if err == nil {
		err = sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
			var section, name string
			e := r.Scan(&section, &name)
			u.out.Secrets[section] = append(u.out.Secrets[section], name)
			return e
		}, "select section, name from settings_secrets order by section, name")
	}
	for name, rows := range u.in.Tables {
		_, named := u.columns[name]
		switch {
		case err != nil || !u.filled[name]:
		case named:
			rows, err = rowsOf(ctx, tx, u.db, name, nil)
		default:
			var there bool
			if _, there, err = sqlitestore.One(ctx, tx, text1, "select name from sqlite_schema where type = 'table' and name = ?", name); !there {
				continue // a step has taken it away, and moved what is still needed
			}
		}
		u.out.Tables[name] = rows
	}
	for name, give := range u.columns {
		if _, came := u.in.Tables[name]; came || err != nil {
			continue
		}
		// A step can have moved something into a table that the text does not know.
		u.out.Tables[name], err = rowsOf(ctx, tx, u.db, name, give)
	}
	return err
}

// columnsOf are the columns of a table, and whether each takes a value: one that is computed
// does not. A table that is not there has none.
func columnsOf(ctx context.Context, tx *sqlitestore.Tx, table string) (map[string]bool, error) {
	columns := map[string]bool{}
	err := sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
		var name string
		var plain bool
		e := r.Scan(&name, &plain)
		columns[name] = plain
		return e
	}, "select c.name, c.hidden = 0 from pragma_table_list t, pragma_table_xinfo(t.name) c where t.schema = 'main' and t.type = 'table' and t.name = ?", table)
	return columns, err
}

// insertAll puts rows into a table. Each name in them is one of columns.
func insertAll(ctx context.Context, tx *sqlitestore.Tx, table string, columns map[string]bool, rows []map[string]any) error {
	for _, row := range rows {
		if err := insert(ctx, tx, table, columns, row); err != nil {
			return err
		}
	}
	return nil
}

func insert(ctx context.Context, tx *sqlitestore.Tx, table string, columns map[string]bool, row map[string]any) error {
	if err := natural(row); err != nil {
		return err
	}
	var names, places []string
	var values []any
	for name, v := range row {
		if _, list := v.([]any); list {
			return fmt.Errorf("%w: a list is no value of a table", ErrOtherForm)
		}
		if columns[name] {
			names, places, values = append(names, quoted(name)), append(places, "?"), append(values, v)
		}
	}
	_, err := tx.ExecContext(ctx, "insert into "+quoted(table)+"("+strings.Join(names, ", ")+") values("+strings.Join(places, ", ")+")", values...)
	return err
}
