package httpwire

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/cplieger/go/httpserver/v2"
)

// defaultRowBudget is a Keyed run's budget when the server sets no
// WriteTimeout.
const defaultRowBudget = 2 * time.Minute

// storeTimeout bounds each store call the binder makes outside a request.
const storeTimeout = 10 * time.Second

// sweepEvery is how often the binder asks its store to sweep.
const sweepEvery = time.Hour

// keyedRuns holds every Keyed row's runs in flight, which a request with
// the same slot joins, beside the store of settled answers.
type keyedRuns struct {
	claims  map[[32]byte]*claim // by IdempotencyKey.Sum
	byCred  map[[32]byte]int    // claims by CredentialSum
	store   IdempotencyStore
	observe func(IdempotencyEvent)
	logged  map[string]bool // rows whose oversize answer with no Result was logged
	stale   map[string]bool // rows whose stale record was logged
	// last is the binder's time: never behind the store's mark or any
	// time the binder handed out.
	last     time.Time
	swept    time.Time // monotonic
	lim      idemLimits
	mu       sync.Mutex
	sweeping bool
}

// claim is one run in flight. kept is set before done closes, and stays
// nil when the run kept nothing, so its waiters claim the slot again.
type claim struct {
	done chan struct{}
	kept *KeptAnswer
	end  time.Time // the run's row deadline, under keyedRuns.mu
	fp   [32]byte
}

type claimState uint8

const (
	claimMine claimState = iota + 1
	claimJoin
	claimReused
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
		log.ErrorContext(ctx, "httpwire: the idempotency store could not sweep", "error", err)
	}
	return mark, nil
}

func latest(a, b time.Time) time.Time {
	a, b = a.Round(0), b.Round(0)
	if b.After(a) {
		return b
	}
	return a
}

func newKeyedRuns(o IdempotencyOptions, l idemLimits, mark time.Time) *keyedRuns {
	return &keyedRuns{
		claims: map[[32]byte]*claim{}, byCred: map[[32]byte]int{}, store: o.Store, observe: o.Observer,
		logged: map[string]bool{}, stale: map[string]bool{}, lim: l, last: mark.Round(0), swept: time.Now(),
	}
}

// now answers the binder's time: the greatest of the wall clock, the
// latest time it answered and the store's mark, so it never runs back
// over the store's history.
func (s *keyedRuns) now() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = latest(time.Now(), s.last)
	return s.last
}

