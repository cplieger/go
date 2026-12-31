package needsapi

import (
	"context"
	"database/sql"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore"
)

// settling is for how long after a start what is not there does not count as over: an app
// finds some conditions only after its first tries.
const settling = 15 * time.Minute

// firstSight is what this start of the app knows of the conditions.
type firstSight struct {
	start time.Time
	last  map[key]time.Time // the Since of each at the last look, zero where nobody could ask yet
	mu    sync.Mutex        // held for a whole look, so that they come one after the other
}

// Conditions are those of [Config.Conditions], each with the time at which it was first seen,
// also before a restart. An app that starts again knows only since when it knows itself, and
// a mute would end with each update. One begins anew when a look could ask and did not find
// it, or when the app says so by another Since. An app with a list of its own takes them
// from here, and its status can too. Beside an error of the store they are as the app has
// them.
func (n *Needs[C]) Conditions(ctx context.Context) (active []health.Condition, unasked []string, err error) {
	n.first.mu.Lock()
	defer n.first.mu.Unlock()
	active, unasked, err = n.c.Conditions(ctx)
	if err != nil {
		return active, unasked, err
	}
	was, err := n.stored(ctx)
	if err != nil {
		return active, unasked, err
	}
	active = slices.Clone(active) // the app may keep its own
	is, last := n.first.compare(active, unasked, was)
	for i := range active {
		active[i].Since = is[key{active[i].Code, active[i].ID}]
	}
	// Where the disk takes nothing now, the next look tries again.
	if maps.EqualFunc(was, is, time.Time.Equal) || n.keep(ctx, was, is) == nil {
		n.first.last = last
	}
	return active, unasked, nil
}

// compare answers since when each condition is there, by what was stored, and what the next
// look has to know of this one.
func (f *firstSight) compare(active []health.Condition, unasked []string, was map[key]time.Time) (is, last map[key]time.Time) {
	is, last = maps.Clone(was), map[key]time.Time{}
	for i := range active {
		c := &active[i]
		k := key{c.Code, c.ID}
		last[k] = c.Since
		first, known := was[k]
		if !known || f.anew(k, c.Since) || c.Since.Before(first) {
			is[k] = c.Since
		}
	}
	for k := range was {
		_, there := last[k]
		switch {
		case there:
		case slices.Contains(unasked, k.code):
			last[k] = time.Time{}
		case time.Since(f.start) < settling:
			last[k] = f.last[k]
		default:
			delete(is, k)
		}
	}
	return is, last
}

// anew reports that a condition is another one than at the last look. At the first look after
// a start nobody can tell, so it is the same.
func (f *firstSight) anew(k key, since time.Time) bool {
	before, looked := f.last[k]
	return f.last != nil && (!looked || !before.IsZero() && !before.Equal(since))
}

func (n *Needs[C]) stored(ctx context.Context) (map[key]time.Time, error) {
	db, err := n.db()
	if err != nil {
		return nil, err
	}
	all := map[key]time.Time{}
	err = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		return sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
			var k key
			var since int64
			e := r.Scan(&k.code, &k.id, &since)
			all[k] = time.UnixMilli(since).UTC()
			return e
		}, "select code, id, since from needs_first")
	})
	return all, err
}

// keep writes what is new in is over was.
func (n *Needs[C]) keep(ctx context.Context, was, is map[key]time.Time) error {
	return n.save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		var err error
		for k := range was {
			if _, there := is[k]; !there && err == nil {
				_, err = tx.ExecContext(ctx, "delete from needs_first where code = ? and id = ?", k.code, k.id)
			}
		}
		for k, since := range is {
			if before, there := was[k]; err == nil && (!there || !before.Equal(since)) {
				_, err = tx.ExecContext(ctx, "insert or replace into needs_first values(?, ?, ?)", k.code, k.id, since.UnixMilli())
			}
		}
		return err
	})
}
