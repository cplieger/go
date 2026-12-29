package callgate_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/httpclient/v2"
)

// endedContext is a context that has already ended.
func endedContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}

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
// then answers; with onAdd its AddWrite answers so instead.
type stallingWrites struct {
	*writeStore
	entered, release chan struct{}
	once             sync.Once
	answerCtx, onAdd bool
}

func (s *stallingWrites) AddWrite(ctx context.Context, at time.Time) error {
	if s.onAdd {
		close(s.entered)
		<-ctx.Done()
		return ctx.Err()
	}
	return s.writeStore.AddWrite(ctx, at)
}

func (s *stallingWrites) CountSince(ctx context.Context, since time.Time) (int, time.Time, error) {
	first := false
	s.once.Do(func() { first = !s.onAdd })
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

func TestWriteCap_anAttemptEndedInTheStoreCountsNoWrite(t *testing.T) {
	for _, tc := range []struct {
		name             string
		answerCtx, onAdd bool
	}{{"store_ignores_ctx", false, false}, {"store_answers_ctx", true, false}, {"add_answers_ctx", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			ws := &stallingWrites{writeStore: &writeStore{}, entered: make(chan struct{}), release: make(chan struct{}), answerCtx: tc.answerCtx, onAdd: tc.onAdd}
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
		waited := false
		select {
		case err = <-res:
		default:
			waited = true
		}
		close(unblock)
		if waited {
			t.Error("Admit still waited on the classification after its gate left")
			err = <-res
		}
		var re *callgate.RefusedError
		if !errors.As(err, &re) || re.Code != callgate.CodeGateRemoved {
			t.Errorf("Admit waiting on a classification as its gate left = %v, want gate_removed", err)
		}
	})
}

func TestGrant_aBindingReleasedDuringAClassificationRefusesTheWaitingAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, unblock := make(chan struct{}, 1), make(chan struct{})
		g := newGate(t, newStore(), hookFed, func(c *callgate.Config) {
			c.Classify = func(error) callgate.Answer {
				entered <- struct{}{}
				<-unblock
				return callgate.Answer{Kind: callgate.OK}
			}
		})
		b := g.Bind(t.Context(), secret("key-a"))
		var err error
		_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			first := admitted(t, ctx, g, read)
			go first.Headers(http.StatusServiceUnavailable, http.Header{})
			<-entered
			res := make(chan error, 1)
			go func() {
				_, err := g.Admit(ctx, read)
				res <- err
			}()
			synctest.Wait()
			b.Release()
			close(unblock)
			err = <-res
			return nil
		})
		var re *callgate.RefusedError
		if !errors.As(err, &re) || re.Code != callgate.CodeBindingReleased {
			t.Errorf("Admit waiting on a classification as its binding was released = %v, want binding_released", err)
		}
	})
}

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

func TestProbe_anEndedContextOnAHeldGateAnswersItsContext(t *testing.T) {
	g := newGate(t, newStore())
	if err := g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: time.Hour}))); err == nil {
		t.Fatal("a Limited answer returned nil")
	}
	called := false
	fn := func(context.Context) error { called = true; return nil }
	_, err := g.Probe(t.Context(), secret("key-a"), fn)
	refusal(t, err, callgate.CodeHeld)
	if _, err := g.Probe(endedContext(t), secret("key-a"), fn); !errors.Is(err, context.Canceled) {
		t.Errorf("Probe on an ended context on a held gate = %v, want context.Canceled", err)
	}
	if called {
		t.Error("Probe ran fn on a held gate")
	}
}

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

