// Package memrecords is a scheduler.Records held in memory. It has no
// durability: every record, history included, is lost when the process
// exits, so an app whose history must survive a restart uses a durable
// store. Capacity bounds what it holds and EndIn writes an end as a kind's
// own commit does through its store, for tests of code built on the
// executor.
package memrecords

import (
	"context"
	"log/slog"
	"time"

	"github.com/cplieger/go/scheduler/v3"
	"github.com/cplieger/go/scheduler/v3/internal/memstore"
)

// ErrNotRunning is EndIn's answer for a record that is not running.
var ErrNotRunning = memstore.ErrNotRunning

// ErrLimit is History's answer for a Limit below 1.
var ErrLimit = memstore.ErrLimit

// ErrID is Insert's answer for a record id outside scheduler.ID's grammar.
var ErrID = memstore.ErrID

// Store is the in-memory Records. The zero value is not usable; call New.
type Store struct {
	s *memstore.Store
}

var _ scheduler.Records = (*Store)(nil)

// New answers an empty store with no bound.
func New() *Store { return &Store{s: memstore.New()} }

// Logger sets where EndIn logs; nil selects slog.Default.
func (s *Store) Logger(l *slog.Logger) { s.s.Logger(l) }

// Capacity bounds the store at n records: an Insert that would hold more
// answers scheduler.ErrCapacity and writes nothing. Zero lifts the bound.
func (s *Store) Capacity(n int) { s.s.Capacity(n) }

// EndIn writes e as id's end closed by scheduler.CloseEnd, as a kind's own
// commit does through its store, logging what it cut at ERROR:
// ErrNotRunning for a record that is not running, writing nothing. It logs
// with the store's lock released, so the logger may read the store.
func (s *Store) EndIn(id scheduler.ID, e scheduler.End) error { return s.s.EndIn(id, e) }

// Insert writes r holding key, stamping QueuedAt and the key's Until at the
// wall time. A key some record already holds, whose window has not passed,
// answers that record and true, writing nothing; a zero window never
// passes. ErrID answers an id outside scheduler.ID's grammar.
func (s *Store) Insert(ctx context.Context, r scheduler.Record, key *scheduler.Key) (scheduler.Record, bool, error) { //nolint:gocritic // hugeParam: the scheduler.Records signature
	return s.s.Insert(ctx, r, key)
}

// Put writes r over the stored record at the stored Rev plus one, whatever
// r.Rev says, unless the stored record has ended; then it writes nothing and
// answers nil. A stored skipped line r holds in review stays skipped. It
// stamps StartedAt and each newly reached phase at the wall time and keeps
// the stored stamps.
func (s *Store) Put(ctx context.Context, r scheduler.Record) error { //nolint:gocritic // hugeParam: the scheduler.Records signature
	return s.s.Put(ctx, r)
}

// End writes e unless the record already has an end and answers the stored
// record either way.
func (s *Store) End(ctx context.Context, id scheduler.ID, e scheduler.End) (scheduler.Record, error) {
	return s.s.End(ctx, id, e)
}

// Get answers the record of id.
func (s *Store) Get(ctx context.Context, id scheduler.ID) (scheduler.Record, bool, error) {
	return s.s.Get(ctx, id)
}

// ByKey answers the record holding the idempotency key of credential on row,
// until that key's window has passed; a zero window never passes.
func (s *Store) ByKey(ctx context.Context, credential, row, key string) (scheduler.Record, bool, error) {
	return s.s.ByKey(ctx, credential, row, key)
}

// Dismiss moves line from review to skipped, keeping its reason and facts,
// and leaves the record's end as it was. A line in range that is not in
// review is left as it is and answers nil, so a repeat answers as the first
// did.
func (s *Store) Dismiss(ctx context.Context, id scheduler.ID, line int) error {
	return s.s.Dismiss(ctx, id, line)
}

// Live answers the queued and running records in insert order, then the
// newest 50 records that ended in the 15 minutes before now, newest first.
func (s *Store) Live(ctx context.Context, now time.Time) ([]scheduler.Record, error) {
	return s.s.Live(ctx, now)
}

// History answers the page of the ended records of kinds (none for every
// kind), newest first. A cursor is opaque and bound to the store that
// answered it, to the set of kinds and to the direction it was answered for;
// scheduler.ErrCursorInvalid answers one bound otherwise, one naming no ended
// record of the set, one naming the set's oldest, since no page resumes after
// it, and one of the wrong shape; ErrLimit a Limit below 1.
func (s *Store) History(ctx context.Context, kinds []scheduler.Kind, page scheduler.Page) (scheduler.List[scheduler.Record], error) {
	return s.s.History(ctx, kinds, page)
}

// LastEnds answers each kind and scope's last moving end: of the ends of
// records that started and did not end cancelled or interrupted, the one
// scheduler.LastEnd.Supersedes puts last. It answers every scope, scheduled
// or not, so the executor can apply covering, for up to 10,000 scopes, the
// oldest end going first.
func (s *Store) LastEnds(ctx context.Context) (map[scheduler.ScheduledScope]scheduler.LastEnd, error) {
	return s.s.LastEnds(ctx)
}
