package sqlitestore

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/go/core/sealed"
)

// keysSQL has the name of each key that something in the file was sealed with. It comes with
// the first one. at is negative for a key that [Set.AnnounceKey] has announced, until a
// [Set.CheckKey] has seen it: its file may never have come to be.
const keysSQL = "CREATE TABLE sqlitestore_keys(id text not null primary key, at int not null) strict, without rowid"

// Key is how the key of an app fits what is stored.
type Key struct {
	// Sealed is how many values are stored in the columns of [Part.Sealed]. While the key
	// file is missing, a new key may be made when it is 0.
	Sealed int
	// Foreign says that something was sealed, and never with a key of the sealer: the key
	// file is that of another installation, and nothing opens.
	Foreign bool
	// Newer is since when the store has had a later key than those of the sealer, and zero when it
	// has none. The key file is one from before then, and what was sealed since does not open. A
	// person who goes on with it all the same calls [Set.NewKey].
	Newer time.Time
}

// ErrWrongKey says that a secret would be sealed with a key that is not the last one of the store.
// It is [sealed.ErrNoKey] too, for the app answers both in the same way.
var ErrWrongKey = fmt.Errorf("sqlitestore: this key is not the last one of the store: %w", sealed.ErrNoKey)

// MaySeal is [ErrWrongKey] when the last [Set.CheckKey] with the key that k seals with has found it
// foreign, or older than another one. What it seals would not open with the right key file. It is
// nil for a key that nobody has checked. A save asks it before it seals something for a table of the
// app's own. The sections of package settings ask it themselves.
func (tx *Tx) MaySeal(k interface{ KeyIDs() sealed.KeyIDs }) error {
	names := keyNames(k)
	if tx.set == nil || len(names) == 0 { // in a step nobody has checked a key yet
		return nil
	}
	if _, is := tx.set.wrong.Load(names[0]); is {
		return ErrWrongKey
	}
	return nil
}

// remember keeps for [Tx.MaySeal] what a look at the key that seals has found.
func (s *Set) remember(names []string, wrong bool) {
	switch {
	case len(names) == 0:
	case wrong:
		s.wrong.Store(names[0], nil)
	default:
		s.wrong.Delete(names[0])
	}
}

// CheckKey looks at the start of the app whether its key is one that the store was sealed
// with, and keeps its name for the next start, which is no secret. It looks at all files and
// parts, and opens nothing. A sealer without a key is never foreign: the app knows from its key
// file that it is missing. Beside a damaged file it answers by the others and gives the error too:
// Foreign and Newer can be set then as well, and any other answer says nothing, so no new key may
// be made. It is called outside of a save. k is the [sealed.Sealer], or whatever else
// has the names of the keys, for an app that looks at a key file before it takes it.
func (s *Set) CheckKey(ctx context.Context, k interface{ KeyIDs() sealed.KeyIDs }) (Key, error) {
	n, had, damaged := s.sealedWith(ctx)
	all, names := Key{Sealed: n}, keyNames(k)
	fits := false
	var last, ours, announced int64
	for id, at := range had {
		last = max(last, at)
		if slices.Contains(names, id) {
			fits, announced, ours = true, max(announced, -at), max(ours, at)
		}
	}
	switch {
	case n > 0 && len(names) == 0:
		return all, damaged
	case n > 0 && len(had) > 0 && !fits:
		all.Foreign = true
		s.remember(names, true)
		return all, damaged
	case n > 0 && ours < last && announced < last: // an announcement from before the last key has no say
		all.Newer = time.UnixMilli(last)
		s.remember(names, true)
		return all, damaged
	case damaged == nil && n == 0: // the keys from before no longer matter
		s.remember(names, false)
		return all, s.noteKeys(ctx, names, noteAlone)
	case damaged == nil, fits: // while the key is changed the store has to know the new one too
		s.remember(names, false)
		return all, cmp.Or(s.noteKeys(ctx, names, noteBeside), damaged)
	}
	return all, damaged
}

// sealedWith counts what is sealed in all files, and gives the names of the keys with their
// times, both without the files that are damaged.
func (s *Set) sealedWith(ctx context.Context) (n int, had map[string]int64, damaged error) {
	had = map[string]int64{}
	for _, f := range s.c.Files {
		d, err := s.DB(f.Name)
		var one int
		var ids map[string]int64
		if err == nil {
			err = d.asStore(ctx, func(q asks) error {
				var e, e2 error
				one, e = sealedIn(ctx, q, d.parts)
				ids, e2 = knownKeys(ctx, q)
				return errors.Join(e, e2)
			})
		}
		if err != nil { // half of a file says nothing
			damaged = errors.Join(damaged, err)
			continue
		}
		if one == 0 { // its names say nothing about the others
			continue
		}
		n += one
		for id, at := range ids {
			if was, is := had[id]; !is || was < at {
				had[id] = at
			}
		}
	}
	return n, had, damaged
}