// TestWrap_aRequestEndedInAnAppCallbackAnswersItsContext: a request whose
// context ends inside PoolOf or WriteOf, the app's code, calls no more of it
// and answers its context's error before any refusal: destination_refused
// for one outside the destinations, write_redirect for a GET following a
// POST's 303.
func TestWrap_aRequestEndedInAnAppCallbackAnswersItsContext(t *testing.T) {
	for _, tc := range []struct {
		name, in, method, url string
		redirect              bool
	}{
		{"poolof", "poolof", http.MethodPost, "http://elsewhere.test/x", false},
		{"writeof", "writeof", http.MethodPost, "http://elsewhere.test/x", false},
		{"redirect_writeof", "writeof", http.MethodGet, "http://upstream.test/x", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var after []string
			rt := newGate(t, newStore(), func(c *callgate.Config) {
				c.PoolOf = func(*http.Request) string {
					if tc.in == "poolof" {
						cancel()
					}
					return ""
				}
				c.WriteOf = func(*http.Request) (bool, bool) {
					if tc.in == "writeof" {
						cancel()
					} else {
						after = append(after, "writeof")
					}
					return true, true
				}
			}).Wrap(roundTripFunc(func(*http.Request) (*http.Response, error) {
				t.Error("Wrap sent a request that ended in an app callback")
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			}))
			req, err := http.NewRequestWithContext(ctx, tc.method, tc.url, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			if tc.redirect {
				prev, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test/x", http.NoBody)
				if err != nil {
					t.Fatal(err)
				}
				req.Response = &http.Response{StatusCode: http.StatusSeeOther, Request: prev}
			}
			resp, err := rt.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			var re *callgate.RefusedError
			if !errors.Is(err, context.Canceled) || errors.As(err, &re) {
				t.Errorf("RoundTrip of a request ended in %s = %v, want context.Canceled and no refusal", tc.in, err)
			}
			if len(after) != 0 {
				t.Errorf("app callbacks run after the request ended: %v", after)
			}
		})
	}
}

func TestCall_aCallEndedInBudgetAnswersItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var armed atomic.Bool
	b := newGate(t, newStore(), func(c *callgate.Config) {
		c.Budget = func() []callgate.Pool {
			if armed.Load() {
				cancel()
			}
			return nil
		}
	}).Bind(t.Context(), secret("key-a"))
	err := b.Call(ctx, callgate.Person, func(context.Context) error {
		armed.Store(true)
		return answer(callgate.Answer{Kind: callgate.Deferred, Pool: "core"})
	})
	var re *callgate.RefusedError
	if !errors.Is(err, context.Canceled) || errors.As(err, &re) {
		t.Errorf("Call ended in Budget = %v, want context.Canceled and no refusal", err)
	}
}

// TestForget_anEndedContextAnswersItsErrorAtEveryExit: Forget of the zero
// credential, Set.Forget of a key the set does not hold and ForgetRecord's
// scan that matches nothing answer an ended context's error, not nil or a
// refusal.
func TestForget_anEndedContextAnswersItsErrorAtEveryExit(t *testing.T) {
	g := newGate(t, newStore())
	if err := g.Forget(endedContext(t), masked.Secret{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Forget of the zero credential on an ended context = %v, want context.Canceled", err)
	}
	var s callgate.Set
	if err := s.Forget(endedContext(t), "user:9", secret("key-a")); !errors.Is(err, context.Canceled) {
		t.Errorf("Set.Forget of an unknown key on an ended context = %v, want context.Canceled", err)
	}
	rs := &endingRecords{store: newStore()}
	other := callgate.Record{At: time.Now(), Fingerprint: "fp:key-b", Reason: callgate.DisableRefused}
	if err := rs.store.PutDisable(t.Context(), service+"/user:1", other); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	rs.arm(cancel)
	if err := callgate.ForgetRecord(ctx, rs, rs, service, "user:1", secret("key-a")); !errors.Is(err, context.Canceled) {
		t.Errorf("ForgetRecord whose no-match scan ended = %v, want context.Canceled", err)
	}
	if err := callgate.ForgetRecord(endedContext(t), rs, rs, "Bad Service", "user:1", secret("key-a")); !errors.Is(err, context.Canceled) {
		t.Errorf("ForgetRecord of a bad service on an ended context = %v, want context.Canceled", err)
	}
}

// TestAct_anUnsureAnswerHoldsWhenTheContextEnds: a write met a refusing
// status, a read followed, and fn's error reads unsure; the deadline passes
// before the lesson applies, and Act still answers OutcomeUnknown.
func TestAct_anUnsureAnswerHoldsWhenTheContextEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		r := g.Bind(t.Context(), secret("key-a")).Act(ctx, callgate.Person, func(ctx context.Context) error {
			admitted(t, ctx, g, callgate.Attempt{Write: true, Known: true}).Done(true, http.StatusBadRequest)
			admitted(t, ctx, g, callgate.Attempt{Known: true}).Done(true, http.StatusOK)
			time.Sleep(2 * time.Minute)
			return answer(callgate.Answer{Kind: callgate.Refused, Unsure: true})
		})
		if r.Outcome != callgate.OutcomeUnknown || !r.Answer.Unsure || !errors.Is(r.Err, context.DeadlineExceeded) {
			t.Errorf("Act whose unsure error came after its deadline = %+v, want OutcomeUnknown, an unsure Answer and context.DeadlineExceeded", r)
		}
	})
}

