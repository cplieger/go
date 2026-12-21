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
	"github.com/cplieger/go/masked"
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

// TestAct_anAttemptStoppedUnsentTeachesNothing: an attempt the gate stops
// unsent because its own context ended teaches the call nothing: Act answers
// OutcomeRefused with a zero Answer, the gate learns no cooldown, and the
// observer hears canceled. So does a call whose own deadline passed first.
func TestAct_anAttemptStoppedUnsentTeachesNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
		end  func(context.Context) (context.Context, context.CancelFunc)
	}{
		{"canceled", context.Canceled, func(ctx context.Context) (context.Context, context.CancelFunc) {
			actx, cancel := context.WithCancel(ctx)
			cancel()
			return actx, cancel
		}},
		{"past_its_deadline", context.DeadlineExceeded, func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithDeadline(ctx, time.Now().Add(-time.Second))
		}},
		{"the_call_past_its_deadline", context.DeadlineExceeded, func(ctx context.Context) (context.Context, context.CancelFunc) {
			time.Sleep(2 * time.Minute)
			return ctx, func() {}
		}},
	} {
		inBubble(t, tc.name, func(t *testing.T) {
			var heard atomic.Value
			var classified atomic.Int32
			g := newGate(t, newStore(), hookFed, func(c *callgate.Config) {
				c.Observer.Call = func(_ string, _ callgate.Class, result string, _ time.Duration) { heard.Store(result) }
				c.Classify = func(err error) callgate.Answer { classified.Add(1); return classify(err) }
			})
			b := g.Bind(t.Context(), secret("key-a"))
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			for range 5 { // the gate cools after 5 Transient answers in its window
				r := b.Act(ctx, callgate.Person, func(ctx context.Context) error {
					actx, cancel := tc.end(ctx)
					defer cancel()
					_, err := g.Admit(actx, callgate.Attempt{Write: true, Known: true})
					return err
				})
				if r.Outcome != callgate.OutcomeRefused || r.Answer != (callgate.Answer{}) || !errors.Is(r.Err, tc.want) {
					t.Fatalf("Act whose only attempt the gate stopped unsent = %+v, want OutcomeRefused, a zero Answer and %v", r, tc.want)
				}
				if got, _ := heard.Load().(string); got != "canceled" {
					t.Errorf("Observer.Call heard the stopped attempt as %q, want canceled", got)
				}
				if tc.name == "the_call_past_its_deadline" {
					break
				}
			}
			if s := g.State(); s.Health != callgate.HealthOK {
				t.Errorf("State after attempts stopped unsent = %+v, want ok", s)
			}
			if n := classified.Load(); n != 0 {
				t.Errorf("Classify read %d stopped attempts' errors, want none", n)
			}
		})
	}
}

// TestProbe_anAttemptStoppedUnsentIsHeardCanceled: Probe's fn whose attempt
// the gate stopped unsent is heard as canceled, never classified.
func TestProbe_anAttemptStoppedUnsentIsHeardCanceled(t *testing.T) {
	var heard atomic.Value
	var classified atomic.Int32
	g := newGate(t, newStore(), hookFed, func(c *callgate.Config) {
		c.Observer.Call = func(_ string, _ callgate.Class, result string, _ time.Duration) { heard.Store(result) }
		c.Classify = func(err error) callgate.Answer { classified.Add(1); return classify(err) }
	})
	_, err := g.Probe(t.Context(), secret("key-a"), func(ctx context.Context) error {
		actx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := g.Admit(actx, callgate.Attempt{})
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Probe whose attempt the gate stopped unsent = %v, want context.Canceled", err)
	}
	if got, _ := heard.Load().(string); got != "canceled" {
		t.Errorf("Observer.Call heard the probe as %q, want canceled", got)
	}
	if n := classified.Load(); n != 0 {
		t.Errorf("Classify read the stopped attempt's error %d times, want never", n)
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

// TestCall_aCallEndedInBudgetAnswersItsContext: a call whose context ends
// while Budget runs for its upstream_reserve answers its context's error.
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

// TestAct_aStopBesideAGrantedWriteIsUnknown: a call that returns a parallel
// read's stop while its granted write has not answered yet may have run that
// write: Act never answers OutcomeRefused for it.
func TestAct_aStopBesideAGrantedWriteIsUnknown(t *testing.T) {
	g := newGate(t, newStore(), hookFed)
	r := g.Bind(t.Context(), secret("key-a")).Act(t.Context(), callgate.Person, func(ctx context.Context) error {
		if _, err := g.Admit(ctx, callgate.Attempt{Write: true, Known: true}); err != nil {
			return err
		}
		actx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := g.Admit(actx, callgate.Attempt{Known: true})
		return err
	})
	if r.Outcome != callgate.OutcomeUnknown || !errors.Is(r.Err, context.Canceled) {
		t.Errorf("Act returning a read's stop beside a granted write = %+v, want OutcomeUnknown with context.Canceled", r)
	}
}

// TestCall_aLimitJoinedWithAStopIsLearned: an error that joins the gate's
// stop of one attempt with another attempt's limit is classified, so the
// limit holds.
func TestCall_aLimitJoinedWithAStopIsLearned(t *testing.T) {
	g := newGate(t, newStore(), hookFed)
	b := g.Bind(t.Context(), secret("key-a"))
	_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
		actx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := g.Admit(actx, callgate.Attempt{Known: true})
		return errors.Join(err, limited(callgate.Answer{RetryAfter: time.Minute}))
	})
	if called, err := ran(t, b, callgate.Person); called || err == nil {
		t.Errorf("a call after a joined limit: ran %v, err %v; want it held", called, err)
	} else {
		refusal(t, err, "upstream_held")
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
}
