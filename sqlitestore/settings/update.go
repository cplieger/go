package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/cplieger/go/sqlitestore"
)

// Update brings the text of an [Settings.Export] by an older version of the app into the form
// of today, for [Settings.Import]. It goes through the steps that the app has got since, as a
// backup does, in a file of its own beside db. A text of this version comes back as it is.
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
	u := update{in: &in, out: file{Form: form, App: s.app, Sections: map[string]json.RawMessage{}, Secrets: map[string][]string{}, Tables: map[string][]map[string]any{}}, db: db, columns: tables, other: other}
	err = db.AtSteps(ctx, steps, u.fill, u.read)
	switch {
	case errors.Is(err, sqlitestore.ErrNewer), errors.Is(err, sqlitestore.ErrRule):
		return nil, fmt.Errorf("%w: %w", other, err)
	case err != nil:
		return nil, err
	}
	return u.out.text()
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
	return steps, true
}

// update is a text on its way into the form of today.
type update struct {
	in      *file
	db      *sqlitestore.DB
	columns map[string]GiveRows // nil for a table that has gone out with its own columns
	other   error
	out     file
}

// own reports a table whose rows in the text are those of the table itself.
func (u *update) own(table string) bool {
	give, known := u.columns[table]
	return known && give == nil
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
	// The text has all there was, also what a step has put into a new file.
	if _, err := tx.ExecContext(ctx, "delete from settings_sections; delete from settings_secrets"); err != nil {
		return err
	}
	for name, body := range u.in.Sections {
		if _, err := tx.ExecContext(ctx, "insert into settings_sections(name, body, tag, was, mark, who, at) values(?, ?, ?, '', '', '', 0)", name, string(body), newTag()); err != nil {
			return err
		}
	}
	var secrets []map[string]any
	for section, names := range u.in.Secrets {
		for _, name := range names { // that there was one, and no text
			secrets = append(secrets, map[string]any{"section": section, "name": name, "binding": 0, "at": 0})
		}
	}
	err := insertAll(ctx, tx, "settings_secrets", secrets)
	for name, rows := range u.in.Tables {
		if err == nil && u.own(name) {
			err = u.refill(ctx, tx, name, rows)
		}
	}
	return err
}

// refill puts the rows of the text in the place of those that a step has made. The table is
// one that the app names.
func (u *update) refill(ctx context.Context, tx *sqlitestore.Tx, table string, rows []map[string]any) error {
	there, err := sqlitestore.All(ctx, tx, text1, "select name from sqlite_schema where type = 'table' and name = ?", table)
	if err == nil && len(there) == 0 {
		err = u.other // that version had none of this name
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, "delete from "+quoted(table))
	}
	if err == nil {
		err = insertAll(ctx, tx, table, rows)
	}
	if errors.Is(err, errColumn) {
		err = u.other
	}
	return err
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
		if err == nil && u.own(name) {
			rows, err = rowsOf(ctx, tx, u.db, name, nil)
		}
		u.out.Tables[name] = rows
	}
	for name, give := range u.columns {
		if _, came := u.in.Tables[name]; came || err != nil {
			continue
		}
		// A step can have moved something into a table that the text does not know.
		var rows []map[string]any
		if rows, err = rowsOf(ctx, tx, u.db, name, give); len(rows) > 0 {
			u.out.Tables[name] = rows
		}
	}
	return err
}

// errColumn: a row has a name that is no column.
var errColumn = errors.New("settings: that version has no such column")

// insertAll puts rows into a table. A name goes into the SQL only when it is a column of it.
func insertAll(ctx context.Context, tx *sqlitestore.Tx, table string, rows []map[string]any) error {
	columns := map[string]bool{} // whether it takes a value: one that is computed does not
	err := sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
		var name string
		var plain bool
		e := r.Scan(&name, &plain)
		columns[name] = plain
		return e
	}, "select name, hidden = 0 from pragma_table_xinfo(?)", table)
	for _, row := range rows {
		if err == nil {
			err = insert(ctx, tx, table, columns, row)
		}
	}
	return err
}

func insert(ctx context.Context, tx *sqlitestore.Tx, table string, columns map[string]bool, row map[string]any) error {
	if err := natural(row); err != nil {
		return err
	}
	var names, places []string
	var values []any
	for name, v := range row {
		plain, is := columns[name]
		if !is {
			return errColumn
		}
		if _, list := v.([]any); list {
			return fmt.Errorf("%w: a list is no value of a table", ErrOtherForm)
		}
		if plain {
			names, places, values = append(names, quoted(name)), append(places, "?"), append(values, v)
		}
	}
	_, err := tx.ExecContext(ctx, "insert into "+quoted(table)+"("+strings.Join(names, ", ")+") values("+strings.Join(places, ", ")+")", values...)
	return err
}
