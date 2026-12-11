package httpwire

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/slogx"
)

// defaultRowBudget is a Keyed run's budget when the server sets no
// WriteTimeout.
const defaultRowBudget = 2 * time.Minute

// storeTimeout bounds each store call the binder makes outside a request.
const storeTimeout = 10 * time.Second

// sweepEvery is how often the binder asks its store to sweep.
const sweepEvery = time.Hour

// The lookup-only claims an arrival past MaxPerCredential or maxEntries
// may take, per credential and overall.
const (
	spareCred = 16
	spareAll  = 1000
)

// keyedRuns holds every Keyed row's claims, one per (row, key), beside the
// store of settled answers.
type keyedRuns struct {
	claims  map[[32]byte]*claim // by HolderSum
	byCred  map[[32]byte]int    // counted claims by CredentialSum
	spares  map[[32]byte]int    // lookup-only claims by CredentialSum
	store   IdempotencyStore
	observe func(IdempotencyEvent)
	stale   map[string]bool // rows whose stale record was logged
	// last is the binder's time: never behind the store's mark or any
	// time the binder handed out.
	last  time.Time
	swept time.Time // monotonic
	// sweeping is open while a sweep runs; sweepGen counts the sweeps
	// started, so a lookup sees one that began during it.
	sweeping   chan struct{}
	lim        idemLimits
	sweepGen   uint64
	spareCount int
	mu         sync.Mutex
}

// claim holds one (row, key) from its installation through its lookup
// and, once admitted, its run. ev is set before looked closes and out
// before done closes. A run settled with no record of its own leaves its
// claim as a hold until the run's Expires, counted as the run was.
type claim struct {
	looked  chan struct{}
	done    chan struct{}
	out     settled
	until   time.Time        // a hold's end, under keyedRuns.mu
	end     time.Time        // the run's row deadline, under keyedRuns.mu
	runID   string           // the run's request id, under keyedRuns.mu
	waiting []IdempotencyKey // arrivals waiting on the lookup, under keyedRuns.mu
	ev      lookupResult
	slot    [32]byte
	fp      [32]byte
	cred    [32]byte
	looking bool // under keyedRuns.mu
	held    bool // under keyedRuns.mu
	spare   bool // a lookup-only claim, never admitted
}

// settled is a run's published outcome: the record that answers it, or
// the refusal that does.
type settled struct {
	rec *KeptAnswer
	err *Error
}

// lookupResult is what one lookup read for its (row, key) at the binder's
// time at: a record under recSlot, a holder naming another slot, a store
// that did not answer, or nothing, which admits the installer.
type lookupResult struct {
	at      time.Time
	rec     KeptAnswer
	recSlot [32]byte
	holder  [32]byte
	found   bool
	held    bool
	failed  bool
	broke   bool // a store call panicked
	admit   bool
}

type claimState uint8

const (
	claimMine claimState = iota + 1
	claimWait
	claimJoin
	claimHeld
	claimReused
	claimOtherSlot
	claimFull
)

// boundStores holds every store a successful New was given, for the
// process's life: one store value has one admission authority.
var boundStores = struct {
	m  map[IdempotencyStore]bool
	mu sync.Mutex
}{m: map[IdempotencyStore]bool{}}

// storeProblem names what makes s unusable as a Keyed table's store.
func storeProblem(s IdempotencyStore) string {
	v := reflect.ValueOf(s)
	switch {
	case s == nil || v.Kind() == reflect.Pointer && v.IsNil():
		return "a table with a Keyed row needs IdempotencyOptions.Store"
	case v.Kind() != reflect.Pointer:
		return "IdempotencyOptions.Store is a " + v.Type().String() + ", not a pointer"
	case v.Type().Elem().Size() == 0:
		return "IdempotencyOptions.Store points to a zero-size " + v.Type().Elem().String() + ", whose pointers may share an address"
	}
	return ""
}