// NewKey is for a person who has given up the key from before and begins with that of k, whose
// file is there. It is the last one from now on. What is stored stays, and no longer opens until
// the old key file is back. The app asks for each secret again. A damaged file is left out, and its
// error is given.
func (s *Set) NewKey(ctx context.Context, k *sealed.Sealer) error {
	return s.noteKeys(ctx, keyNames(k), noteLast)
}

// AnnounceKey is for the moment before the file of a new key is written. From then on the store
// knows that key for one of its own, so its file is never foreign. It counts as the last one
// with NewKey or as soon as a CheckKey has seen it. So when its file could not be written after
// all, the old one is still the right one.
func (s *Set) AnnounceKey(ctx context.Context, k *sealed.Sealer) error {
	return s.noteKeys(ctx, keyNames(k), noteNew)
}

// noting is how names come into the files.
type noting int

const (
	noteBeside noting = iota // beside those from before, when one is not there yet
	noteAlone                // in their place
	noteLast                 // as the last ones, also when they are there
	noteNew                  // as announced, also when they are there
)

// times are those of the names. The first is the key that seals, so it is the later one.
func (how noting) times(names []string, at int64) map[string]int64 {
	all := map[string]int64{}
	for i, id := range names {
		all[id] = at - int64(i)
		if how == noteNew {
			all[id] = -all[id]
		}
	}
	return all
}

// noteKeys keeps these names in each file.
func (s *Set) noteKeys(ctx context.Context, names []string, how noting) (all error) {
	at := time.Now().UnixMilli()
	var due []*DB
	for _, f := range s.c.Files {
		d, err := s.DB(f.Name)
		var had map[string]int64
		if err == nil {
			err = d.asStore(ctx, func(q asks) (err error) { had, err = knownKeys(ctx, q); return err })
		}
		lacks := slices.ContainsFunc(names, func(id string) bool { return had[id] <= 0 }) || how == noteAlone && len(had) != len(names)
		if err == nil && (lacks || how == noteLast || how == noteNew) { // at nearly every start nothing is due
			due = append(due, d)
		}
		for _, was := range had { // the clock can be behind, and one that was only announced says nothing
			at = max(at, was+int64(len(names)))
		}
		all = errors.Join(all, err)
	}
	times, kept := how.times(names, at), false
	for _, d := range due {
		err := d.saveOwn(ctx, func(c *conn) error { return noteKeys(ctx, c, times, how == noteAlone) })
		all, kept = errors.Join(all, err), kept || err == nil
	}
	if kept && how == noteLast { // a person wants it so, and one file that knows is enough
		s.remember(names, false)
	}
	return all
}

// sealedIn counts what is stored in the sealed columns of these parts.
func sealedIn(ctx context.Context, q asks, parts []Part) (n int, err error) {
	for _, p := range parts {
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
func keyNames(k interface{ KeyIDs() sealed.KeyIDs }) []string {
	if k == nil {
		return nil
	}
	ids := k.KeyIDs()
	return slices.DeleteFunc([]string{ids.Current, ids.Previous}, func(id string) bool { return id == "" })
}

// knownKeys are the names in a file, each with its time in milliseconds.
func knownKeys(ctx context.Context, q Queryer) (map[string]int64, error) {
	there, err := texts(ctx, q, "select sql from sqlite_schema where name = 'sqlitestore_keys'")
	if err != nil || len(there) == 0 || there[0] != keysSQL { // one of another form is made anew
		return nil, known(err)
	}
	all := map[string]int64{}
	return all, known(Each(ctx, q, func(r *sql.Rows) error {
		var id string
		var at int64
		if err := r.Scan(&id, &at); err != nil {
			return err
		}
		all[id] = at
		return nil
	}, "select id, at from sqlitestore_keys"))
}

// noteKeys puts names with their times into one file.
func noteKeys(ctx context.Context, c *conn, names map[string]int64, alone bool) error {
	there, err := knownKeys(ctx, c)
	if err == nil && (alone || there == nil) {
		err = c.do(ctx, "drop table if exists sqlitestore_keys; "+keysSQL)
	}
	for id, at := range names {
		if err == nil {
			err = c.do(ctx, "insert into sqlitestore_keys values(?, ?) on conflict do update set at = iif(excluded.at < 0, excluded.at, max(at, excluded.at))", id, at)
		}
	}
	return known(err)
}

// carryKeys takes the names of today along into a file from before, since [Part.Restored] and
// [Part.WentBack] take secrets of today along. Where nothing is sealed today there are none, and
// a key made since would count as the right one for what an older one has sealed.
func carryKeys(ctx context.Context, c *conn, today string, parts []Part) error {
	if today == "" {
		return nil
	}
	var names map[string]int64
	if err := with(ctx, today, reading, func(old *conn) (err error) {
		if n, e := sealedIn(ctx, old, parts); e == nil && n == 0 {
			return nil
		}
		names, err = knownKeys(ctx, old) // also where it has not gone through the steps of these parts
		return err
	}); err != nil || len(names) == 0 {
		return nil //nolint:nilerr // damaged further in: the next CheckKey notes the key again
	}
	return noteKeys(ctx, c, names, false)
}