// TestAct_aRefusalReturnedAfterTheDeadlineKeepsTheWritesOutcome: a write met
// a refusing status, a read met no answer, the gate refused a third attempt,
// and fn returns that refusal after the deadline: the read's doubt is not the
// write's, so Act answers OutcomeRefused.
func TestAct_aRefusalReturnedAfterTheDeadlineKeepsTheWritesOutcome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		r := g.Bind(t.Context(), secret("key-a")).Act(ctx, callgate.Person, func(ctx context.Context) error {
			admitted(t, ctx, g, callgate.Attempt{Write: true, Known: true}).Done(true, http.StatusBadRequest)
			admitted(t, ctx, g, callgate.Attempt{Known: true}).Done(true, 0)
			_, err := g.Admit(ctx, callgate.Attempt{})
			refusal(t, err, callgate.CodeWriteUnclassified)
			time.Sleep(2 * time.Minute)
			return err
		})
		if r.Outcome != callgate.OutcomeRefused || r.Answer.Unsure || !errors.Is(r.Err, context.DeadlineExceeded) {
			t.Errorf("Act whose fn returned a gate refusal after its deadline = %+v, want OutcomeRefused, a sure Answer and context.DeadlineExceeded", r)
		}
	})
}

func TestAct_aDeferralWhoseDeadlineEndsInBudgetIsRefused(t *testing.T) {
	for _, unsure := range []bool{false, true} {
		inBubble(t, fmt.Sprintf("unsure_%v", unsure), func(t *testing.T) {
			var armed atomic.Bool
			b := newGate(t, newStore(), hookFed, func(c *callgate.Config) {
				c.Budget = func() []callgate.Pool {
					if armed.Load() {
						time.Sleep(2 * time.Minute)
					}
					return nil
				}
			}).Bind(t.Context(), secret("key-a"))
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			r := b.Act(ctx, callgate.Person, func(context.Context) error {
				armed.Store(true)
				return answer(callgate.Answer{Kind: callgate.Deferred, Pool: "core", Unsure: unsure})
			})
			want := callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseTimeout, Unsure: unsure}
			if r.Outcome != callgate.OutcomeRefused || !errors.Is(r.Err, context.DeadlineExceeded) || r.Answer != want {
				t.Errorf("Act of a deferred write whose deadline ended in Budget = %+v, want OutcomeRefused with context.DeadlineExceeded and %+v", r, want)
			}
		})
	}
}