// bindStore binds s for the process's life, refusing a store another New
// bound, then reads its mark and sweeps it; on an error it binds nothing.
// A failed sweep is logged, as the hourly one is.
func bindStore(s IdempotencyStore, now time.Time, log *slog.Logger) (mark time.Time, err error) {
	boundStores.mu.Lock()
	if boundStores.m[s] {
		boundStores.mu.Unlock()
		return time.Time{}, errors.New("httpwire: IdempotencyOptions.Store is bound to another API")
	}
	boundStores.m[s] = true
	boundStores.mu.Unlock()
	defer func() {
		if err != nil {
			boundStores.mu.Lock()
			delete(boundStores.m, s)
			boundStores.mu.Unlock()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), storeTimeout)
	defer cancel()
	if mark, err = s.Mark(ctx); err != nil {
		return time.Time{}, fmt.Errorf("httpwire: the idempotency store's mark: %w", err)
	}
	if err := s.Sweep(ctx, latest(now, mark)); err != nil {
		log.ErrorContext(ctx, "httpwire: the idempotency store could not sweep", "error_type", errType(err))
	}
	return mark, nil
}

func latest(a, b time.Time) time.Time {
	a, b = wholeMilli(a), wholeMilli(b)
	if b.After(a) {
		return b
	}
	return a
}

// wholeMilli rounds t up to a whole millisecond with no monotonic reading,
// so every time the binder hands a store survives a millisecond column.
func wholeMilli(t time.Time) time.Time {
	t = t.Round(0)
	if d := t.Truncate(time.Millisecond); d.Before(t) {
		return d.Add(time.Millisecond)
	}
	return t
}

func newKeyedRuns(o IdempotencyOptions, l idemLimits, mark time.Time) *keyedRuns {
	return &keyedRuns{
		claims: map[[32]byte]*claim{}, byCred: map[[32]byte]int{}, spares: map[[32]byte]int{}, store: o.Store, observe: o.Observer,
		stale: map[string]bool{}, lim: l, last: wholeMilli(mark), swept: time.Now(),
	}
}

// now answers the binder's time: the greatest of the wall clock, the
// latest time it answered and the store's mark, so it never runs back
// over the store's history.
func (s *keyedRuns) now() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nowLocked()
}

func (s *keyedRuns) nowLocked() time.Time {
	s.last = latest(time.Now(), s.last)
	return s.last
}

// dropHolds releases every hold past its end; the caller holds s.mu.
func (s *keyedRuns) dropHolds() {
	now := s.nowLocked()
	for hs, c := range s.claims {
		if c.held && !now.Before(c.until) {
			s.drop(hs, c)
		}
	}
}

