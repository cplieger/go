package httpwire

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/slogx"
)

// defaultRowBudget is a Keyed run's budget when the server sets no
// WriteTimeout.
const defaultRowBudget = 2 * time.Minute

// storeTimeout bounds each store call the binder makes outside a request.
const storeTimeout = 10 * time.Second

// The caps on Keyed requests counted from arrival until their answer's
// write returns, per credential and overall; memory is the count times
// MaxAnswer.
const (
	maxPerCredential = 1000
	maxInFlight      = 10_000
)

// keyedRuns holds every Keyed row's claims, one per (row, key), and the
// count of Keyed requests being answered.
type keyedRuns struct {
	claims  map[[32]byte]time.Time // a claim's run budget end, by IdempotencyKey.Sum
	byCred  map[[32]byte]int       // requests counted by credentialSum
	store   IdempotencyStore
	lim     idemLimits
	perCred int
	all     int
	count   int
	mu      sync.Mutex
}

type settled struct {
	rec *KeptAnswer
	// from is the capture rec was made from, the handler's own answer or the
	// one KeepAnswer kept.
	from *answerBuffer
	err  *Error
}

// lookupResult is what one lookup read for its (row, key) at the wall
// time at: a record, a store that did not answer, or nothing, which
// admits the run.
type lookupResult struct {
	at     time.Time
	rec    KeptAnswer
	failed bool
	broke  bool // a store call panicked
	former bool // rec is of a former revision
	admit  bool
}

// noStore reports whether s is nil or a nil pointer.
func noStore(s IdempotencyStore) bool {
	v := reflect.ValueOf(s)
	return s == nil || v.Kind() == reflect.Pointer && v.IsNil()
}

// wholeMilli rounds t up to a whole millisecond with no monotonic reading,
// so every Expires the binder hands a store survives a millisecond column.
func wholeMilli(t time.Time) time.Time {
	t = t.Round(0)
	if d := t.Truncate(time.Millisecond); d.Before(t) {
		return d.Add(time.Millisecond)
	}
	return t
}

func newKeyedRuns(o IdempotencyOptions, l idemLimits) *keyedRuns {
	return &keyedRuns{
		claims: map[[32]byte]time.Time{}, byCred: map[[32]byte]int{}, store: o.Store,
		lim: l, perCred: maxPerCredential, all: maxInFlight,
	}
}

func (s *keyedRuns) admit(cred [32]byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.byCred[cred] >= s.perCred || s.count >= s.all {
		return false
	}
	s.byCred[cred]++
	s.count++
	return true
}

func (s *keyedRuns) release(cred [32]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count--
	s.byCred[cred]--
	if s.byCred[cred] == 0 {
		delete(s.byCred, cred)
	}
}

// claim installs hs's claim, its run ending at end, or answers the end of
// the claim already there.
func (s *keyedRuns) claim(hs [32]byte, end time.Time) (held time.Time, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if held, there := s.claims[hs]; there {
		return held, false
	}
	s.claims[hs] = end
	return time.Time{}, true
}

func (s *keyedRuns) unclaim(hs [32]byte) {
	s.mu.Lock()
	delete(s.claims, hs)
	s.mu.Unlock()
}

// keyed runs a Keyed row's request under one claim per (row, key), which
// spans the lookup and the run; an arrival meeting it answers
// idempotency_in_flight. A request for a version this API does not serve
// gets a kept answer and starts no run. The request is counted until its answer's write
// returns.
func (a *API) keyed(w http.ResponseWriter, r *http.Request, ep *Endpoint, d *decoded, run http.HandlerFunc) {
	built, _, _ := builtFor(r.Header) // wireCheck saw one
	caller := scopeOf(r.Context())
	fp := fingerprint(ep.Name, built, d, caller.guardSent)
	if r.Context().Err() != nil {
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalNotRun, Message: "the request ended before it was run"})
		return
	}
	s := a.idem
	k := IdempotencyKey{Row: ep.Name, Key: d.key}
	cred := credentialSum(caller.p, caller.scheme)
	if !s.admit(cred) {
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeIdempotencyStoreFull, Message: "the server runs no more keyed requests for this credential now"})
		return
	}
	defer s.release(cred)
	// idempotency_in_flight and the lookup's store_unavailable are not
	// PreLookup: they answer in the slot stage.
	markSlot(r)
	hs, budget := k.Sum(), runBudget(r)
	end := time.Now().Add(budget)
	if held, ok := s.claim(hs, end); !ok {
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeIdempotencyInFlight, Message: "the first request with this key is still running", RetryAfter: max(time.Until(held), time.Millisecond)})
		return
	}
	ev := a.lookup(r, ep, k)
	if !ev.admit {
		s.unclaim(hs)
		if ev.rec.Credential == cred && ev.rec.Fingerprint == fp {
			// The answer was written for the version the request names.
			rowWriter(w).version = built.String()
		}
		a.fromLookup(w, r, cred, fp, &ev)
		return
	}
	if !a.version.Serves(built) {
		s.unclaim(hs)
		a.misfit(w, r, built)
		return
	}
	a.runClaim(w, r, &keyedRun{a: a, ep: ep, d: d, cred: cred, call: IdempotencyCall{Key: k, Fingerprint: fp, Now: ev.at, Expires: ev.at.Add((budget + ep.Window).Truncate(time.Millisecond))}}, end, run)
}

