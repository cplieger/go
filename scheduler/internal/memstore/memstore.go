// Package memstore is the in-memory scheduler.Records behind memrecords,
// with the controls this module's own tests drive: Fail and Count inject and
// count a store's failures, Crash and Reopen answer what a restart would
// open, and All reads every record held. It has no durability: every record,
// history included, is lost when the process exits.
package memstore

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/scheduler/v3"
)

// Op names one Records method, for Fail and Count.
type Op string

// The Records methods.
const (
	OpInsert   Op = "Insert"
	OpPut      Op = "Put"
	OpEnd      Op = "End"
	OpGet      Op = "Get"
	OpByKey    Op = "ByKey"
	OpDismiss  Op = "Dismiss"
	OpLive     Op = "Live"
	OpHistory  Op = "History"
	OpLastEnds Op = "LastEnds"
)

// ErrNotRunning is EndIn's answer for a record that is not running.
var ErrNotRunning = errors.New("memstore: record not running")

// ErrLimit is History's answer for a Limit below 1.
var ErrLimit = errors.New("memstore: a page limit is at least 1")

// ErrID is Insert's answer for a record id outside scheduler.ID's grammar.
var ErrID = errors.New("memstore: a record id is 32 lowercase hex digits")

// The live view's bounds.
const (
	liveMaxAge  = 15 * time.Minute
	liveMaxDone = 50
)

// maxLastEnds is how many scopes LastEnds keeps, the oldest end going first.
const maxLastEnds = 10_000

// idLen is scheduler.ID's width, and cursorLen the bound cursor's: a
// direction byte, the store's own key, the query's digest and the anchor id.
const (
	idLen     = 32
	keyLen    = 16
	digestLen = 16
	cursorLen = 1 + keyLen + digestLen + idLen
)

// storeGen numbers the stores this process opened, so each one's cursors
// name it and no other store's token resolves against it.
var storeGen atomic.Uint64

// Store is the in-memory Records. The zero value is not usable; call New.
type Store struct {
	recs     map[scheduler.ID]scheduler.Record
	fail     map[Op]error
	calls    map[Op]int
	lastEnds map[scheduler.ScheduledScope]scheduler.LastEnd
	log      *slog.Logger
	key      string
	order    []scheduler.ID
	capacity int
	mu       sync.Mutex
}

var _ scheduler.Records = (*Store)(nil)

// New answers an empty store with no bound.
func New() *Store {
	return &Store{
		recs:     map[scheduler.ID]scheduler.Record{},
		fail:     map[Op]error{},
		calls:    map[Op]int{},
		lastEnds: map[scheduler.ScheduledScope]scheduler.LastEnd{},
		log:      slog.Default(),
		key:      fmt.Sprintf("%0*x", keyLen, storeGen.Add(1)),
	}
}

// Logger sets where EndIn logs; nil selects slog.Default.
func (s *Store) Logger(l *slog.Logger) {
	if l == nil {
		l = slog.Default()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = l
}

// Fail makes every later call of op answer err without touching the store;
// a nil err clears it.
func (s *Store) Fail(op Op, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		delete(s.fail, op)
		return
	}
	s.fail[op] = err
}

// Capacity bounds the store at n records: an Insert that would hold more
// answers scheduler.ErrCapacity and writes nothing. Zero lifts the bound.
func (s *Store) Capacity(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.capacity = n
}

// Count answers how many times op was called, failed calls included.
func (s *Store) Count(op Op) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[op]
}

// All answers every record in insert order.
func (s *Store) All() []scheduler.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]scheduler.Record, 0, len(s.order))
	for _, id := range s.order {
		r := s.recs[id]
		out = append(out, clone(&r))
	}
	return out
}