// sweepDue asks the store to sweep once sweepEvery has passed since the
// last sweep, one sweep at a time.
func (a *API) sweepDue(ctx context.Context) {
	s := a.idem
	s.mu.Lock()
	due := s.sweeping == nil && time.Since(s.swept) >= sweepEvery
	if due {
		s.sweeping = make(chan struct{})
		s.sweepGen++
	}
	s.mu.Unlock()
	if !due {
		return
	}
	defer func() {
		s.mu.Lock()
		close(s.sweeping)
		s.sweeping, s.swept = nil, time.Now()
		s.dropHolds()
		s.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if err := s.store.Sweep(ctx, s.now()); err != nil {
		a.log().ErrorContext(ctx, "httpwire: the idempotency store could not sweep", "error_type", errType(err))
	}
}

// sweepIdle waits until no sweep runs, answering the count of sweeps
// started.
func (s *keyedRuns) sweepIdle(ctx context.Context) (uint64, error) {
	for {
		s.mu.Lock()
		ch, gen := s.sweeping, s.sweepGen
		s.mu.Unlock()
		if ch == nil {
			return gen, nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
}

func (s *keyedRuns) sweptSince(gen uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sweepGen != gen
}

// claim answers what an arrival for k on (row, key) hs meets: a lookup in
// flight to wait on, a hold, an admitted run to join or refuse by slot and
// fingerprint, or a claim of its own, counted toward its credential's
// bounds or taken from the reserve; past both it is full.
func (s *keyedRuns) claim(hs, fp [32]byte, k IdempotencyKey) (*claim, claimState) {
	sum, cred := k.Sum(), CredentialSum(k.Credential)
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.claims[hs]; c != nil && c.held && !s.nowLocked().Before(c.until) {
		s.drop(hs, c)
	}
	if c := s.claims[hs]; c != nil {
		switch {
		case c.looking:
			c.waiting = append(c.waiting, k)
			return c, claimWait
		case c.slot != sum:
			return nil, claimOtherSlot
		case c.held:
			return c, claimHeld
		case c.fp != fp:
			return nil, claimReused
		}
		return c, claimJoin
	}
	c := &claim{slot: sum, fp: fp, cred: cred, looking: true, looked: make(chan struct{}), done: make(chan struct{})}
	switch {
	case s.byCred[cred] < s.lim.perCred && len(s.claims)-s.spareCount < maxEntries:
		s.byCred[cred]++
	case s.spares[cred] < spareCred && s.spareCount < spareAll:
		c.spare = true
		s.spares[cred]++
		s.spareCount++
	default:
		return nil, claimFull
	}
	s.claims[hs] = c
	return c, claimMine
}

// waiterOn answers the key of an arrival waiting on c whose slot is slot.
func (s *keyedRuns) waiterOn(c *claim, slot [32]byte) (IdempotencyKey, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range c.waiting {
		if k.Sum() == slot {
			return k, true
		}
	}
	return IdempotencyKey{}, false
}

// endLookup publishes c's lookup to its waiters. An admitted claim stays
// for its run; any other is released.
func (s *keyedRuns) endLookup(hs [32]byte, c *claim, ev *lookupResult, admitted bool) {
	s.mu.Lock()
	c.ev, c.looking, c.waiting = *ev, false, nil
	if !admitted {
		s.drop(hs, c)
	}
	s.mu.Unlock()
	close(c.looked)
	if !admitted {
		close(c.done)
	}
}

// publish settles c's run with out. A record of the run's own releases
// the claim; a hold stays until until. Either way out is published before
// any release.
func (s *keyedRuns) publish(hs [32]byte, c *claim, out settled, hold bool, until time.Time) {
	s.mu.Lock()
	c.out = out
	if hold {
		c.held, c.until = true, until
	} else {
		s.drop(hs, c)
	}
	s.mu.Unlock()
	close(c.done)
}

// drop removes c and its count; the caller holds s.mu.
func (s *keyedRuns) drop(hs [32]byte, c *claim) {
	delete(s.claims, hs)
	counts := s.byCred
	if c.spare {
		counts = s.spares
		s.spareCount--
	}
	counts[c.cred]--
	if counts[c.cred] == 0 {
		delete(counts, c.cred)
	}
}

func (s *keyedRuns) setRun(c *claim, end time.Time, runID string) {
	s.mu.Lock()
	c.end, c.runID = end, runID
	s.mu.Unlock()
}

// untilEnd is the wait before c's run reaches its row deadline, at least
// 1 ms, so every idempotency_in_flight carries retry_after_ms.
func (s *keyedRuns) untilEnd(c *claim) time.Duration {
	s.mu.Lock()
	end := c.end
	s.mu.Unlock()
	return max(time.Until(end), time.Millisecond)
}

func (s *keyedRuns) event(row string, o IdempotencyOutcome) {
	if s.observe != nil {
		s.observe(IdempotencyEvent{Row: row, Outcome: o})
	}
}

// keyed runs a Keyed row's request at most once per slot. One claim per
// (row, key) is installed before the lookup; an arrival meeting a lookup
// in flight is answered from what it read, and one meeting a run joins or
// is refused by slot and fingerprint.
func (a *API) keyed(w http.ResponseWriter, r *http.Request, ep *Endpoint, d *decoded, run http.HandlerFunc) {
	fp, err := fingerprint(ep.Name, d)
	if err != nil {
		a.log().ErrorContext(r.Context(), "httpwire: a Keyed request does not marshal for its fingerprint", "row", ep.Name, "error_type", errType(err))
		a.table.Catalog.WriteError(w, r, &Error{Code: codeInternal})
		return
	}
	if r.Context().Err() != nil {
		a.table.Catalog.WriteError(w, r, &Error{Code: codeNotRun, Message: "the request ended before it was run"})
		return
	}
	k := IdempotencyKey{Credential: PrincipalOf(r.Context()).credential, Row: ep.Name, Key: d.key}
	for done := false; !done; {
		done = a.arrive(w, r, ep, k, fp, d, run)
	}
}

// arrive answers one arrival of request k on its (row, key), reporting
// false when the claim it met settled nothing for it, so it claims again.
func (a *API) arrive(w http.ResponseWriter, r *http.Request, ep *Endpoint, k IdempotencyKey, fp [32]byte, d *decoded, run http.HandlerFunc) bool {
	s := a.idem
	hs := HolderSum(k.Row, k.Key)
	c, state := s.claim(hs, fp, k)
	switch state {
	case claimReused:
		a.reused(w, r, ep)
		return true
	case claimOtherSlot:
		a.otherSlot(w, r)
		return true
	case claimFull:
		a.storeFull(w, r)
		return true
	case claimJoin:
		a.join(w, r, ep, fp, c)
		return true
	case claimHeld:
		a.held(w, r, ep, k, hs, fp, c)
		return true
	case claimWait:
		select {
		case <-c.looked:
			return a.fromLookup(w, r, ep, k, fp, c, &c.ev)
		case <-r.Context().Done():
			return true
		}
	case claimMine:
	}
	ev := a.lookup(r, ep, k, c)
	if ev.admit && !c.spare {
		s.endLookup(hs, c, &ev, true)
		a.runClaim(w, r, ep, k, hs, c, d, run, ev.at)
		return true
	}
	s.endLookup(hs, c, &ev, false)
	return a.fromLookup(w, r, ep, k, fp, c, &ev)
}

// lookup reads c's (row, key) at one binder time: its holder, then the
// record of the installer's slot, or of a waiting arrival's slot when the
// holder names that one. Each call is bounded by storeTimeout beside the
// request's context, and a sweep started during the lookup starts it
// again, so no end is judged by a time a sweep has passed. A panicking
// store call answers broke, so the claim is still released.
func (a *API) lookup(r *http.Request, ep *Endpoint, k IdempotencyKey, c *claim) (out lookupResult) {
	defer func() {
		if v := recover(); v != nil {
			a.log().ErrorContext(r.Context(), "httpwire: the idempotency store panicked during a lookup", logArgs(slogx.PanicAttrs(v), "row", ep.Name)...)
			out = lookupResult{broke: true}
		}
	}()
	s := a.idem
	a.sweepDue(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	for {
		gen, err := s.sweepIdle(ctx)
		var ev lookupResult
		if err == nil {
			ev, err = a.lookOnce(ctx, k, c)
		}
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			if r.Context().Err() == nil {
				a.log().ErrorContext(r.Context(), "httpwire: the idempotency store could not look up a key", "row", ep.Name, "error_type", errType(err))
			}
			return lookupResult{failed: true}
		}
		if !s.sweptSince(gen) {
			return ev
		}
	}
}

func (a *API) lookOnce(ctx context.Context, k IdempotencyKey, c *claim) (lookupResult, error) {
	s := a.idem
	ev := lookupResult{at: s.now()}
	slot, held, err := s.store.Holder(ctx, k.Row, k.Key, ev.at)
	if err != nil {
		return ev, err
	}
	ev.holder, ev.held = slot, held
	load := k
	if held && slot != c.slot {
		var waiting bool
		if load, waiting = s.waiterOn(c, slot); !waiting {
			return ev, nil
		}
	}
	rec, found, err := s.store.Load(ctx, load, ev.at)
	if err != nil {
		return ev, err
	}
	if found {
		ev.rec, ev.recSlot, ev.found = rec, load.Sum(), true
	}
	ev.admit = !found && (!ev.held || ev.holder == c.slot)
	return ev, nil
}

// fromLookup answers request k with fingerprint fp from the lookup ev of
// claim c, reporting whether it answered: a lookup that admitted its
// installer, or one that read no record of k's own slot under a holder
// naming it, answers nothing, so the caller claims again.
func (a *API) fromLookup(w http.ResponseWriter, r *http.Request, ep *Endpoint, k IdempotencyKey, fp [32]byte, c *claim, ev *lookupResult) bool {
	sum := k.Sum()
	switch {
	case ev.broke:
		a.table.Catalog.WriteError(w, r, &Error{Code: codeNotRun, Message: notRunMessage})
	case ev.failed:
		// store_unavailable is not PreLookup: it answers in the slot stage.
		markSlot(r)
		a.table.Catalog.WriteError(w, r, &Error{
			Code: codeStoreDown, Message: "the server could not read its data store, and nothing ran",
			remediation: "Resend with the same Idempotency-Key.",
		})
	case ev.found && ev.recSlot == sum:
		a.answerRecord(w, r, ep, fp, &ev.rec)
	case ev.held && ev.holder != sum:
		a.otherSlot(w, r)
	case ev.admit && c.spare:
		a.storeFull(w, r)
	default:
		return false
	}
	return true
}

// answerRecord replays a stored record, or answers idempotency_record_stale
// for one the store marks Unconfirmed or the table can no longer replay.
func (a *API) answerRecord(w http.ResponseWriter, r *http.Request, ep *Endpoint, fp [32]byte, kept *KeptAnswer) {
	markSlot(r)
	if kept.Unconfirmed || a.staleRefusal(r, ep, kept) {
		a.table.Catalog.WriteError(w, r, &Error{Code: codeRecordStale, Message: "the server holds a record of this request it can no longer replay"})
		return
	}
	a.replay(w, r, ep, fp, kept, false)
}

func (a *API) otherSlot(w http.ResponseWriter, r *http.Request) {
	markSlot(r)
	a.table.Catalog.WriteError(w, r, &Error{Code: codeOtherSlot, Message: "this Idempotency-Key is held under another credential"})
}

func (a *API) storeFull(w http.ResponseWriter, r *http.Request) {
	a.table.Catalog.WriteError(w, r, &Error{Code: codeStoreFull, Message: "the server runs no more keyed requests for this credential now"})
}

// join waits for the run in flight on c and answers its published
// outcome, never claiming again.
func (a *API) join(w http.ResponseWriter, r *http.Request, ep *Endpoint, fp [32]byte, c *claim) {
	markSlot(r)
	ctx, cancel := rowDeadline(r)
	defer cancel()
	select {
	case <-c.done:
		if c.out.rec != nil {
			a.replay(w, r, ep, fp, c.out.rec, true)
			return
		}
		a.table.Catalog.WriteError(w, r, c.out.err)
	case <-ctx.Done():
		if r.Context().Err() == nil {
			a.table.Catalog.WriteError(w, r, &Error{Code: codeInFlight, Message: "the first request with this key is still running", RetryAfter: a.idem.untilEnd(c)})
		}
	}
}

// held answers request k on c's hold from k's slot: the record c's run
// wrote, which a Confirm that failed after the handler committed never
// read, replays and releases the hold; else outcome_unknown keeps it.
func (a *API) held(w http.ResponseWriter, r *http.Request, ep *Endpoint, k IdempotencyKey, hs, fp [32]byte, c *claim) {
	rec, ok := a.heldRecord(r, ep, k, c)
	if !ok {
		a.unknown(w, r)
		return
	}
	s := a.idem
	s.mu.Lock()
	if s.claims[hs] == c {
		s.drop(hs, c)
	}
	s.mu.Unlock()
	a.answerRecord(w, r, ep, fp, &rec)
}

// heldRecord loads k's slot within storeTimeout, reporting whether it
// holds a confirmed record with c's run's RunID, fingerprint and Expires.
// A failed or panicking Load reports false.
func (a *API) heldRecord(r *http.Request, ep *Endpoint, k IdempotencyKey, c *claim) (rec KeptAnswer, ok bool) {
	defer func() {
		if v := recover(); v != nil {
			a.log().ErrorContext(r.Context(), "httpwire: the idempotency store panicked loading a held key's record", logArgs(slogx.PanicAttrs(v), "row", ep.Name)...)
			rec, ok = KeptAnswer{}, false
		}
	}()
	s := a.idem
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	rec, found, err := s.store.Load(ctx, k, s.now())
	if err != nil {
		if r.Context().Err() == nil {
			a.log().ErrorContext(r.Context(), "httpwire: the idempotency store could not load a held key's record", "row", ep.Name, "error_type", errType(err))
		}
		return KeptAnswer{}, false
	}
	s.mu.Lock()
	runID, until := c.runID, c.until
	s.mu.Unlock()
	return rec, found && !rec.Unconfirmed && rec.RunID == runID && rec.Fingerprint == c.fp && rec.Expires.Equal(until)
}

func (a *API) unknown(w http.ResponseWriter, r *http.Request) {
	markSlot(r)
	a.table.Catalog.WriteError(w, r, unknownOutcome())
}

func unknownOutcome() *Error {
	return &Error{Code: codeOutcome, Message: "the server cannot tell whether the request with this Idempotency-Key ran"}
}

// runClaim runs the typed stage, then the handler, for slot k under the
// run's budget from now, its lookup's time, into a buffer, settles every
// exit by one Confirm, publishes the outcome to c's waiters, then answers
// the leader. A panic past the handler still publishes, as a hold, so no
// waiter is left on c.
func (a *API) runClaim(w http.ResponseWriter, r *http.Request, ep *Endpoint, k IdempotencyKey, hs [32]byte, c *claim, d *decoded, run http.HandlerFunc, now time.Time) {
	markSlot(r)
	s := a.idem
	budget := runBudget(r)
	ctx, cancel := context.WithTimeout(r.Context(), budget)
	defer cancel()
	end, _ := ctx.Deadline()
	s.setRun(c, end, httpserver.RequestIDFromContext(ctx))
	kr := &keyedRun{a: a, ep: ep, d: d, call: IdempotencyCall{Key: k, Fingerprint: c.fp, Now: now, Expires: now.Add((budget + ep.Window).Truncate(time.Millisecond))}}
	kr.r = r.WithContext(context.WithValue(ctx, idemCallKey{}, kr))
	published := false
	defer func() {
		if !published {
			s.publish(hs, c, settled{err: unknownOutcome()}, true, kr.call.Expires)
		}
	}()
	buf := newAnswerBuffer(kr.r.Context(), kr)
	var internal *Error
	a.runBuffered(buf, kr.r, func(w http.ResponseWriter, r *http.Request) {
		switch e := a.typed(r, ep, d); {
		case e != nil && e.Code == codeInternal:
			internal = e
		case e != nil:
			buf.typed = true
			a.table.Catalog.WriteError(w, r, e)
		default:
			markRan(r)
			run(w, r)
		}
	})
	if internal != nil {
		published = true
		s.publish(hs, c, settled{err: internal}, false, time.Time{})
		a.table.Catalog.WriteError(w, r, internal)
		return
	}
	out := a.settle(kr, buf)
	published = true
	s.publish(hs, c, out, out.rec == nil, kr.call.Expires)
	if out.rec == nil {
		a.table.Catalog.WriteError(w, r, out.err)
		return
	}
	writeKept(w, out.rec, out.rec.Body)
}

// runBuffered runs the typed stage and handler into buf. A panic is logged
// and fails the capture, so settlement reads only what the store committed.
func (a *API) runBuffered(buf *answerBuffer, r *http.Request, run http.HandlerFunc) {
	defer func() {
		if v := recover(); v != nil {
			if v != http.ErrAbortHandler {
				a.log().ErrorContext(r.Context(), "httpwire: a row's handler panicked", logArgs(slogx.PanicAttrs(v), "row", buf.run.ep.Name)...)
			}
			buf.failed = true
		}
	}()
	run(buf, r)
}

// settle reads the run's outcome from one Confirm, inserting a kept
// typed-stage or NoEffect refusal, and answers the record this run wrote,
// internal_not_run when none was written after KeepAnswer refused an
// answer past MaxAnswer, or outcome_unknown for anything else the store
// does not establish.
func (a *API) settle(kr *keyedRun, buf *answerBuffer) settled {
	s, ep, r := a.idem, kr.ep, kr.r
	ans, captured := buf.answer()
	insert, owed := a.insertRule(ep, &ans, captured, buf.typed)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), storeTimeout)
	defer cancel()
	at := s.now()
	got, found, err := confirm(ctx, s.store, kr.call.Key, &ans, insert, at)
	if err == nil && !found && kr.tooLarge.Load() {
		a.log().ErrorContext(r.Context(), "httpwire: a Keyed row's answer is larger than MaxAnswer, so its run committed nothing", "row", ep.Name)
		return settled{err: &Error{Code: codeNotRun, Message: "the answer was too large to keep, so nothing was committed"}}
	}
	if !a.ranOwn(kr, owed, &got, found && err == nil, at, err) {
		return settled{err: unknownOutcome()}
	}
	if captured && (got.Status != buf.status && buf.status != 0 || !bytes.Equal(got.Body, buf.body.Bytes())) {
		a.log().ErrorContext(r.Context(), "httpwire: the committed record differs from the handler's answer, which the record replaces", "row", ep.Name)
	}
	return settled{rec: &got}
}

// insertRule reports whether settlement inserts ans, a typed-stage or
// NoEffect kept refusal, and owed, the log line for a missing record the
// handler should have committed. An effectful refusal is the handler's to
// commit with its effect: an insert after the effect could be lost to a
// restart and the run repeated.
func (a *API) insertRule(ep *Endpoint, ans *KeptAnswer, captured, typed bool) (insert bool, owed string) {
	switch {
	case !captured:
		return false, ""
	case ans.Status < http.StatusBadRequest:
		return false, "httpwire: handler returned success without a confirmed replay record"
	case !keepable(ep, ans, typed):
		return false, ""
	case typed || a.noEffect(ans.Code):
		return true, ""
	}
	return false, "httpwire: handler returned an effectful refusal without a confirmed replay record"
}

// confirm is st's Confirm with a panic answered as its error, so a run
// whose settlement panics still settles.
func confirm(ctx context.Context, st IdempotencyStore, k IdempotencyKey, ans *KeptAnswer, insert bool, at time.Time) (got KeptAnswer, found bool, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("httpwire: the store's Confirm panicked (%T)", v)
		}
	}()
	return st.Confirm(ctx, k, *ans, insert, at)
}

