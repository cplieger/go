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
// restored, for example on the rows that say who may sign in. room is a folder that is not
// there, for the empty file.
func (s *Set) asMade(ctx context.Context, c *conn, f File, h have, room string) error {
	made, err := s.make(ctx, f, h, room)
	if err != nil {
		return err
	}
	found, err := objects(ctx, c)
	if err != nil {
		return err
	}
	for _, o := range made {
		i := slices.Index(found, o)
		if i < 0 {
			return fmt.Errorf("%w: without the %s %q", ErrForeign, o.kind, o.name)
		}
		found = slices.Delete(found, i, i+1)
	}
	left := slices.ContainsFunc(slices.Collect(maps.Keys(h)), func(name string) bool { return slices.Contains(f.Gone, name) })
	if len(found) > 0 && !left {
		return fmt.Errorf("%w: the %s %.40q", ErrForeign, found[0].kind, found[0].name)
	}
	return dropAll(ctx, c, found)
}

// dropAll removes what can be of a part that the app has given up. Nobody knows its
// steps any more. Its tables stay, since they do nothing by themselves.
func dropAll(ctx context.Context, c *conn, found []object) error {
	for _, kind := range []string{"trigger", "view", "index"} {
		for _, o := range found {
			if o.kind == kind && o.sql != "" {
				if err := c.do(ctx, "drop "+kind+" if exists "+quote(o.name)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// make returns what the steps that a file has gone through declare in an empty one.
func (s *Set) make(ctx context.Context, f File, h have, room string) (made []object, err error) {
	parts := slices.Clone(f.Parts)
	for i, p := range parts {
		parts[i].Steps = p.Steps[:h[p.Name].step]
	}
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

// notes are the tables that come and go beside those of the steps: what SQLite has seen
// of the rows, and what a backup says about itself.
var notes = []string{
	"CREATE TABLE sqlite_stat1(tbl,idx,stat)",
	"CREATE TABLE sqlite_stat4(tbl,idx,neq,nlt,ndlt,sample)",
	aboutSQL,
	fromSQL,
	keysSQL,
	lostSQL,
}

const (
	aboutSQL = "CREATE TABLE sqlitestore_about(text text not null) strict"
	fromSQL  = "CREATE TABLE sqlitestore_from(text text not null, at int not null) strict"
)

// ownAsMade looks at the store's own tables before anything is read from them: a view in
// their place, or a column that computes, would run what a stranger has written.
func ownAsMade(ctx context.Context, c *conn) error {
	found, err := texts(ctx, c, "select coalesce(sql, '') from sqlite_schema where name in ('sqlitestore_parts', 'sqlitestore_files', 'sqlitestore_store')")
	if err != nil {
		return known(err)
	}
	for _, text := range found {
		if !strings.Contains(ownSQL, "\ncreate table "+strings.TrimPrefix(text, "CREATE TABLE ")+";\n") {
			return ErrForeign
		}
	}
	return nil
}

// objects is all that is declared in a file, without the notes.
func objects(ctx context.Context, c *conn) ([]object, error) {
	// The tables of an index of words are SQLite's, and look different in another version.
	inner, err := texts(ctx, c, "select name from pragma_table_list where schema = 'main' and type = 'shadow'")
	if err != nil {
		return nil, err
	}
	all, err := All(ctx, c, func(r *sql.Rows) (o object, err error) {
		err = r.Scan(&o.kind, &o.name, &o.table, &o.sql)
		o.sql = plainSQL(o.sql)
		if slices.Contains(inner, o.name) && strings.HasPrefix(o.sql, "CREATE TABLE ") {
			o.sql = ""
		}
		return o, err
	}, "select type, name, tbl_name, coalesce(sql, '') from sqlite_schema")
	return slices.DeleteFunc(all, func(o object) bool { return o.kind == "table" && slices.Contains(notes, o.sql) }), err
}

// plainSQL is a declaration without comments and with one blank for any white space, so
// that a step can be laid out anew. What stands in quotes stays as it is.
func plainSQL(text string) string {
	var b strings.Builder
	blank := false
	for text != "" {
		n, skip := 1, false
		switch {
		case strings.HasPrefix(text, "--"):
			n, skip = upTo(text, "\n"), true
		case strings.HasPrefix(text, "/*"):
			n, skip = 2+upTo(text[2:], "*/"), true
		case strings.ContainsRune(" \t\n\r\f", rune(text[0])):
			skip = true
		case strings.ContainsRune("'\"`", rune(text[0])):
			n = 1 + upTo(text[1:], text[:1])
		case text[0] == '[':
			n = upTo(text, "]")
		}
		if skip && !blank {
			b.WriteByte(' ')
		} else if !skip {
			b.WriteString(text[:n])
		}
		blank, text = skip, text[n:]
	}
	return strings.TrimSpace(b.String())
}

// upTo is where the first end is over, or all of the text.
func upTo(text, end string) int {
	if i := strings.Index(text, end); i >= 0 {
		return i + len(end)
	}
	return len(text)
}