// EndIn writes e as id's end closed by scheduler.CloseEnd, as a kind's own
// commit does through its store, logging what it cut at ERROR:
// ErrNotRunning for a record that is not running, writing nothing. It logs
// with the store's lock released, so the logger may read the store.
func (s *Store) EndIn(id scheduler.ID, e scheduler.End) error {
	s.mu.Lock()
	r, ok := s.recs[id]
	if !ok || r.State != scheduler.StateRunning {
		s.mu.Unlock()
		return ErrNotRunning
	}
	var cut scheduler.Cut
	r.Lines, e, cut = scheduler.CloseEnd(r.Lines, e)
	s.end(&r, e)
	log := s.log
	s.mu.Unlock()
	if cut != (scheduler.Cut{}) {
		log.Error("job end cut to its bounds",
			"reasons_dropped", cut.Reasons, "facts_bytes", cut.FactsBytes)
	}
	return nil
}

// Crash answers a new store holding a copy of every committed record and of
// the last-end index, with no failure or bound set: the file a restart
// opens. Its cursors are its own, so this store's are not its to resolve.
func (s *Store) Crash() *Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := New()
	c.order = slices.Clone(s.order)
	c.lastEnds = maps.Clone(s.lastEnds)
	for id := range s.recs {
		r := s.recs[id]
		c.recs[id] = clone(&r)
	}
	return c
}

// Reopen does what a store does when it opens after a restart: every queued or
// running record ends interrupted, and each of its lines that had not ended
// goes to review with reason interrupted.
func (s *Store) Reopen() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.order {
		r := s.recs[id]
		if r.State == scheduler.StateEnded {
			continue
		}
		for i, l := range r.Lines {
			if l.State == scheduler.LineQueued || l.State == scheduler.LineRunning {
				r.Lines[i] = scheduler.Line{State: scheduler.LineReview, Reason: scheduler.ReasonInterrupted}
			}
		}
		s.end(&r, scheduler.End{Result: scheduler.ResultInterrupted})
	}
}

// Insert writes r holding key, stamping QueuedAt and the key's Until at the
// wall time. A key some record already holds, whose window has not passed,
// answers that record and true, writing nothing; a zero window never
// passes. ErrID answers an id outside scheduler.ID's grammar.
func (s *Store) Insert(_ context.Context, r scheduler.Record, key *scheduler.Key) (scheduler.Record, bool, error) { //nolint:gocritic // hugeParam: the scheduler.Records signature
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.call(OpInsert); err != nil {
		return scheduler.Record{}, false, err
	}
	if !validID(r.ID) {
		return scheduler.Record{}, false, ErrID
	}
	if key != nil {
		if old, ok := s.byKey(key.Credential, key.Row, key.Key); ok {
			return clone(&old), true, nil
		}
	}
	if _, ok := s.recs[r.ID]; ok {
		return scheduler.Record{}, false, errors.New("memstore: duplicate id")
	}
	if s.capacity > 0 && len(s.recs) >= s.capacity {
		return scheduler.Record{}, false, scheduler.ErrCapacity
	}
	r = clone(&r)
	r.QueuedAt, r.StartedAt, r.EndedAt = time.Now(), time.Time{}, time.Time{}
	r.Key = nil
	if key != nil {
		k := *key
		k.Until = r.QueuedAt.Add(k.Window)
		r.Key = &k
	}
	s.recs[r.ID] = r
	s.order = append(s.order, r.ID)
	return clone(&r), false, nil
}

// Put writes r over the stored record at the stored Rev plus one, whatever
// r.Rev says, unless the stored record has ended; then it writes nothing and
// answers nil. A stored skipped line r holds in review stays skipped. It
// stamps StartedAt and each newly reached phase at the wall time and keeps
// the stored stamps.
func (s *Store) Put(_ context.Context, r scheduler.Record) error { //nolint:gocritic // hugeParam: the scheduler.Records signature
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.call(OpPut); err != nil {
		return err
	}
	old, ok := s.recs[r.ID]
	if !ok {
		return scheduler.ErrUnknownJob
	}
	if old.State == scheduler.StateEnded {
		return nil
	}
	r = clone(&r)
	now := time.Now()
	r.Rev = old.Rev + 1
	r.QueuedAt, r.StartedAt, r.EndedAt = old.QueuedAt, old.StartedAt, old.EndedAt
	if r.StartedAt.IsZero() && r.State == scheduler.StateRunning {
		r.StartedAt = now
	}
	for i := range min(len(r.Lines), len(old.Lines)) {
		if old.Lines[i].State == scheduler.LineSkipped && r.Lines[i].State == scheduler.LineReview {
			r.Lines[i] = old.Lines[i]
		}
	}
	for i, p := range r.Phases {
		r.Phases[i].At = now
		if j := slices.IndexFunc(old.Phases, func(o scheduler.PhaseAt) bool { return o.Phase == p.Phase }); j >= 0 {
			r.Phases[i].At = old.Phases[j].At
		}
	}
	s.recs[r.ID] = r
	return nil
}