// lookup reads k's (row, key) record at the wall time, bounded by
// storeTimeout beside the request's context, then one under a former
// revision, whose digests nothing of now compares with. A panicking store
// call answers broke.
func (a *API) lookup(r *http.Request, ep *Endpoint, k IdempotencyKey) (out lookupResult) {
	defer func() {
		if v := recover(); v != nil {
			a.log().ErrorContext(r.Context(), "httpwire.idempotency.load_panicked", logArgs(slogx.PanicAttrs(v), "detail", "The idempotency store panicked while it looked up a key, so nothing ran and the request was refused with internal_not_run.", "row", ep.Name)...)
			out = lookupResult{broke: true}
		}
	}()
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	at := wholeMilli(time.Now())
	for i, revision := range revisions {
		k.revision = revision
		rec, found, err := a.idem.store.Load(ctx, k)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			if r.Context().Err() == nil {
				a.log().ErrorContext(r.Context(), "httpwire.idempotency.load_failed", "detail", "The idempotency store could not look up a key, so nothing ran and the request was refused with store_unavailable.", "row", ep.Name, "error_type", errType(err))
			}
			return lookupResult{failed: true}
		}
		if found {
			return lookupResult{at: at, rec: rec, former: i > 0}
		}
	}
	return lookupResult{at: at, admit: true}
}

func (a *API) fromLookup(w http.ResponseWriter, r *http.Request, cred, fp [32]byte, ev *lookupResult) {
	switch {
	case ev.broke:
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeInternalNotRun, Message: notRunMessage})
	case ev.failed:
		a.table.Catalog.WriteError(w, r, &Error{
			Code: CodeStoreUnavailable, Message: "the server could not read its data store, and nothing ran",
			remediation: "Resend with the same Idempotency-Key. If the store stays closed, the server's status or its log says what is wrong.",
		})
	case ev.former:
		a.table.Catalog.WriteError(w, r, unknownOutcome())
	case ev.rec.Credential != cred:
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeIdempotencyCredentialChanged, Message: "this Idempotency-Key is held under another credential"})
	case ev.rec.Fingerprint != fp:
		a.reused(w, r)
	default:
		a.replay(w, r, &ev.rec)
	}
}

func unknownOutcome() *Error {
	return &Error{Code: CodeOutcomeUnknown, Message: "the server cannot tell whether the request with this Idempotency-Key ran"}
}

