package callgate_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
)

// endedContext is a context that has already ended.
func endedContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

// TestCall_anEndedContextRunsNothing: a call of any class whose context has
// ended answers the context's error and never runs fn.
func TestCall_anEndedContextRunsNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    callgate.Class
	}{{"person", callgate.Person}, {"background", callgate.Background}, {"held", callgate.Held}} {
		t.Run(tc.name, func(t *testing.T) {
			b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
			called := false
			err := b.Call(endedContext(t), tc.c, func(context.Context) error { called = true; return nil })
			if called {
				t.Error("fn ran for a call whose context had ended")
			}
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Call on an ended context = %v, want context.Canceled", err)
			}
		})
	}
}

// TestAttempt_anEndedContextIsAdmittedNowhere: Admit and Wrap admit no
// attempt whose context has ended, so nothing is sent.
func TestAttempt_anEndedContextIsAdmittedNowhere(t *testing.T) {
	t.Run("admit", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		adm, err := g.Admit(endedContext(t), read)
		if adm != nil || !errors.Is(err, context.Canceled) {
			t.Errorf("Admit on an ended context = (%v, %v), want (nil, context.Canceled)", adm, err)
		}
	})
	t.Run("write_cap", func(t *testing.T) {
		ws := &writeStore{}
		_, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		req, err := http.NewRequestWithContext(endedContext(t), http.MethodPost, "http://upstream.test/x", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := rt.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("RoundTrip of a write on an ended context = %v, want context.Canceled", err)
		}
		if n := len(ws.writes()); n != 0 {
			t.Errorf("writes counted for an ended attempt = %d, want 0", n)
		}
		if n := len(u.sends()); n != 0 {
			t.Errorf("upstream sends = %d, want 0", n)
		}
	})
	t.Run("wrap", func(t *testing.T) {
		sent := false
		rt := newGate(t, newStore()).Wrap(roundTripFunc(func(*http.Request) (*http.Response, error) {
			sent = true
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		}))
		req, err := http.NewRequestWithContext(endedContext(t), http.MethodGet, "http://upstream.test/x", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := rt.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if sent {
			t.Error("Wrap sent an attempt whose context had ended")
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("RoundTrip on an ended context = %v, want context.Canceled", err)
		}
	})
}

// stallingWrites holds the write cap's first count until the test lets it
// go, or, with answerCtx, until the attempt's context ends, whose error it
// then answers.
type stallingWrites struct {
	*writeStore
	entered, release chan struct{}
	once             sync.Once
	answerCtx        bool
}

func (s *stallingWrites) CountSince(ctx context.Context, since time.Time) (int, time.Time, error) {
	first := false
	s.once.Do(func() { first = true })
	if first {
		close(s.entered)
		if s.answerCtx {
			<-ctx.Done()
			return 0, time.Time{}, ctx.Err()
		}
		<-s.release
	}
	return s.writeStore.CountSince(ctx, since)
}

// TestWriteCap_anAttemptEndedInTheStoreCountsNoWrite: an attempt whose
// context ends while the write cap reads its store answers the context's
// error, never store_unavailable, and commits no write.
func TestWriteCap_anAttemptEndedInTheStoreCountsNoWrite(t *testing.T) {
	for _, tc := range []struct {
		name      string
		answerCtx bool
	}{{"store_ignores_ctx", false}, {"store_answers_ctx", true}} {
		t.Run(tc.name, func(t *testing.T) {
			ws := &stallingWrites{writeStore: &writeStore{}, entered: make(chan struct{}), release: make(chan struct{}), answerCtx: tc.answerCtx}
			g := newGate(t, newStore(), hookFed, func(c *callgate.Config) {
				c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 2, Window: time.Hour}}}
			})
			ctx, cancel := context.WithCancel(t.Context())
			res := make(chan error, 1)
			go func() {
				_, err := g.Admit(ctx, knownWrite)
				res <- err
			}()
			<-ws.entered
			cancel()
			close(ws.release)
			err := <-res
			var re *callgate.RefusedError
			if !errors.Is(err, context.Canceled) || errors.As(err, &re) {
				t.Errorf("Admit ended during the write cap's count = %v, want context.Canceled and no refusal", err)
			}
			if n := len(ws.writes()); n != 0 {
				t.Errorf("writes counted for the ended attempt = %d, want 0", n)
			}
		})
	}
}