// End writes e unless the record already has an end and answers the stored
// record either way.
func (s *Store) End(_ context.Context, id scheduler.ID, e scheduler.End) (scheduler.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.call(OpEnd); err != nil {
		return scheduler.Record{}, err
	}
	r, ok := s.recs[id]
	if !ok {
		return scheduler.Record{}, scheduler.ErrUnknownJob
	}
	if r.End == nil {
		s.end(&r, e)
	}
	return clone(&r), nil
}

// Get answers the record of id.
func (s *Store) Get(_ context.Context, id scheduler.ID) (scheduler.Record, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.call(OpGet); err != nil {
		return scheduler.Record{}, false, err
	}
	r, ok := s.recs[id]
	if !ok {
		return scheduler.Record{}, false, nil
	}
	return clone(&r), true, nil
}

// ByKey answers the record holding the idempotency key of credential on row,
// until that key's window has passed; a zero window never passes.
func (s *Store) ByKey(_ context.Context, credential, row, key string) (scheduler.Record, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.call(OpByKey); err != nil {
		return scheduler.Record{}, false, err
	}
	r, ok := s.byKey(credential, row, key)
	if !ok {
		return scheduler.Record{}, false, nil
	}
	return clone(&r), true, nil
}

// Dismiss moves line from review to skipped, keeping its reason and facts,
// and leaves the record's end as it was. A line in range that is not in
// review is left as it is and answers nil, so a repeat answers as the first
// did.
func (s *Store) Dismiss(_ context.Context, id scheduler.ID, line int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.call(OpDismiss); err != nil {
		return err
	}
	r, ok := s.recs[id]
	if !ok {
		return scheduler.ErrUnknownJob
	}
	if line < 0 || line >= len(r.Lines) {
		return scheduler.ErrUnknownLine
	}
	if r.Lines[line].State != scheduler.LineReview {
		return nil
	}
	r.Lines[line].State = scheduler.LineSkipped
	r.Rev++
	s.recs[id] = r
	return nil
}

// Live answers the queued and running records in insert order, then the
// newest 50 records that ended in the 15 minutes before now, newest first.
func (s *Store) Live(_ context.Context, now time.Time) ([]scheduler.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.call(OpLive); err != nil {
		return nil, err
	}
	var live, ended []scheduler.Record
	for _, id := range s.order {
		r := s.recs[id]
		switch {
		case r.State != scheduler.StateEnded:
			live = append(live, clone(&r))
		case !r.EndedAt.Before(now.Add(-liveMaxAge)):
			ended = append(ended, clone(&r))
		}
	}
	sortNewest(ended)
	if len(ended) > liveMaxDone {
		ended = ended[:liveMaxDone]
	}
	return append(live, ended...), nil
}