// runClaim's release of kr's claim is deferred, so a panic past runBuffered
// releases it too.
func (a *API) runClaim(w http.ResponseWriter, r *http.Request, kr *keyedRun, end time.Time, run http.HandlerFunc) {
	ep, d := kr.ep, kr.d
	ctx, cancel := context.WithDeadline(r.Context(), end)
	defer cancel()
	kr.r = r.WithContext(context.WithValue(ctx, idemCallKey{}, kr))
	unclaim := sync.OnceFunc(func() { a.idem.unclaim(kr.call.Key.Sum()) })
	defer unclaim()
	buf := newAnswerBuffer(kr.r.Context(), kr)
	var internal *Error
	a.runBuffered(buf, kr.r, func(w http.ResponseWriter, r *http.Request) {
		switch e := a.typed(r, ep, d); {
		case e != nil && e.Code == CodeInternalError:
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
		unclaim()
		a.table.Catalog.WriteError(w, r, internal)
		return
	}
	out := a.settle(kr, buf)
	unclaim()
	if out.rec == nil {
		a.table.Catalog.WriteError(w, r, out.err)
		return
	}
	a.markKept(w, r, out.rec, owedFor(out.rec, out.from))
	writeKept(w, out.rec, out.rec.Body)
}

// runBuffered runs the typed stage and handler into buf. A panic is logged
// and fails the capture, so settlement reads only what the store committed.
func (a *API) runBuffered(buf *answerBuffer, r *http.Request, run http.HandlerFunc) {
	defer func() {
		if v := recover(); v != nil {
			if v != http.ErrAbortHandler {
				a.log().ErrorContext(r.Context(), "httpwire.handler.panicked", logArgs(slogx.PanicAttrs(v), "detail", "The code that serves this row panicked: the stack names the place.", "row", buf.run.ep.Name)...)
			}
			buf.failed = true
		}
	}()
	run(buf, r)
}

// storeCodes say that the store did not take the handler's first save. They
// are never kept, so a resend under the key runs once the store is well.
var storeCodes = []errcode.Code{CodeStoreUnavailable, CodeStoreFull, CodeStoreDamaged, CodeStoreSavesFailing}

// keepsNothing reports whether a handler's refusal ans did nothing and may be
// another one the next time: the store did not take the save, or the refusal
// says when to come back. Kept, it would answer who does so the same again.
func (a *API) keepsNothing(ans *KeptAnswer) bool {
	return slices.Contains(storeCodes, ans.Code) || ans.RetryAfter > 0 && a.noEffect(ans.Code)
}

// settle reads the run's outcome from Confirm, inserting a kept
// typed-stage or NoEffect refusal, and answers the record found when its
// credential and fingerprint are the run's, as Load requires of a replay,
// internal_not_run when Confirm succeeds with no record after KeepAnswer
// refused an answer past MaxAnswer, an answer that keepsNothing as written
// when no record was found (a failed Confirm included), or outcome_unknown
// for anything else the store does not establish, another request's record
// included, since the handler may have acted.
func (a *API) settle(kr *keyedRun, buf *answerBuffer) settled {
	ep, r := kr.ep, kr.r
	ans, captured := buf.answer()
	insert, owed := a.insertRule(ep, &ans, captured, buf.typed)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), storeTimeout)
	defer cancel()
	got, from, err := a.confirmRun(ctx, kr, buf, &ans, insert)
	switch {
	case from != nil:
	case err == nil && kr.tooLarge.Load():
		a.log().ErrorContext(r.Context(), "httpwire.idempotency.answer_too_large", "detail", "The handler tried to keep an answer larger than MaxAnswer and no record was found, so the answer became internal_not_run: roll back when KeepAnswer returns an error, and answer less, such as an id.", "row", ep.Name)
		return settled{err: &Error{Code: CodeInternalNotRun, Message: "the answer was too large to keep, so nothing was committed"}}
	case captured && !buf.typed && a.keepsNothing(&ans):
		// The handler's first save did not happen, and a Confirm failing on
		// the same store says no more.
		return settled{rec: &ans, from: buf}
	default:
		a.logUnsettled(kr, ans.Status, owed, err)
		return settled{err: unknownOutcome()}
	}
	if got.Credential != kr.cred || got.Fingerprint != kr.call.Fingerprint {
		a.log().ErrorContext(r.Context(), "httpwire.idempotency.record_foreign", "detail", "The record under the key belongs to another credential or request, so the answer became outcome_unknown, and the request may have run.", "row", ep.Name)
		return settled{err: unknownOutcome()}
	}
	if captured && (got.Status != buf.status && buf.status != 0 || !bytes.Equal(got.Body, buf.body.Bytes())) {
		a.log().ErrorContext(r.Context(), "httpwire.idempotency.record_differs", "detail", "The saved record differs from the answer of the handler, so the record was chosen for the caller.", "row", ep.Name)
	}
	return settled{rec: &got, from: from}
}

