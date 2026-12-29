package callgate_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/core/masked"
)

// endingWrites ends the attempt's context inside its first store call of
// kind on, which then answers the context's error with answer set, or
// succeeds as a store that ignores its context does, and counts the store
// calls started after that.
type endingWrites struct {
	*writeStore
	cancel context.CancelFunc
	on     string
	answer bool
	ended  atomic.Bool
	after  atomic.Int32
}

// step reports whether this call ended the context and answers its error.
func (s *endingWrites) step(ctx context.Context, kind string) error {
	switch {
	case s.ended.Load():
		s.after.Add(1)
	case kind == s.on:
		s.cancel()
		s.ended.Store(true)
		if s.answer {
			return ctx.Err()
		}
	}
	return nil
}

func (s *endingWrites) CountSince(ctx context.Context, since time.Time) (int, time.Time, error) {
	if err := s.step(ctx, "count"); err != nil {
		return 0, time.Time{}, err
	}
	return s.writeStore.CountSince(ctx, since)
}

func (s *endingWrites) AddWrite(ctx context.Context, at time.Time) error {
	if err := s.step(ctx, "add"); err != nil {
		return err
	}
	return s.writeStore.AddWrite(ctx, at)
}

func (s *endingWrites) PruneBefore(ctx context.Context, before time.Time) error {
	if err := s.step(ctx, "prune"); err != nil {
		return err
	}
	return s.writeStore.PruneBefore(ctx, before)
}

func TestWriteCap_noStoreCallStartsOnceTheAttemptEnded(t *testing.T) {
	for _, tc := range []struct {
		name, on string
		limit    int // with one write already in the window
		answer   bool
		counted  int // writes in the store after the attempt
	}{
		{"prune", "prune", 1, false, 1},
		{"prune_answers_ctx", "prune", 1, true, 1},
		{"count", "count", 1, false, 1},
		// AddWrite started live: the write stays counted, and grant sends nothing.
		{"add_ignores_ctx", "add", 2, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			ws := &endingWrites{writeStore: &writeStore{}, cancel: cancel, on: tc.on, answer: tc.answer}
			if err := ws.writeStore.AddWrite(t.Context(), time.Now().Add(-time.Minute)); err != nil {
				t.Fatal(err)
			}
			logs, buf := logTo()
			g := newGate(t, newStore(), hookFed, logs, func(c *callgate.Config) {
				c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: tc.limit, Window: time.Hour}}}
			})
			_, err := g.Admit(ctx, knownWrite)
			var re *callgate.RefusedError
			if !errors.Is(err, context.Canceled) || errors.As(err, &re) {
				t.Errorf("Admit ended in the write cap's %s = %v, want context.Canceled and no refusal", tc.on, err)
			}
			if n := ws.after.Load(); n != 0 {
				t.Errorf("store calls started after the attempt ended = %d, want 0", n)
			}
			if n := len(ws.writes()); n != tc.counted {
				t.Errorf("writes counted = %d, want %d", n, tc.counted)
			}
			if strings.Contains(buf.String(), "could not be pruned") {
				t.Errorf("an ended attempt's prune was logged as a failure: %s", buf)
			}
		})
	}
}

// endingRecords is a record store whose Hash, with hashWaits, returns only
// once its context ends, still answering a fingerprint, and whose Verify ends
// the context armed in cancel; it counts the store calls started after
// either.
type endingRecords struct {
	*store
	hashWaits bool
	cancel    atomic.Pointer[context.CancelFunc]
	deleted   atomic.Pointer[context.CancelFunc] // ended after the next delete
	ended     atomic.Bool
	after     atomic.Int32
	reads     atomic.Int32
	deletes   atomic.Int32
}

func (s *endingRecords) started() {
	if s.ended.Load() {
		s.after.Add(1)
	}
}

func (s *endingRecords) Hash(ctx context.Context, c masked.Secret) (string, error) {
	s.started()
	if s.hashWaits {
		<-ctx.Done()
		s.ended.Store(true)
	}
	return s.store.Hash(context.WithoutCancel(ctx), c)
}

func (s *endingRecords) Verify(ctx context.Context, fp string, c masked.Secret) (bool, error) {
	s.started()
	match, err := s.store.Verify(ctx, fp, c)
	if cancel := s.cancel.Swap(nil); cancel != nil {
		(*cancel)()
		s.ended.Store(true)
	}
	return match, err
}

func (s *endingRecords) Disables(ctx context.Context, gate string) ([]callgate.Record, error) {
	s.started()
	s.reads.Add(1)
	return s.store.Disables(ctx, gate)
}

func (s *endingRecords) PutDisable(ctx context.Context, gate string, r callgate.Record) error {
	s.started()
	return s.store.PutDisable(ctx, gate, r)
}