// History answers the page of the ended records of kinds (none for every
// kind), newest first. A cursor is opaque and bound to the store that
// answered it, to the set of kinds and to the direction it was answered for;
// scheduler.ErrCursorInvalid answers one bound otherwise, one naming no ended
// record of the set, one naming the set's oldest, since no page resumes after
// it, and one of the wrong shape; ErrLimit a Limit below 1.
func (s *Store) History(_ context.Context, kinds []scheduler.Kind, page scheduler.Page) (scheduler.List[scheduler.Record], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.call(OpHistory); err != nil {
		return scheduler.List[scheduler.Record]{}, err
	}
	if page.Limit < 1 {
		return scheduler.List[scheduler.Record]{}, ErrLimit
	}
	query := querySet(kinds)
	var ended []scheduler.Record
	for _, id := range s.order {
		r := s.recs[id]
		if r.State == scheduler.StateEnded && (len(query) == 0 || slices.Contains(query, r.Kind)) {
			ended = append(ended, r)
		}
	}
	sortNewest(ended)
	start, err := s.pageStart(ended, query, page)
	if err != nil {
		return scheduler.List[scheduler.Record]{}, err
	}
	end := start + min(page.Limit, len(ended)-start)
	l := scheduler.List[scheduler.Record]{
		Items:  make([]scheduler.Record, 0, end-start),
		Offset: int64(start),
		Total:  int64(len(ended)),
	}
	for i := start; i < end; i++ {
		l.Items = append(l.Items, clone(&ended[i]))
	}
	if end < len(ended) {
		l.NextCursor = s.cursor("n", query, ended[end-1].ID)
	}
	if start > 0 {
		l.PrevCursor = s.cursor("p", query, ended[start].ID)
	}
	return l, nil
}

// cursor answers the position token for dir, the query set and the anchor
// record id. s.mu is held.
func (s *Store) cursor(dir string, query []scheduler.Kind, anchor scheduler.ID) string {
	return dir + s.key + queryDigest(query) + string(anchor)
}

// pageStart answers the index of page's first record in ended. A cursor must
// be this store's, for this query set and this direction, and must name a record
// a page resumes from; nothing else is a position this read can use. s.mu is
// held.
func (s *Store) pageStart(ended []scheduler.Record, query []scheduler.Kind, page scheduler.Page) (int, error) {
	if page.Cursor == "" {
		return 0, nil
	}
	if len(page.Cursor) != cursorLen || !hexRun(page.Cursor[1:]) {
		return 0, scheduler.ErrCursorInvalid
	}
	dir := page.Cursor[:1]
	if dir != "n" && dir != "p" {
		return 0, scheduler.ErrCursorInvalid
	}
	if page.Cursor[1:1+keyLen] != s.key {
		return 0, scheduler.ErrCursorInvalid
	}
	if page.Cursor[1+keyLen:1+keyLen+digestLen] != queryDigest(query) {
		return 0, scheduler.ErrCursorInvalid
	}
	if (dir == "p") != page.Backward {
		return 0, scheduler.ErrCursorInvalid
	}
	id := page.Cursor[1+keyLen+digestLen:]
	at := slices.IndexFunc(ended, func(r scheduler.Record) bool { return string(r.ID) == id })
	switch {
	case at < 0:
		return 0, scheduler.ErrCursorInvalid
	case dir == "n" && at+1 >= len(ended):
		// History answers a next cursor only for a page that ends before the
		// last record, so one naming the last is a cursor it cannot use.
		return 0, scheduler.ErrCursorInvalid
	case dir == "n":
		return at + 1, nil
	default:
		return max(at-page.Limit, 0), nil
	}
}

// queryDigest answers the fixed-width digest of query, a querySet answer;
// each kind is length-prefixed, so no two sets share an encoding.
func queryDigest(query []scheduler.Kind) string {
	h := sha256.New()
	for _, k := range query {
		h.Write([]byte(strconv.Itoa(len(k)) + ":" + string(k)))
	}
	return hex.EncodeToString(h.Sum(nil))[:digestLen]
}

// querySet answers kinds sorted with repeats dropped, so the set, not its
// spelling, is the query.
func querySet(kinds []scheduler.Kind) []scheduler.Kind {
	return slices.Compact(slices.Sorted(slices.Values(kinds)))
}