// confirmRun is Confirm for the run whose handler answered ans, captured in
// buf, and the capture the record found was made from, nil for no record.
// With an answer KeepAnswer kept, the store is read before the insert: a
// record it holds then is that one, committed, and one inserted after is the
// returned one, also where the two are equal on the wire.
func (a *API) confirmRun(ctx context.Context, kr *keyedRun, buf *answerBuffer, ans *KeptAnswer, insert bool) (KeptAnswer, *answerBuffer, error) {
	store, k, from := a.idem.store, kr.call.Key, buf
	kept := kr.keptAnswer.Load()
	got, found, err := confirm(ctx, store, k, ans, insert && kept == nil)
	switch {
	case kept == nil || err != nil:
	case found:
		from = kept
	case insert:
		got, found, err = confirm(ctx, store, k, ans, true)
	}
	if !found || err != nil {
		from = nil
	}
	return got, from, err
}

// insertRule reports whether settlement inserts ans, a typed-stage or
// NoEffect kept refusal, and whether a missing record is owed: the handler
// should have committed it. An effectful refusal is the handler's to
// commit with its effect: an insert after the effect could be lost to a
// restart and the run repeated.
func (a *API) insertRule(ep *Endpoint, ans *KeptAnswer, captured, typed bool) (insert, owed bool) {
	switch {
	case !captured:
		return false, false
	case ans.Status < http.StatusBadRequest:
		return false, true
	case !typed && a.keepsNothing(ans), !keepable(a.table.Catalog, ep, ans, typed):
		return false, false
	case typed || a.noEffect(ans.Code):
		return true, false
	}
	return false, true
}

// confirm is st's Confirm with a panic answered as its error, so a run
// whose settlement panics still settles.
func confirm(ctx context.Context, st IdempotencyStore, k IdempotencyKey, ans *KeptAnswer, insert bool) (got KeptAnswer, found bool, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("httpwire: the store's Confirm panicked (%T)", v)
		}
	}()
	return st.Confirm(ctx, k, *ans, insert)
}

// logUnsettled says why the outcome of kr is unknown: Confirm failed, or no
// record is there of the answer with status, which owed one.
func (a *API) logUnsettled(kr *keyedRun, status int, owed bool, err error) {
	ctx, row := kr.r.Context(), kr.ep.Name
	switch {
	case err != nil:
		a.log().ErrorContext(ctx, "httpwire.idempotency.confirm_failed", "detail", "The idempotency store could not say whether the answer was kept, so the answer became outcome_unknown, and the request may have run.", "row", row, "error_type", errType(err))
	case owed && status < http.StatusBadRequest:
		a.log().ErrorContext(ctx, "httpwire.idempotency.success_unrecorded", "detail", "The handler of a Keyed row answered a success and no record of it was found, so the answer became outcome_unknown: commit a record with KeepAnswer, in one transaction with any change.", "row", row)
	case owed:
		a.log().ErrorContext(ctx, "httpwire.idempotency.refusal_unrecorded", "detail", "The handler of a Keyed row answered a refusal that may have changed something and no record of it was found, so the answer became outcome_unknown: commit a record with KeepAnswer, in one transaction with any change.", "row", row)
	}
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

func cmpStatus(s int) int {
	if s == 0 {
		return http.StatusOK
	}
	return s
}

// replay answers a record with its status, kept headers and body; the
// API's writer sets X-Request-Id, and Wire-Version to the version the request
// names (keyed).
func (a *API) replay(w http.ResponseWriter, r *http.Request, ans *KeptAnswer) {
	a.markKept(w, r, ans, nil)
	writeKept(w, ans, ans.Body)
}

// markKept marks rec, a kept answer about to be written to w, as a
// refusal when it is one, so the API's writer names its code on the access
// line and hands f, its auditor record (nil for none), as it sends it. The
// catalog held the code when the record was kept, and need not any more.
func (*API) markKept(w http.ResponseWriter, r *http.Request, rec *KeptAnswer, f *owedRefusal) {
	if f != nil || isCode(string(rec.Code)) && rec.Status >= http.StatusBadRequest {
		markOf(r).mark(w.Header(), markedRefusal{owed: f, code: rec.Code, status: rec.Status})
	}
}

func (a *API) noEffect(code errcode.Code) bool {
	spec, ok := a.table.Catalog.Lookup(code)
	return ok && spec.NoEffect
}

func (a *API) reused(w http.ResponseWriter, r *http.Request) {
	a.table.Catalog.WriteError(w, r, &Error{Code: CodeIdempotencyKeyReused, Message: "this Idempotency-Key was sent with a different request, or for another version of this API"})
}