// ranOwn reports whether Confirm's answer got is a live record this run
// wrote, logging each disagreement between the store and the binder; owed
// is the log line for no record when the handler owed one.
func (a *API) ranOwn(kr *keyedRun, owed string, got *KeptAnswer, found bool, at time.Time, err error) bool {
	ctx, row := kr.r.Context(), kr.ep.Name
	switch {
	case err != nil:
		a.log().ErrorContext(ctx, "httpwire: the idempotency store could not confirm an answer", "row", row, "error_type", errType(err))
		return false
	case !found:
		if owed != "" {
			a.log().ErrorContext(ctx, owed, "row", row)
		}
		return false
	case got.Unconfirmed, !at.Before(got.Expires):
		return false
	case got.RunID != httpserver.RequestIDFromContext(ctx) || got.Fingerprint != kr.call.Fingerprint || !got.Expires.Equal(kr.call.Expires):
		a.log().ErrorContext(ctx, "httpwire: the idempotency store holds another run's record for a settled run", "row", row)
		return false
	}
	return true
}

// runBudget is a Keyed run's fixed budget: the server's WriteTimeout, else
// defaultRowBudget, never an inherited deadline, which may carry no
// monotonic reading.
func runBudget(r *http.Request) time.Duration {
	if srv, ok := r.Context().Value(http.ServerContextKey).(*http.Server); ok && srv.WriteTimeout > 0 {
		return srv.WriteTimeout
	}
	return defaultRowBudget
}

