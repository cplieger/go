package sqlitestore

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
)

// lostSQL is in each file that was made in the place of a lost one, with the moment, until a
// person has said how to go on. Else an app that has started twice would look like a healthy
// one that nobody has used yet.
const lostSQL = "CREATE TABLE sqlitestore_lost(at int not null) strict"

// Lost says that [CreateAnew] has made the store beside what a lost one has left, and that
// nobody has chosen yet how to go on. It holds over a restart. [Restore] ends it, and
// [Set.StartFresh].
func (s *Set) Lost() bool { return s.lost.Load() != 0 }

// StartFresh is for a person who has chosen to begin with nothing. What the lost store has
// left stays where it is.
func (s *Set) StartFresh(ctx context.Context) error {
	s.mu.Lock()
	all := slices.Collect(maps.Values(s.dbs))
	s.mu.Unlock()
	for _, d := range all {
		if err := d.saveOwn(ctx, func(c *conn) error {
			return known(c.do(ctx, "drop table if exists sqlitestore_lost"))
		}); err != nil {
			return err
		}
	}
	s.lost.Store(0)
	return nil
}

// mark says in a new file since when the store is in the place of a lost one, if it is.
func (s *Set) mark(ctx context.Context, c *conn) error {
	at := s.lost.Load()
	if at == 0 {
		return nil
	}
	return errors.Join(c.do(ctx, lostSQL), c.do(ctx, "insert into sqlitestore_lost values(?)", at))
}

// learnLost reads the marks of the open files. One without it was brought back or made anew by
// a person, who has chosen with that, also for the others.
func (s *Set) learnLost(ctx context.Context) error {
	var at int64
	chosen := false
	for _, d := range s.dbs {
		there, err := texts(ctx, d.w, "select name from sqlite_schema where name = 'sqlitestore_lost'")
		if err != nil { // the file is damaged, and says nothing about the others
			continue
		}
		if len(there) == 0 {
			chosen = true
			continue
		}
		// A mark whose row cannot be read is one.
		since, _, _ := One(ctx, d.w, func(r *sql.Rows) (n int64, err error) { err = r.Scan(&n); return n, err }, "select at from sqlitestore_lost")
		at = max(at, since, 1)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if at != 0 && chosen {
		return s.StartFresh(ctx)
	}
	s.lost.Store(at)
	return nil
}