func TestAct_aDeferralAfterAnAnsweredWriteKeepsTheWritesOutcome(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		status                  int
		late, unsure, readFirst bool
		want                    callgate.Outcome
	}{
		{name: "201", status: http.StatusCreated, want: callgate.OutcomeUnknown},
		{name: "201_deadline_in_budget", status: http.StatusCreated, late: true, want: callgate.OutcomeUnknown},
		{name: "409", status: http.StatusConflict, want: callgate.OutcomeRefused},
		{name: "409_deadline_in_budget", status: http.StatusConflict, late: true, want: callgate.OutcomeRefused},
		{name: "409_unsure", status: http.StatusConflict, unsure: true, want: callgate.OutcomeRefused},
		{name: "409_unsure_deadline_in_budget", status: http.StatusConflict, late: true, unsure: true, want: callgate.OutcomeRefused},
		{name: "409_read_then_unsure", status: http.StatusConflict, unsure: true, readFirst: true, want: callgate.OutcomeRefused},
		{name: "409_read_then_unsure_deadline_in_budget", status: http.StatusConflict, late: true, unsure: true, readFirst: true, want: callgate.OutcomeRefused},
	} {
		inBubble(t, tc.name, func(t *testing.T) {
			var armed atomic.Bool
			g := newGate(t, newStore(), hookFed, func(c *callgate.Config) {
				c.Budget = func() []callgate.Pool {
					if armed.Load() {
						time.Sleep(2 * time.Minute)
					}
					return nil
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			r := g.Bind(t.Context(), secret("key-a")).Act(ctx, callgate.Person, func(ctx context.Context) error {
				admitted(t, ctx, g, knownWrite).Done(true, tc.status)
				if tc.readFirst {
					admitted(t, ctx, g, read).Done(true, http.StatusOK)
				}
				armed.Store(tc.late)
				return answer(callgate.Answer{Kind: callgate.Deferred, Pool: "core", Unsure: tc.unsure})
			})
			wantErr, wantKind := callgate.ErrReserve, callgate.Deferred
			if tc.late {
				wantErr, wantKind = context.DeadlineExceeded, callgate.Transient
			}
			if r.Outcome != tc.want || !errors.Is(r.Err, wantErr) || r.Answer.Kind != wantKind {
				t.Errorf("Act whose read-back was deferred after a %d write = %+v, want outcome %d with %v and a %v answer", tc.status, r, tc.want, wantErr, wantKind)
			}
		})
	}
}

func TestAct_aRefusalReadAfterTheDeadlineKeepsItsOutcome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		b := g.Bind(t.Context(), secret("key-a"))
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		r := b.Act(ctx, callgate.Person, func(ctx context.Context) error {
			admitted(t, ctx, g, knownWrite).Done(true, http.StatusUnauthorized)
			time.Sleep(2 * time.Minute)
			return attributedRefused()
		})
		if r.Outcome != callgate.OutcomeRefused || !errors.Is(r.Err, context.DeadlineExceeded) {
			t.Errorf("Act whose refused write was read after its deadline = %+v, want OutcomeRefused with context.DeadlineExceeded", r)
		}
		if s := b.State(); s.Health != callgate.HealthOK {
			t.Errorf("State after a refusal read past the deadline = %+v, want ok", s)
		}
	})
}

type act func(t *testing.T, ctx context.Context, g *callgate.Gate) error