// hexRun answers whether s is lowercase hex throughout.
func hexRun(s string) bool {
	for _, c := range []byte(s) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validID answers whether id keeps scheduler.ID's grammar.
func validID(id scheduler.ID) bool {
	return len(id) == idLen && hexRun(string(id))
}

// LastEnds answers each kind and scope's last moving end: of the ends of
// records that started and did not end cancelled or interrupted, the one
// scheduler.LastEnd.Supersedes puts last. It answers every scope, scheduled
// or not, so the executor can apply covering, for up to 10,000 scopes, the
// oldest end going first.
func (s *Store) LastEnds(_ context.Context) (map[scheduler.ScheduledScope]scheduler.LastEnd, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.call(OpLastEnds); err != nil {
		return nil, err
	}
	return maps.Clone(s.lastEnds), nil
}

// call counts op and answers its injected failure. s.mu is held.
func (s *Store) call(op Op) error {
	s.calls[op]++
	return s.fail[op]
}

// end ends r with e at the wall time, stores it and files its scope's last
// moving end. s.mu is held.
func (s *Store) end(r *scheduler.Record, e scheduler.End) {
	e.Reasons = slices.Clone(e.Reasons)
	e.Facts = slices.Clone(e.Facts)
	r.End = &e
	r.State = scheduler.StateEnded
	r.EndedAt = time.Now()
	r.Rev++
	s.recs[r.ID] = *r
	s.fileLastEnd(r)
}

// fileLastEnd holds r's scope's last moving end, dropping the oldest end
// once the index would keep more than maxLastEnds scopes. s.mu is held.
func (s *Store) fileLastEnd(r *scheduler.Record) {
	if r.StartedAt.IsZero() ||
		r.End.Result == scheduler.ResultCancelled || r.End.Result == scheduler.ResultInterrupted {
		return
	}
	k := scheduler.ScheduledScope{Kind: r.Kind, Scope: r.Scope}
	le := scheduler.LastEnd{At: r.EndedAt, Result: r.End.Result}
	if old, ok := s.lastEnds[k]; ok && !le.Supersedes(old) {
		return
	}
	s.lastEnds[k] = le
	if len(s.lastEnds) <= maxLastEnds {
		return
	}
	oldest, at := k, le.At
	for scope, held := range s.lastEnds {
		if held.At.Before(at) || (held.At.Equal(at) && scopeBefore(scope, oldest)) {
			oldest, at = scope, held.At
		}
	}
	delete(s.lastEnds, oldest)
}

// scopeBefore orders two scopes by Kind then Scope. It is the tie-break the
// executor's own end bound uses, so at one instant every store drops the same
// scope; ranging a map here would pick by iteration order instead.
func scopeBefore(a, b scheduler.ScheduledScope) bool {
	return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Scope, b.Scope)) < 0
}

// byKey answers the record holding the key of credential on row whose window
// has not passed. s.mu is held.
func (s *Store) byKey(credential, row, key string) (scheduler.Record, bool) {
	now := time.Now()
	for _, id := range s.order {
		r := s.recs[id]
		k := r.Key
		if k == nil || k.Credential != credential || k.Row != row || k.Key != key {
			continue
		}
		if k.Window > 0 && !k.Until.After(now) {
			continue
		}
		return r, true
	}
	return scheduler.Record{}, false
}

func sortNewest(rs []scheduler.Record) {
	slices.SortStableFunc(rs, func(a, b scheduler.Record) int {
		return cmp.Or(b.EndedAt.Compare(a.EndedAt), cmp.Compare(b.ID, a.ID))
	})
}

// clone deep-copies *p, so no caller shares the store's slices or pointers.
func clone(p *scheduler.Record) scheduler.Record {
	r := *p
	r.Payload = slices.Clone(r.Payload)
	r.Phases = slices.Clone(r.Phases)
	if r.Lines != nil {
		lines := make([]scheduler.Line, len(r.Lines))
		for i, l := range r.Lines {
			l.Facts = slices.Clone(l.Facts)
			lines[i] = l
		}
		r.Lines = lines
	}
	if r.End != nil {
		e := *r.End
		e.Reasons = slices.Clone(e.Reasons)
		e.Facts = slices.Clone(e.Facts)
		r.End = &e
	}
	if r.Key != nil {
		k := *r.Key
		r.Key = &k
	}
	return r
}