// sweepDue asks the store to sweep once sweepEvery has passed since the
// last sweep, one sweep at a time.
func (a *API) sweepDue(ctx context.Context) {
	s := a.idem
	s.mu.Lock()
	due := !s.sweeping && time.Since(s.swept) >= sweepEvery
	s.sweeping = s.sweeping || due
	s.mu.Unlock()
	if !due {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if err := s.store.Sweep(ctx, s.now()); err != nil {
		a.log().ErrorContext(ctx, "httpwire: the idempotency store could not sweep", "error", err)
	}
	s.mu.Lock()
	s.sweeping, s.swept = false, time.Now()
	s.mu.Unlock()
}

// claim answers what a request on slot sum with fingerprint fp meets: a
// run in flight to join or refuse by fingerprint, the bounds on runs in
// flight, or a new run of its own.
func (s *keyedRuns) claim(sum, cred, fp [32]byte) (*claim, claimState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.claims[sum]; c != nil {
		if c.fp != fp {
			return nil, claimReused
		}
		return c, claimJoin
	}
	if s.byCred[cred] >= s.lim.perCred || len(s.claims) >= maxEntries {
		return nil, claimFull
	}
	c := &claim{fp: fp, done: make(chan struct{})}
	s.claims[sum] = c
	s.byCred[cred]++
	return c, claimMine
}

func (s *keyedRuns) release(sum, cred [32]byte, c *claim, kept *KeptAnswer) {
	s.mu.Lock()
	c.kept = kept
	delete(s.claims, sum)
	s.byCred[cred]--
	if s.byCred[cred] == 0 {
		delete(s.byCred, cred)
	}
	s.mu.Unlock()
	close(c.done)
}

func (s *keyedRuns) setEnd(c *claim, end time.Time) {
	s.mu.Lock()
	c.end = end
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

// keyed runs a Keyed row's request at most once per slot: a request whose
// slot holds a record or a run in flight is answered from it, and run
// answers a new one.
func (a *API) keyed(w http.ResponseWriter, r *http.Request, ep *Endpoint, d *decoded, run http.HandlerFunc) {
	fp, err := fingerprint(ep.Name, d)
	if err != nil {
		a.log().ErrorContext(r.Context(), "httpwire: a Keyed request does not marshal for its fingerprint", "row", ep.Name, "error", err)
		a.table.Catalog.WriteError(w, r, &Error{Code: codeInternal})
		return
	}
	s := a.idem
	k := IdempotencyKey{Credential: CredentialOf(r.Context()), Row: ep.Name, Key: d.key}
	sum, cred := k.Sum(), CredentialSum(k.Credential)
	for {
		c, state := s.claim(sum, cred, fp)
		switch state {
		case claimReused:
			a.reused(w, r, ep)
			return
		case claimFull:
			a.table.Catalog.WriteError(w, r, &Error{Code: codeStoreFull, Message: "the server runs no more keyed requests for this credential now", RetryAfter: time.Minute})
			return
		case claimJoin:
			if a.join(w, r, ep, fp, c) {
				return
			}
			continue
		case claimMine:
		}
		if !a.loaded(w, r, ep, k, c) {
			a.runClaim(w, r, ep, k, c, d, run)
		}
		return
	}
}

// loaded answers slot k from its record or tombstone in the store,
// reporting whether it answered. Its answer is handed to the claim's
// waiters too.
func (a *API) loaded(w http.ResponseWriter, r *http.Request, ep *Endpoint, k IdempotencyKey, c *claim) bool {
	s := a.idem
	sum, cred := k.Sum(), CredentialSum(k.Credential)
	a.sweepDue(r.Context())
	kept, found, err := s.store.Load(r.Context(), k, s.now())
	switch {
	case err != nil:
		s.release(sum, cred, c, nil)
		a.log().ErrorContext(r.Context(), "httpwire: the idempotency store could not load a key", "row", ep.Name, "error", err)
		a.table.Catalog.WriteError(w, r, &Error{Code: codeInternal})
		return true
	case found && (kept.Unconfirmed || a.staleRefusal(r, ep, &kept)):
		s.release(sum, cred, c, nil)
		a.table.Catalog.WriteError(w, r, &Error{Code: codeRecordStale, Message: "the server holds a record of this request it can no longer replay"})
		return true
	case found:
		s.release(sum, cred, c, &kept)
		a.replay(w, r, ep, c.fp, &kept, false)
		return true
	}
	return false
}

// join waits, through the hold, for the run in flight on c. It answers
// false when that run kept nothing, so the caller claims the slot again.
func (a *API) join(w http.ResponseWriter, r *http.Request, ep *Endpoint, fp [32]byte, c *claim) bool {
	done := true
	a.o.hold(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := rowDeadline(r)
		defer cancel()
		select {
		case <-c.done:
			if c.kept == nil {
				done = false
				return
			}
			a.replay(w, r, ep, fp, c.kept, true)
		case <-ctx.Done():
			if r.Context().Err() == nil {
				a.table.Catalog.WriteError(w, r, &Error{Code: codeInFlight, Message: "the first request with this key is still running", RetryAfter: a.idem.untilEnd(c)})
			}
		}
	})).ServeHTTP(w, r)
	return done
}