func TestAct_aFailureReturnedAfterTheDeadlineKeepsTheLiveOutcome(t *testing.T) {
	const refusedOut, unknown = callgate.OutcomeRefused, callgate.OutcomeUnknown
	fails := func(err error) act { return func(*testing.T, context.Context, *callgate.Gate) error { return err } }
	wrote := func(status int, err error) act {
		return func(t *testing.T, ctx context.Context, g *callgate.Gate) error {
			adm := admitted(t, ctx, g, knownWrite)
			if status != 0 {
				adm.Headers(status, http.Header{})
			}
			adm.Done(true, status)
			return err
		}
	}
	sendFailed := func(transport, err error) act {
		return func(t *testing.T, ctx context.Context, g *callgate.Gate) error {
			rt := g.Wrap(roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, transport }))
			if sendErr := sendAs(ctx, rt, http.MethodPost, "", "write", nil); !errors.Is(sendErr, transport) {
				t.Fatalf("the write's send = %v, want the transport's %v", sendErr, transport)
			}
			return err
		}
	}
	unclassified := func(t *testing.T, ctx context.Context, g *callgate.Gate) error {
		_, err := g.Admit(ctx, callgate.Attempt{})
		refusal(t, err, callgate.CodeWriteUnclassified)
		return err
	}
	attributed503 := answer(callgate.Answer{Kind: callgate.Transient, Status: http.StatusServiceUnavailable, Attributed: true})
	unattributed502 := answer(callgate.Answer{Kind: callgate.Transient, Status: http.StatusBadGateway})
	noHost := &net.DNSError{Err: "no such host", Name: "upstream.test", IsNotFound: true}
	for _, tc := range []struct {
		name   string
		fn     act
		want   callgate.Outcome
		unsure bool
	}{
		{"ok_kind", fails(okErr(http.StatusBadRequest)), refusedOut, false},
		{"refused", fails(refused()), refusedOut, false},
		{"limited", fails(limited(callgate.Answer{Status: http.StatusTooManyRequests})), refusedOut, false},
		{"attributed_status", fails(attributed503), refusedOut, false},
		{"unattributed_status", fails(unattributed502), unknown, false},
		{"cause_without_a_proof", fails(transient(httpclient.CauseDNS)), unknown, false},
		{"never_sent", fails(&upErr{msg: "unreachable", a: callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseTimeout}, err: slowDial(t, httpclient.WitnessSend)}), refusedOut, false},
		{"cause_after_send", fails(transient(httpclient.CauseReset)), unknown, false},
		{"unsure", fails(answer(callgate.Answer{Kind: callgate.Refused, Unsure: true})), unknown, true},
		{"deferred", fails(answer(callgate.Answer{Kind: callgate.Deferred, Pool: "core"})), refusedOut, false},
		{"deferred_unsure", fails(answer(callgate.Answer{Kind: callgate.Deferred, Pool: "core", Unsure: true})), refusedOut, true},
		{"gate_refusal_before_any_send", unclassified, refusedOut, false},
		{"write_ok_kind", wrote(http.StatusBadRequest, okErr(http.StatusBadRequest)), refusedOut, false},
		{"write_refused", wrote(http.StatusUnauthorized, refused()), refusedOut, false},
		{"write_429_limited", wrote(http.StatusTooManyRequests, limited(callgate.Answer{Status: http.StatusTooManyRequests})), refusedOut, false},
		{"write_attributed_status", wrote(http.StatusServiceUnavailable, attributed503), refusedOut, false},
		{"write_unattributed_status", wrote(http.StatusBadGateway, unattributed502), unknown, false},
		{"write_cause_without_a_proof", sendFailed(noHost, transient(httpclient.CauseDNS)), unknown, false},
		{"write_cause_after_send", sendFailed(errors.New("connection lost"), transient(httpclient.CauseReset)), unknown, false},
		{"write_unsure", wrote(http.StatusBadRequest, answer(callgate.Answer{Kind: callgate.OK, Status: http.StatusBadRequest, Unsure: true})), unknown, true},
		{"write_200_ok_kind", wrote(http.StatusOK, okErr(http.StatusOK)), refusedOut, false},
		{"write_200_refused", wrote(http.StatusOK, answer(callgate.Answer{Kind: callgate.Refused, Status: http.StatusOK})), refusedOut, false},
		{"write_200_limited", wrote(http.StatusOK, limited(callgate.Answer{Status: http.StatusOK})), refusedOut, false},
		{"write_200_then_an_error_nobody_knows", wrote(http.StatusOK, answer(callgate.Answer{Kind: callgate.OK})), unknown, false},
		{"write_200_then_another_reads_404", wrote(http.StatusOK, okErr(http.StatusNotFound)), unknown, false},
		{"write_502_then_an_error_nobody_knows", wrote(http.StatusBadGateway, answer(callgate.Answer{Kind: callgate.OK})), unknown, false},
		{"write_unanswered_refused", wrote(0, refused()), unknown, false},
		{"write_200_then_another_read_that_never_left", wrote(http.StatusOK, transient(httpclient.CauseRefused)), unknown, false},
		{"write_400_then_another_read_that_never_left", wrote(http.StatusBadRequest, transient(httpclient.CauseRefused)), refusedOut, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, late := range []bool{false, true} {
				name := "live"
				if late {
					name = "ended"
				}
				inBubble(t, name, func(t *testing.T) {
					g := newGate(t, newStore(), writesBy)
					ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
					defer cancel()
					r := g.Bind(t.Context(), secret("key-a")).Act(ctx, callgate.Person, func(ctx context.Context) error {
						err := tc.fn(t, ctx, g)
						if late {
							time.Sleep(2 * time.Minute)
						}
						return err
					})
					if r.Outcome != tc.want {
						t.Errorf("Outcome = %d, want %d (%+v)", r.Outcome, tc.want, r)
					}
					want := callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseTimeout, Unsure: tc.unsure}
					if late && (!errors.Is(r.Err, context.DeadlineExceeded) || r.Answer != want) {
						t.Errorf("Act whose fn returned after its deadline = %+v, want context.DeadlineExceeded and %+v", r, want)
					}
				})
			}
		})
	}
}