func (s *endingRecords) DeleteDisable(ctx context.Context, gate, fingerprint string) error {
	s.started()
	s.deletes.Add(1)
	err := s.store.DeleteDisable(ctx, gate, fingerprint)
	if cancel := s.deleted.Swap(nil); cancel != nil {
		(*cancel)()
	}
	return err
}

// arm makes the next Verify end ctx's cancel.
func (s *endingRecords) arm(cancel context.CancelFunc) { s.cancel.Store(&cancel) }

func TestDisableSave_noStoreCallStartsOnceItsTimeoutEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rs := &endingRecords{store: newStore(), hashWaits: true}
		b := newGate(t, rs.store, func(c *callgate.Config) { c.Disables = rs }).Bind(t.Context(), secret("key-a"))
		if err := b.Call(t.Context(), callgate.Person, returns(attributedRefused())); err == nil {
			t.Fatal("an attributed refusal returned nil")
		}
		if n := rs.after.Load(); n != 0 {
			t.Errorf("store calls started after the save's timeout ended = %d, want 0", n)
		}
		if s := b.State(); s.Code != callgate.StateCredentialDisabled || !strings.Contains(s.Reason, "(not stored)") {
			t.Errorf("State after a save that timed out = %+v, want credential_disabled, not stored", s)
		}
	})
}

func TestForget_deletesNothingOnceItsContextEnded(t *testing.T) {
	rs := &endingRecords{store: newStore()}
	rec := callgate.Record{At: time.Now(), Fingerprint: "fp:key-a", Reason: callgate.DisableRefused}
	if err := rs.store.PutDisable(t.Context(), service, rec); err != nil {
		t.Fatal(err)
	}
	g := newGate(t, rs.store, func(c *callgate.Config) { c.Disables = rs })
	ctx, cancel := context.WithCancel(t.Context())
	rs.arm(cancel)
	if err := g.Forget(ctx, secret("key-a")); !errors.Is(err, context.Canceled) {
		t.Errorf("Forget ended in its last Verify = %v, want context.Canceled", err)
	}
	if n := rs.deletes.Load(); n != 0 {
		t.Errorf("records deleted after Forget's context ended = %d, want 0", n)
	}
}

// TestForget_aDeleteCompletedAsItsContextEndsIsApplied: a Forget whose
// context ends just after its one delete completed answers nil and clears
// the credential, so the next call runs.
func TestForget_aDeleteCompletedAsItsContextEndsIsApplied(t *testing.T) {
	rs := &endingRecords{store: newStore()}
	g := newGate(t, rs.store, func(c *callgate.Config) { c.Disables = rs })
	b := g.Bind(t.Context(), secret("key-a"))
	if err := b.Call(t.Context(), callgate.Person, returns(attributedRefused())); err == nil {
		t.Fatal("an attributed refusal returned nil")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rs.deleted.Store(&cancel)
	if err := g.Forget(ctx, secret("key-a")); err != nil {
		t.Errorf("Forget ended just after its delete completed = %v, want nil", err)
	}
	if n := rs.deletes.Load(); n != 1 {
		t.Errorf("records deleted = %d, want 1", n)
	}
	if called, err := ran(t, b, callgate.Person); !called || err != nil {
		t.Errorf("a call after the forget: ran %v, err %v; want it run", called, err)
	}
}

func TestRecordCheck_anEndedCheckLeavesTheCredentialUnchecked(t *testing.T) {
	rs := &endingRecords{store: newStore()}
	other := callgate.Record{At: time.Now(), Fingerprint: "fp:key-b", Reason: callgate.DisableRefused}
	if err := rs.store.PutDisable(t.Context(), service, other); err != nil {
		t.Fatal(err)
	}
	g := newGate(t, rs.store, func(c *callgate.Config) { c.Disables = rs })
	ctx, cancel := context.WithCancel(t.Context())
	rs.arm(cancel)
	b := g.Bind(ctx, secret("key-a"))
	if err := b.Call(t.Context(), callgate.Person, returns(nil)); err != nil {
		t.Fatalf("Call after Bind's ended check = %v, want nil", err)
	}
	if n := rs.reads.Load(); n != 2 {
		t.Errorf("record reads = %d, want 2 (Bind's check ended, so the call checks again)", n)
	}
}

// cancelOnLog ends the cancel armed in it at the next record logged.
type cancelOnLog struct {
	cancel *atomic.Pointer[context.CancelFunc]
}

func (cancelOnLog) Enabled(context.Context, slog.Level) bool { return true }

func (h cancelOnLog) Handle(context.Context, slog.Record) error {
	if cancel := h.cancel.Swap(nil); cancel != nil {
		(*cancel)()
	}
	return nil
}

func (h cancelOnLog) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h cancelOnLog) WithGroup(string) slog.Handler { return h }

