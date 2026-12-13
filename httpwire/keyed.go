package httpwire

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	observe func(IdempotencyEvent)
	stale   map[string]bool // rows whose stale record was logged
	lim     idemLimits
	perCred int
	all     int
	count   int
	mu      sync.Mutex
}

// settled is a run's outcome: the record that answers it, or the refusal
// that does.
type settled struct {
	rec *KeptAnswer
	err *Error
}

// lookupResult is what one lookup read for its (row, key) at the wall
// time at: a record, a store that did not answer, or nothing, which
// admits the run.
type lookupResult struct {
	at     time.Time
	rec    KeptAnswer
	failed bool
	broke  bool // a store call panicked
	admit  bool
}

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
// bound.
func bindStore(s IdempotencyStore) error {
	boundStores.mu.Lock()
	defer boundStores.mu.Unlock()
	if boundStores.m[s] {
		return errors.New("httpwire: IdempotencyOptions.Store is bound to another API")
	}
	boundStores.m[s] = true
	return nil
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
		claims: map[[32]byte]time.Time{}, byCred: map[[32]byte]int{}, store: o.Store, observe: o.Observer,
		stale: map[string]bool{}, lim: l, perCred: maxPerCredential, all: maxInFlight,
	}
}

// admit counts a request under cred, reporting false over either cap.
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

// release returns the count admit took.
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

func (s *keyedRuns) event(row string, o IdempotencyOutcome) {
	if s.observe != nil {
		s.observe(IdempotencyEvent{Row: row, Outcome: o})
	}
}

// keyed runs a Keyed row's request at most once per (row, key). The
// request is counted until its answer's write returns; one claim per
// (row, key) spans the lookup and the run, and an arrival meeting it
// answers idempotency_in_flight.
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
	s := a.idem
	k := IdempotencyKey{Credential: PrincipalOf(r.Context()).credential, Row: ep.Name, Key: d.key}
	cred := credentialSum(k.Credential)
	if !s.admit(cred) {
		a.table.Catalog.WriteError(w, r, &Error{Code: codeStoreFull, Message: "the server runs no more keyed requests for this credential now"})
		return
	}
	defer s.release(cred)
	// idempotency_in_flight and the lookup's store_unavailable are not
	// PreLookup: they answer in the slot stage.
	markSlot(r)
	hs, budget := k.Sum(), runBudget(r)
	end := time.Now().Add(budget)
	if held, ok := s.claim(hs, end); !ok {
		a.table.Catalog.WriteError(w, r, &Error{Code: codeInFlight, Message: "the first request with this key is still running", RetryAfter: max(time.Until(held), time.Millisecond)})
		return
	}
	ev := a.lookup(r, ep, k)
	if !ev.admit {
		s.unclaim(hs)
		a.fromLookup(w, r, ep, k, fp, &ev)
		return
	}
	a.runClaim(w, r, &keyedRun{a: a, ep: ep, d: d, call: IdempotencyCall{Key: k, Fingerprint: fp, Now: ev.at, Expires: ev.at.Add((budget + ep.Window).Truncate(time.Millisecond))}}, end, run)
}

// lookup reads k's (row, key) record at the wall time, bounded by
// storeTimeout beside the request's context. A panicking store call
// answers broke.
func (a *API) lookup(r *http.Request, ep *Endpoint, k IdempotencyKey) (out lookupResult) {
	defer func() {
		if v := recover(); v != nil {
			a.log().ErrorContext(r.Context(), "httpwire: the idempotency store panicked during a lookup", logArgs(slogx.PanicAttrs(v), "row", ep.Name)...)
			out = lookupResult{broke: true}
		}
	}()
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	at := wholeMilli(time.Now())
	rec, found, err := a.idem.store.Load(ctx, k)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		if r.Context().Err() == nil {
			a.log().ErrorContext(r.Context(), "httpwire: the idempotency store could not look up a key", "row", ep.Name, "error_type", errType(err))
		}
		return lookupResult{failed: true}
	}
	return lookupResult{at: at, rec: rec, admit: !found}
}

// fromLookup answers request k with fingerprint fp from a lookup ev that
// admitted no run.
func (a *API) fromLookup(w http.ResponseWriter, r *http.Request, ep *Endpoint, k IdempotencyKey, fp [32]byte, ev *lookupResult) {
	switch {
	case ev.broke:
		a.table.Catalog.WriteError(w, r, &Error{Code: codeNotRun, Message: notRunMessage})
	case ev.failed:
		a.table.Catalog.WriteError(w, r, &Error{
			Code: codeStoreDown, Message: "the server could not read its data store, and nothing ran",
			remediation: "Resend with the same Idempotency-Key.",
		})
	case ev.rec.Credential != credentialSum(k.Credential):
		a.table.Catalog.WriteError(w, r, &Error{Code: codeOtherSlot, Message: "this Idempotency-Key is held under another credential"})
	case ev.rec.Unconfirmed || a.staleRefusal(r, ep, &ev.rec):
		a.table.Catalog.WriteError(w, r, &Error{Code: codeRecordStale, Message: "the server holds a record of this request it can no longer replay"})
	default:
		a.replay(w, r, ep, fp, &ev.rec)
	}
}

func unknownOutcome() *Error {
	return &Error{Code: codeOutcome, Message: "the server cannot tell whether the request with this Idempotency-Key ran"}
}

// runClaim runs the typed stage, then the handler, for kr's claim until
// end, into a buffer, settles every exit by one Confirm, releases the
// claim, then answers. The claim is released on every exit, a panic past
// the handler included.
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
	got, found, err := confirm(ctx, s.store, kr.call.Key, &ans, insert)
	at := time.Now()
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
func confirm(ctx context.Context, st IdempotencyStore, k IdempotencyKey, ans *KeptAnswer, insert bool) (got KeptAnswer, found bool, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("httpwire: the store's Confirm panicked (%T)", v)
		}
	}()
	return st.Confirm(ctx, k, *ans, insert)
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
func (a *API) replay(w http.ResponseWriter, r *http.Request, ep *Endpoint, fp [32]byte, ans *KeptAnswer) {
	switch {
	case !time.Now().Before(ans.Expires):
		a.table.Catalog.WriteError(w, r, &Error{Code: codeRecordExpired, Message: "the request with this Idempotency-Key is past its replay window"})
		return
	case ans.Fingerprint != fp:
		a.reused(w, r, ep)
		return
	}
	a.idem.event(ep.Name, OutcomeReplayed)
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
	a.idem.event(ep.Name, OutcomeReused)
	a.table.Catalog.WriteError(w, r, &Error{Code: codeKeyReused, Message: "this Idempotency-Key was sent with a different request"})
}