// logOnce reports whether row is new to seen, marking it.
func (s *keyedRuns) logOnce(seen map[string]bool, row string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	first := !seen[row]
	seen[row] = true
	return first
}

func cmpStatus(s int) int {
	if s == 0 {
		return http.StatusOK
	}
	return s
}

// replay answers a record: idempotency_record_expired past its Expires,
// idempotency_key_reused under another fingerprint, else its status, kept
// headers and body; the API's writer sets Wire-Version and X-Request-Id.
func (a *API) replay(w http.ResponseWriter, r *http.Request, ep *Endpoint, fp [32]byte, ans *KeptAnswer, joined bool) {
	switch {
	case !a.idem.now().Before(ans.Expires):
		a.table.Catalog.WriteError(w, r, &Error{Code: codeRecordExpired, Message: "the request with this Idempotency-Key is past its replay window"})
		return
	case ans.Fingerprint != fp:
		a.reused(w, r, ep)
		return
	case joined:
		a.idem.event(ep.Name, OutcomeJoined)
	default:
		a.idem.event(ep.Name, OutcomeReplayed)
	}
	// The first run's WriteError logged the kept refusal's code on its own
	// access line; the replay writes it again, so it logs it again.
	if _, ok := a.table.Catalog.Lookup(ans.Code); ok && ans.Status >= http.StatusBadRequest {
		logCode(r, ans.Code)
	}
	writeKept(w, ans, ans.Body)
}