func TestCall_aCallEndedAsItsRecordCheckFailsAnswersItsContext(t *testing.T) {
	st := newStore()
	st.fault(&st.readErr, errors.New("store down"))
	ctx, cancel := context.WithCancel(t.Context())
	armed := &atomic.Pointer[context.CancelFunc]{}
	b := newGate(t, st, func(c *callgate.Config) { c.Logger = slog.New(cancelOnLog{cancel: armed}) }).Bind(t.Context(), secret("key-a"))
	armed.Store(&cancel)
	called := false
	err := b.Call(ctx, callgate.Person, func(context.Context) error { called = true; return nil })
	var re *callgate.RefusedError
	if !errors.Is(err, context.Canceled) || errors.As(err, &re) {
		t.Errorf("Call ended as its record check's failure was logged = %v, want context.Canceled and no refusal", err)
	}
	if called {
		t.Error("fn ran for a call whose context ended in its record check")
	}
}

func TestAttempt_anUnclassifiedWriteEndedAsItIsLoggedAnswersItsContext(t *testing.T) {
	armed := &atomic.Pointer[context.CancelFunc]{}
	g := newGate(t, newStore(), hookFed, func(c *callgate.Config) { c.Logger = slog.New(cancelOnLog{cancel: armed}) })
	var err error
	g.Bind(t.Context(), secret("key-a")).Act(t.Context(), callgate.Person, func(ctx context.Context) error {
		actx, cancel := context.WithCancel(ctx)
		defer cancel()
		armed.Store(&cancel)
		_, err = g.Admit(actx, callgate.Attempt{Write: true})
		return err
	})
	var re *callgate.RefusedError
	if !errors.Is(err, context.Canceled) || errors.As(err, &re) {
		t.Errorf("Admit of an unclassified write ended as it was logged = %v, want context.Canceled and no refusal", err)
	}
}

func TestSettle_anEndedContextRunsNoReread(t *testing.T) {
	errAction := errors.New("the write's answer was lost")
	unknown := callgate.Result{Outcome: callgate.OutcomeUnknown, Err: errAction, Answer: callgate.Answer{Kind: callgate.Transient}}
	called := false
	r := callgate.Settle(endedContext(t), unknown, func(context.Context) (bool, error) {
		called = true
		return true, nil
	})
	if called {
		t.Error("Settle ran the re-read on an ended context")
	}
	if r.Outcome != callgate.OutcomeUnknown || !errors.Is(r.Err, errAction) || !errors.Is(r.Err, context.Canceled) || r.Answer.Kind != callgate.Transient {
		t.Errorf("Settle on an ended context = %+v, want the unknown result kept with context.Canceled joined", r)
	}
}

func TestForget_anEndedForgetOrProbeLeavesMemoryAsItWas(t *testing.T) {
	for _, op := range []string{"forget", "probe"} {
		t.Run(op, func(t *testing.T) {
			rs := &endingRecords{store: newStore()}
			rs.fault(&rs.putErr, errors.New("store down"))
			var heard atomic.Value
			g := newGate(t, rs.store, func(c *callgate.Config) {
				c.Disables = rs
				c.Observer.Call = func(_ string, _ callgate.Class, result string, _ time.Duration) { heard.Store(result) }
			})
			b := g.Bind(t.Context(), secret("key-a"))
			if err := b.Call(t.Context(), callgate.Person, returns(attributedRefused())); err == nil {
				t.Fatal("an attributed refusal returned nil")
			}
			rs.fault(&rs.putErr, nil)
			// Another credential's record, so the delete pass verifies once and finds no match.
			other := callgate.Record{At: time.Now(), Fingerprint: "fp:key-b", Reason: callgate.DisableRefused}
			if err := rs.store.PutDisable(t.Context(), service, other); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			rs.arm(cancel)
			var err error
			if op == "forget" {
				err = g.Forget(ctx, secret("key-a"))
			} else {
				_, err = g.Probe(ctx, secret("key-a"), returns(nil))
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s ended in its delete pass = %v, want context.Canceled", op, err)
			}
			if s := b.State(); s.Code != callgate.StateCredentialDisabled {
				t.Errorf("State after the ended %s = %+v, want credential_disabled still", op, s)
			}
			if got, _ := heard.Load().(string); op == "probe" && got != "canceled" {
				t.Errorf("Observer.Call heard the probe ended in its cleanup as %q, want canceled", got)
			}
		})
	}
}

