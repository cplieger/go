package sqlitestore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// asMade compares what is declared in a backup with what its steps make of an empty
// file. A backup can come from anybody. A trigger in it would act while it is
// restored, for example on the rows that say who may sign in.
func (s *Set) asMade(ctx context.Context, c *conn, f File, h have) error {
	made, err := s.make(ctx, f, h)
	if err != nil {
		return err
	}
	found, err := objects(ctx, c)
	if err != nil {
		return err
	}
	// What a part has left that the app has given up is not known any more. Its tables
	// and indexes do nothing by themselves.
	left := slices.ContainsFunc(slices.Collect(maps.Keys(h)), func(name string) bool { return slices.Contains(f.Gone, name) })
	for _, o := range found {
		if i := slices.Index(made, o); i >= 0 {
			made = slices.Delete(made, i, i+1)
			continue
		}
		if !left || !o.idle() {
			return fmt.Errorf("%w: the %s %.40q", ErrForeign, o.kind, o.name)
		}
	}
	if len(made) > 0 {
		return fmt.Errorf("%w: without the %s %q", ErrForeign, made[0].kind, made[0].name)
	}
	return nil
}

// make returns what the steps that a file has gone through declare in an empty one.
func (s *Set) make(ctx context.Context, f File, h have) (made []object, err error) {
	parts := slices.Clone(f.Parts)
	for i, p := range parts {
		parts[i].Steps = p.Steps[:h[p.Name].step]
	}
	room := s.in(scratchName)
	p := filepath.Join(room, "made.db")
	err = inOrder(
		func() error { return plain(os.Mkdir(room, 0o700)) },
		func() error { return put(eof{}, p) },
		func() error {
			return with(ctx, p, scratch, func(c *conn) (err error) {
				if err = c.inTx(ctx, func() error {
					return inOrder(func() error { return c.do(ctx, ownSQL) }, func() error { return s.catchUp(ctx, c, parts, nil) })
				}); err == nil {
					made, err = objects(ctx, c)
				}
				return err
			})
		},
	)
	return made, errors.Join(err, removeAll(room))
}

// object is a table, an index, a trigger or a view, with its declaration.
type object struct{ kind, name, table, sql string }

// idle says that an object does nothing by itself. SQLite goes by the declaration and
// not by the kind that stands beside it.
func (o object) idle() bool {
	text := strings.ToLower(o.sql)
	return slices.ContainsFunc([]string{"create table ", "create index ", "create unique index "}, func(p string) bool { return strings.HasPrefix(text, p) })
}

// notes are the tables that come and go beside those of the steps: what SQLite has seen
// of the rows, and what a backup says about itself.
var notes = []string{
	"CREATE TABLE sqlite_stat1(tbl,idx,stat)",
	"CREATE TABLE sqlite_stat4(tbl,idx,neq,nlt,ndlt,sample)",
	"CREATE TABLE sqlitestore_about(text text not null) strict",
}

// objects is all that is declared in a file, without the notes. White space does not
// count, as in a step.
func objects(ctx context.Context, c *conn) ([]object, error) {
	// The tables of an index of words are SQLite's, and look different in another version.
	inner, err := texts(ctx, c, "select name from pragma_table_list where schema = 'main' and type = 'shadow'")
	if err != nil {
		return nil, err
	}
	all, err := All(ctx, c, func(r *sql.Rows) (o object, err error) {
		err = r.Scan(&o.kind, &o.name, &o.table, &o.sql)
		o.sql = strings.Join(strings.Fields(o.sql), " ")
		if slices.Contains(inner, o.name) && o.idle() {
			o.sql = ""
		}
		return o, err
	}, "select type, name, tbl_name, coalesce(sql, '') from sqlite_schema")
	return slices.DeleteFunc(all, func(o object) bool { return o.kind == "table" && slices.Contains(notes, o.sql) }), err
}