// runClaim runs the typed stage, then the handler, for slot k under the
// run's budget, and confirms its answer by the kept rule. The claim is
// released when the handler returns, a panic included, which keeps
// nothing.
func (a *API) runClaim(w http.ResponseWriter, r *http.Request, ep *Endpoint, k IdempotencyKey, c *claim, d *decoded, run http.HandlerFunc) {
	s := a.idem
	var kept *KeptAnswer
	defer func() { s.release(k.Sum(), CredentialSum(k.Credential), c, kept) }()
	now, budget := s.now(), runBudget(r)
	ctx, cancel := context.WithTimeout(r.Context(), budget)
	defer cancel()
	end, _ := ctx.Deadline()
	s.setEnd(c, end)
	call := &IdempotencyCall{Key: k, Fingerprint: c.fp, Now: now, Expires: now.Add(budget + ep.Window)}
	rec := &keepWriter{ResponseWriter: w, limit: s.lim.maxAnswer, sum: sha256.New()}
	r = r.WithContext(context.WithValue(ctx, idemCallKey{}, call))
	if e := a.typed(r, ep, d); e != nil {
		rec.typed = e.Code != codeInternal
		a.table.Catalog.WriteError(rec, r, e)
	} else {
		run(rec, r)
	}
	ans, keep := a.keptAnswer(ep, rec, ctx.Err() != nil)
	if !keep {
		return
	}
	ans.Fingerprint, ans.Expires, ans.RunID = c.fp, call.Expires, httpserver.RequestIDFromContext(r.Context())
	if ans.Oversize && ep.Result == "" {
		a.logOversize(r, ep)
	}
	cctx, ccancel := context.WithTimeout(context.WithoutCancel(r.Context()), storeTimeout)
	defer ccancel()
	got, found, err := s.store.Confirm(cctx, k, ans, true, s.now())
	switch {
	case err != nil:
		a.log().ErrorContext(r.Context(), "httpwire: the idempotency store could not confirm an answer", "row", ep.Name, "error", err)
	case !found:
		a.log().ErrorContext(r.Context(), "httpwire: the idempotency store kept no record of a settled run", "row", ep.Name)
	default:
		kept = &got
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

func (a *API) logOversize(r *http.Request, ep *Endpoint) {
	if a.idem.logOnce(a.idem.logged, ep.Name) {
		a.log().ErrorContext(r.Context(), "httpwire: a Keyed row with no Result answered past MaxAnswer, so its resend cannot replay the result", "row", ep.Name)
	}
}

// logOnce reports whether row is new to seen, marking it.
func (s *keyedRuns) logOnce(seen map[string]bool, row string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	first := !seen[row]
	seen[row] = true
	return first
}

// keptAnswer applies the kept rule to a run's answer: a success, and a
// refusal whose code has NoEffect false. Once the handler's context had
// ended, a refusal the binder wrote for it (internal_error, or a code
// outside the row's union) may be a rollback the resend must run again, so
// only a code the handler chose from its union is kept.
func (a *API) keptAnswer(ep *Endpoint, rec *keepWriter, ended bool) (KeptAnswer, bool) {
	status := cmpStatus(rec.status)
	ans := KeptAnswer{
		Status: status, ContentType: rec.contentType, ETag: rec.etag, Location: rec.location,
		Body: rec.body.Bytes(), Oversize: rec.over,
	}
	copy(ans.BodySum[:], rec.sum.Sum(nil))
	if rec.over {
		ans.Body = nil
	}
	if status < http.StatusBadRequest {
		return ans, true
	}
	code := rec.code
	if code == "" {
		if env, err := DecodeEnvelope(ans.Body); err == nil {
			code = env.Code
		}
	}
	ans.Code = code
	if rec.typed {
		return ans, true
	}
	if ended && (code == codeInternal || !slices.Contains(ep.Errors, code)) {
		return KeptAnswer{}, false
	}
	if spec, ok := a.table.Catalog.Lookup(code); ok && spec.NoEffect {
		return KeptAnswer{}, false
	}
	ans.RetryAfter = rec.retryAfter
	return ans, true
}

func cmpStatus(s int) int {
	if s == 0 {
		return http.StatusOK
	}
	return s
}

// replay answers a record: idempotency_record_expired past its Expires, idempotency_key_reused
// under another fingerprint, idempotency_answer_too_large when it was
// kept with no body, else its status, kept headers and body. Wire-Version
// and X-Request-Id are this request's, set before.
func (a *API) replay(w http.ResponseWriter, r *http.Request, ep *Endpoint, fp [32]byte, ans *KeptAnswer, joined bool) {
	switch {
	case !a.idem.now().Before(ans.Expires):
		a.table.Catalog.WriteError(w, r, &Error{Code: codeRecordExpired, Message: "the request with this Idempotency-Key is past its replay window"})
		return
	case ans.Fingerprint != fp:
		a.reused(w, r, ep)
		return
	case ans.Oversize:
		a.idem.event(ep.Name, OutcomeOversize)
		e := &Error{Code: codeTooLarge, Message: "the request completed, and its answer is too large to replay"}
		if ep.Result != "" {
			e.remediation = "The request completed; read its result with " + ep.Result + "."
		}
		a.table.Catalog.WriteError(w, r, e)
		return
	case joined:
		a.idem.event(ep.Name, OutcomeJoined)
	default:
		a.idem.event(ep.Name, OutcomeReplayed)
	}
	h := w.Header()
	if ans.ContentType != "" {
		h.Set("Content-Type", ans.ContentType)
		h.Set("X-Content-Type-Options", "nosniff")
	}
	for name, v := range map[string]string{"ETag": ans.ETag, "Location": ans.Location} {
		if v != "" {
			h.Set(name, v)
		}
	}
	if ans.RetryAfter > 0 {
		h.Set("Retry-After", strconv.FormatInt(int64((ans.RetryAfter+time.Second-1)/time.Second), 10))
	}
	w.WriteHeader(ans.Status)
	_, _ = w.Write(ans.Body)
}

// staleRefusal reports whether ans is a refusal whose code this table no
// longer answers on ep, logging it once per row. A refusal with no code is
// a Raw handler's own, which the kept rule keeps by its status.
func (a *API) staleRefusal(r *http.Request, ep *Endpoint, ans *KeptAnswer) bool {
	if ans.Status < http.StatusBadRequest || ans.Code == "" {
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

func (a *API) reused(w http.ResponseWriter, r *http.Request, ep *Endpoint) {
	a.idem.event(ep.Name, OutcomeReused)
	a.table.Catalog.WriteError(w, r, &Error{Code: codeKeyReused, Message: "this Idempotency-Key was sent with a different request"})
}

// rowDeadline is r's context ending at the earlier of its own deadline
// and the run's budget.
func rowDeadline(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), runBudget(r))
}

// keepWriter passes a run's answer through and keeps a copy of its status,
// Content-Type, ETag, Location, Retry-After, the body up to limit bytes and
// the whole body's digest, and the code of a
// refusal the catalog wrote, which the kept rule reads in place of a body
// it may not have kept. typed marks the typed stage's refusal, which the
// slot keeps though its code is NoEffect, since every copy of the request
// meets it.
type keepWriter struct {
	http.ResponseWriter
	code        httpserver.ErrorCode
	contentType string
	etag        string
	location    string
	sum         hash.Hash
	body        bytes.Buffer
	retryAfter  time.Duration
	status      int
	limit       int
	over        bool
	typed       bool
}

func (w *keepWriter) WriteHeader(code int) {
	if w.status == 0 && code >= http.StatusOK {
		h := w.Header()
		w.status, w.contentType, w.etag, w.location = code, h.Get("Content-Type"), h.Get("ETag"), h.Get("Location")
		if s, err := strconv.ParseInt(h.Get("Retry-After"), 10, 32); err == nil && s > 0 {
			w.retryAfter = time.Duration(s) * time.Second
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *keepWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	w.sum.Write(p)
	if !w.over {
		if w.body.Len()+len(p) > w.limit {
			w.over = true
			w.body.Reset()
		} else {
			w.body.Write(p)
		}
	}
	return w.ResponseWriter.Write(p)
}

func (w *keepWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// noteCode tells the keepWriter under w, found through Unwrap, the code of
// the refusal about to be written, unless the answer has already started.
func noteCode(w http.ResponseWriter, code httpserver.ErrorCode) {
	for w != nil {
		if k, ok := w.(*keepWriter); ok {
			if k.status == 0 {
				k.code = code
			}
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}