// TestGrant_aGateRemovedDuringAClassificationRefusesTheWaitingAttempt: an
// attempt waiting out another attempt's classification answers gate_removed
// once its gate leaves its Set, and is not granted when the classification
// ends after.
func TestGrant_aGateRemovedDuringAClassificationRefusesTheWaitingAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, unblock := make(chan struct{}, 1), make(chan struct{})
		s := &callgate.Set{}
		g, err := s.Add("user:1", config(newStore(), hookFed, func(c *callgate.Config) {
			c.Classify = func(error) callgate.Answer {
				entered <- struct{}{}
				<-unblock
				return callgate.Answer{Kind: callgate.OK}
			}
		}))
		if err != nil {
			t.Fatalf("Add: %v", err)
		}
		first := admitted(t, t.Context(), g, read)
		go first.Headers(http.StatusServiceUnavailable, http.Header{})
		<-entered
		res := make(chan error, 1)
		go func() {
			_, err := g.Admit(t.Context(), read)
			res <- err
		}()
		synctest.Wait()
		s.Remove("user:1")
		synctest.Wait()
		close(unblock)
		err = <-res
		var re *callgate.RefusedError
		if !errors.As(err, &re) || re.Code != callgate.CodeGateRemoved {
			t.Errorf("Admit waiting on a classification as its gate left = %v, want gate_removed", err)
		}
	})
}

// TestProbe_anEndedContextRunsNothing: a Probe whose context has ended
// answers the context's error and never runs fn.
func TestProbe_anEndedContextRunsNothing(t *testing.T) {
	g := newGate(t, newStore())
	called := false
	_, err := g.Probe(endedContext(t), secret("key-a"), func(context.Context) error { called = true; return nil })
	if called {
		t.Error("Probe ran fn for an ended context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Probe on an ended context = %v, want context.Canceled", err)
	}
}

// TestWrap_anEndedRequestOutsideTheDestinationsAnswersItsContext: an ended
// request answers its context's error before any request rule, and reaches
// no PoolOf.
func TestWrap_anEndedRequestOutsideTheDestinationsAnswersItsContext(t *testing.T) {
	pooled := false
	rt := newGate(t, newStore(), func(c *callgate.Config) {
		c.PoolOf = func(*http.Request) string { pooled = true; return "" }
	}).Wrap(roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("Wrap sent an ended request")
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))
	req, err := http.NewRequestWithContext(endedContext(t), http.MethodGet, "http://elsewhere.test/x", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("RoundTrip of an ended request outside the destinations = %v, want context.Canceled", err)
	}
	if pooled {
		t.Error("PoolOf ran for an ended request")
	}
}

// stallingRecords answers the record read with the caller's context error
// once that context ends, while armed.
type stallingRecords struct {
	*store
	entered chan struct{}
	armed   atomic.Bool
}

func (s *stallingRecords) Disables(ctx context.Context, gate string) ([]callgate.Record, error) {
	if s.armed.CompareAndSwap(true, false) {
		close(s.entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.store.Disables(ctx, gate)
}

// TestCall_aCallEndedInTheRecordCheckAnswersItsContext: a call whose context
// ends while its credential's records are read answers the context's error,
// never credential_wait, and runs nothing.
func TestCall_aCallEndedInTheRecordCheckAnswersItsContext(t *testing.T) {
	st := newStore()
	st.fault(&st.readErr, errors.New("store down"))
	rs := &stallingRecords{store: st, entered: make(chan struct{})}
	b := newGate(t, st, func(c *callgate.Config) { c.Disables = rs }).Bind(t.Context(), secret("key-a"))
	st.fault(&st.readErr, nil)
	rs.armed.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	called := false
	res := make(chan error, 1)
	go func() { res <- b.Call(ctx, callgate.Person, func(context.Context) error { called = true; return nil }) }()
	<-rs.entered
	cancel()
	err := <-res
	var re *callgate.RefusedError
	if !errors.Is(err, context.Canceled) || errors.As(err, &re) {
		t.Errorf("Call ended during its record check = %v, want context.Canceled and no refusal", err)
	}
	if called {
		t.Error("fn ran for a call whose context ended in its record check")
	}
}