// TestProbe_theObserverHearsAFailedCleanupAsAnError: a passing Probe whose
// record cleanup fails, here with the store's own deadline under a live
// context, is heard as error, not ok and not canceled.
func TestProbe_theObserverHearsAFailedCleanupAsAnError(t *testing.T) {
	st := newStore()
	var heard atomic.Value
	g := newGate(t, st, func(c *callgate.Config) {
		c.Observer.Call = func(_ string, _ callgate.Class, result string, _ time.Duration) { heard.Store(result) }
	})
	st.fault(&st.readErr, context.DeadlineExceeded)
	if _, err := g.Probe(t.Context(), secret("key-a"), returns(nil)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Probe whose cleanup read failed = %v, want the store's error", err)
	}
	if got, _ := heard.Load().(string); got != "error" {
		t.Errorf("Observer.Call heard the failed cleanup as %q, want error", got)
	}
}

// TestProbe_aStoreFailureAsTheProbeEndsIsHeardAsAnError: a passing Probe's
// cleanup that fails in the store while the probe's context ends answers the
// store's error and is heard as error, also when the store's error is the
// context's own value.
func TestProbe_aStoreFailureAsTheProbeEndsIsHeardAsAnError(t *testing.T) {
	errDown := errors.New("store down")
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"store_error", errDown},
		{"store_error_joined_with_the_cancel", errors.Join(errDown, context.Canceled)},
		{"the_stores_own_cancel_error", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newStore()
			rs := &hookedRecords{store: st}
			var heard atomic.Value
			g := newGate(t, st, func(c *callgate.Config) {
				c.Disables = rs
				c.Observer.Call = func(_ string, _ callgate.Class, result string, _ time.Duration) { heard.Store(result) }
			})
			st.fault(&st.readErr, tc.err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			hook := func() { cancel() }
			rs.hook.Store(&hook)
			if _, err := g.Probe(ctx, secret("key-a"), returns(nil)); !errors.Is(err, tc.err) {
				t.Fatalf("Probe whose cleanup read failed as it ended = %v, want the store's error", err)
			}
			if got, _ := heard.Load().(string); got != "error" {
				t.Errorf("Observer.Call heard the failed cleanup as %q, want error", got)
			}
		})
	}
}

func TestProbe_aCleanupEndedBeforeItsDeleteIsHeardAsCanceled(t *testing.T) {
	rs := &endingRecords{store: newStore()}
	var heard atomic.Value
	g := newGate(t, rs.store, func(c *callgate.Config) {
		c.Disables = rs
		c.Observer.Call = func(_ string, _ callgate.Class, result string, _ time.Duration) { heard.Store(result) }
	})
	own := callgate.Record{At: time.Now(), Fingerprint: "fp:key-a", Reason: callgate.DisableRefused}
	if err := rs.store.PutDisable(t.Context(), service, own); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	rs.arm(cancel)
	cleared, err := g.Probe(ctx, secret("key-a"), returns(nil))
	if cleared || !errors.Is(err, context.Canceled) {
		t.Errorf("Probe whose context ended in its cleanup's match = %v, %v; want false and context.Canceled", cleared, err)
	}
	if n := rs.deletes.Load(); n != 0 {
		t.Errorf("deletes after the context ended = %d, want 0", n)
	}
	if got, _ := heard.Load().(string); got != "canceled" {
		t.Errorf("Observer.Call heard the ended cleanup as %q, want canceled", got)
	}
}

// TestProbe_aCleanupEndedWaitingForTheRecordsLockIsHeardAsCanceled: a
// passing Probe whose cleanup waits out its deadline behind a Forget's store
// read is heard as canceled, and fn ran while the deadline was still ahead.
func TestProbe_aCleanupEndedWaitingForTheRecordsLockIsHeardAsCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		br := &blockingRead{store: st, entered: make(chan struct{}, 1), release: make(chan struct{})}
		var heard atomic.Value
		g := newGate(t, st, func(c *callgate.Config) {
			c.Disables = br
			c.Observer.Call = func(_ string, _ callgate.Class, result string, _ time.Duration) { heard.Store(result) }
		})
		br.block.Store(true)
		forgot := make(chan error, 1)
		go func() { forgot <- g.Forget(t.Context(), secret("key-b")) }()
		<-br.entered
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		var ranLive bool
		cleared, err := g.Probe(ctx, secret("key-a"), func(ctx context.Context) error {
			ranLive = ctx.Err() == nil
			return nil
		})
		close(br.release)
		if err := <-forgot; err != nil {
			t.Errorf("the Forget that held the records lock = %v, want nil", err)
		}
		if !ranLive {
			t.Error("fn ran on an ended context, want the deadline to pass in the cleanup")
		}
		if cleared || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Probe whose cleanup waited out its deadline for the records lock = %v, %v; want false and context.DeadlineExceeded", cleared, err)
		}
		if got, _ := heard.Load().(string); got != "canceled" {
			t.Errorf("Observer.Call heard the cleanup ended at the records lock as %q, want canceled", got)
		}
	})
}