// staleRefusal reports whether ans is a refusal whose code this table no
// longer answers on ep, logging it once per row.
func (a *API) staleRefusal(r *http.Request, ep *Endpoint, ans *KeptAnswer) bool {
	if ans.Status < http.StatusBadRequest {
		return false
	}
	if _, ok := a.table.Catalog.Lookup(ans.Code); ok && slices.Contains(ep.Errors, ans.Code) {
		return false
	}
	if a.idem.logOnce(a.idem.stale, ep.Name) {
		a.log().ErrorContext(r.Context(), "httpwire: a kept refusal's code is not in the row's union, so its record answers idempotency_record_stale", "row", ep.Name, "code", ans.Code)
	}
	return true
}

// noEffect reports whether the catalog flags code NoEffect.
func (a *API) noEffect(code errcode.Code) bool {
	spec, ok := a.table.Catalog.Lookup(code)
	return ok && spec.NoEffect
}

func (a *API) reused(w http.ResponseWriter, r *http.Request, ep *Endpoint) {
	markSlot(r)
	a.idem.event(ep.Name, OutcomeReused)
	a.table.Catalog.WriteError(w, r, &Error{Code: codeKeyReused, Message: "this Idempotency-Key was sent with a different request"})
}

// rowDeadline is r's context ending at the earlier of its own deadline
// and the run's budget.
func rowDeadline(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), runBudget(r))
}
