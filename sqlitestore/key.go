package sqlitestore

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/cplieger/go/core/sealed"
)

// keysSQL has the name of each key that something in the file was sealed with. It comes with
// the first one.
const keysSQL = "CREATE TABLE sqlitestore_keys(id text not null primary key) strict, without rowid"

// Key is how the key of an app fits what is stored.
type Key struct {
	// Sealed is how many values are stored in the columns of [Part.Sealed]. While the key
	// file is missing, a new key may be made when it is 0.
	Sealed int
	// Foreign says that something was sealed, and never with a key of the sealer: the key
	// file is that of another installation, and nothing opens.
	Foreign bool
}

// CheckKey looks at the start of the app whether its key is one that the store was sealed
// with, and keeps its name for the next start, which is no secret. It looks at all files and
// parts, and opens nothing. A sealer without a key is never foreign: the app knows from its key
// file that it is missing. Beside a damaged file it answers by the others and gives the error too:
// Foreign can be true then as well, and any other answer says nothing, so no new key may be made.
// It is called outside of a save.
func (s *Set) CheckKey(ctx context.Context, k *sealed.Sealer) (Key, error) {
	var all Key
	var had []string
	var damaged error
	for _, f := range s.c.Files {
		d, err := s.DB(f.Name)
		var n int
		var ids []string
		if err == nil {
			err = d.asStore(ctx, func(q asks) error {
				var e, e2 error
				n, e = d.sealed(ctx, q)
				ids, e2 = knownKeys(ctx, q)
				return errors.Join(e, e2)
			})
		}
		if err == nil { // half of a file says nothing
			all.Sealed += n
			had = append(had, ids...)
		}
		damaged = errors.Join(damaged, err)
	}
	names := keyNames(k)
	fits := slices.ContainsFunc(names, func(id string) bool { return slices.Contains(had, id) })
	all.Foreign = all.Sealed > 0 && len(names) > 0 && len(had) > 0 && !fits
	switch {
	case all.Foreign, all.Sealed > 0 && len(names) == 0:
		return all, damaged
	case damaged == nil:
		return all, s.noteKeys(ctx, names, all.Sealed == 0) // with nothing sealed the keys from before no longer matter
	case fits: // while the key is changed the store has to know the new one too
		return all, cmp.Or(s.noteKeys(ctx, names, false), damaged)
	}
	return all, damaged
}

// NewKey is for a person who has given up the key from before and begins with that of k. What
// is stored stays, and no longer opens until the old key file is back. The app asks for each
// secret again. A damaged file is left out, and its error is given.
func (s *Set) NewKey(ctx context.Context, k *sealed.Sealer) error {
	return s.noteKeys(ctx, keyNames(k), false)
}

// noteKeys keeps these names in each file, beside those from before or in their place.
func (s *Set) noteKeys(ctx context.Context, names []string, anew bool) (all error) {
	for _, f := range s.c.Files {
		d, err := s.DB(f.Name)
		var had []string
		if err == nil {
			err = d.asStore(ctx, func(q asks) (err error) { had, err = knownKeys(ctx, q); return err })
		}
		same := !slices.ContainsFunc(names, func(id string) bool { return !slices.Contains(had, id) }) && (!anew || len(had) == len(names))
		if err == nil && !same { // at nearly every start they are the same
			err = d.saveOwn(ctx, func(c *conn) error { return noteKeys(ctx, c, names, anew) })
		}
		all = errors.Join(all, err)
	}
	return all
}

// sealed counts what is stored in the columns of all parts.
func (d *DB) sealed(ctx context.Context, q asks) (n int, err error) {
	for _, p := range d.parts {
		for _, column := range p.Sealed {
			var one int
			table, name, _ := strings.Cut(column, ".")
			if err := q.QueryRowContext(ctx, "select count(nullif("+quote(name)+", '')) from main."+quote(table)).Scan(&one); err != nil {
				return 0, known(err)
			}
			n += one
		}
	}
	return n, nil
}

// keyNames are the names of the keys that a sealer opens with: two while the key is changed.
func keyNames(k *sealed.Sealer) []string {
	ids := k.KeyIDs()
	return slices.DeleteFunc([]string{ids.Current, ids.Previous}, func(id string) bool { return id == "" })
}

func knownKeys(ctx context.Context, q Queryer) ([]string, error) {
	there, err := texts(ctx, q, "select name from sqlite_schema where name = 'sqlitestore_keys'")
	if err != nil || len(there) == 0 {
		return nil, known(err)
	}
	ids, err := texts(ctx, q, "select id from sqlitestore_keys")
	return ids, known(err)
}

func noteKeys(ctx context.Context, c *conn, names []string, anew bool) error {
	there, err := knownKeys(ctx, c)
	if err == nil && there == nil {
		err = c.do(ctx, strings.Replace(keysSQL, "TABLE", "TABLE IF NOT EXISTS", 1))
	}
	if err == nil && anew {
		err = c.do(ctx, "delete from sqlitestore_keys")
	}
	for _, id := range names {
		if err == nil {
			err = c.do(ctx, "insert or ignore into sqlitestore_keys values(?)", id)
		}
	}
	return known(err)
}

// carryKeys takes the names of today along into a file from before, since [Part.Restored] and
// [Part.WentBack] take secrets of today along.
func carryKeys(ctx context.Context, c *conn, today string) error {
	if today == "" {
		return nil
	}
	var names []string
	if err := with(ctx, today, reading, func(old *conn) (err error) { names, err = knownKeys(ctx, old); return err }); err != nil || len(names) == 0 {
		return nil //nolint:nilerr // damaged further in: the next CheckKey notes the key again
	}
	return noteKeys(ctx, c, names, false)
}
