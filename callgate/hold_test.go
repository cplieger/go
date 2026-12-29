package callgate_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/core/errcode"
)

// pooled is a gate whose attempts name their pool, with a transport that
// records what it was sent.
func pooled(t *testing.T, mods ...func(*callgate.Config)) (*callgate.Gate, *callgate.Binding, http.RoundTripper, *upstream) {
	t.Helper()
	u := &upstream{}
	g := newGate(t, newStore(), append([]func(*callgate.Config){func(c *callgate.Config) { c.PoolOf = poolOf }}, mods...)...)
	return g, g.Bind(t.Context(), secret("key-a")), g.Wrap(u), u
}

// sendOn sends one Person attempt on pool through rt and returns its error.
func sendOn(t *testing.T, b *callgate.Binding, rt http.RoundTripper, pool string) error {
	t.Helper()
	return b.Call(t.Context(), callgate.Person, attempt(rt, pool, nil))
}

// heldOn fails t unless an attempt on pool is refused upstream_held until
// until and sent nowhere.
func heldOn(t *testing.T, b *callgate.Binding, rt http.RoundTripper, u *upstream, pool string, until time.Time) {
	t.Helper()
	before := len(u.sends())
	refusedUntil(t, sendOn(t, b, rt, pool), "upstream_held", until)
	if got := u.sends(); len(got) != before {
		t.Errorf("an attempt on held pool %q was sent: %v", pool, got[before:])
	}
}

// runsOn fails t unless an attempt on pool is sent.
func runsOn(t *testing.T, b *callgate.Binding, rt http.RoundTripper, u *upstream, pool string) {
	t.Helper()
	if err := sendOn(t, b, rt, pool); err != nil {
		t.Errorf("an attempt on pool %q: %v; want it sent", pool, err)
	}
	if got := u.sends(); len(got) == 0 || got[len(got)-1] != pool {
		t.Errorf("sent %v; want the last attempt on %q", got, pool)
	}
}

func stateIs(t *testing.T, g *callgate.Gate, code callgate.StateCode, until time.Time) {
	t.Helper()
	s := g.State()
	if s.Code != code || s.Health != callgate.HealthDegraded || !s.Until.Equal(until) {
		t.Errorf("State = %+v, want degraded %s until %v", s, code, until)
	}
}

func TestSecondaryLimitHoldsService(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, b, rt, u := pooled(t, func(c *callgate.Config) {
			c.Budget = func() []callgate.Pool {
				return []callgate.Pool{{Name: "core", Remaining: 4000, Limit: 5000, Reset: time.Now().Add(50 * time.Minute)}, {Name: "graphql", Remaining: 5000, Limit: 5000}}
			}
		})
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{RetryAfter: 120 * time.Second, Status: http.StatusForbidden})))
		for _, c := range []callgate.Class{callgate.Person, callgate.Background, callgate.Held} {
			called, err := ran(t, b, c)
			if called {
				t.Errorf("class %d ran during a secondary limit", c)
			}
			refusedUntil(t, err, "upstream_held", start.Add(120*time.Second))
		}
		stateIs(t, g, callgate.StateSlowed, start.Add(120*time.Second))
		time.Sleep(120 * time.Second)
		runsOn(t, b, rt, u, "core")
		runsOn(t, b, rt, u, "graphql")
		if s := g.State(); s.Health != callgate.HealthOK {
			t.Errorf("State after the hold = %+v, want ok", s)
		}
	})
}

func TestSecondaryLimitWithResetHoldsService(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, b, _, _ := pooled(t)
		reset := time.Now().Add(20 * time.Minute)
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Reset: reset})))
		_, err := ran(t, b, callgate.Person)
		refusedUntil(t, err, "upstream_held", reset)
		stateIs(t, g, callgate.StateSlowed, reset)
	})
}

func TestPrimaryLimitHoldsOnlyItsPool(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, b, rt, u := pooled(t)
		reset := time.Now().Add(20 * time.Minute)
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Pool: "core", Reset: reset})))
		heldOn(t, b, rt, u, "core", reset)
		runsOn(t, b, rt, u, "graphql")
		if called, err := ran(t, b, callgate.Background); !called || err != nil {
			t.Errorf("a call naming no pool at admission: ran %v, err %v; want a pool hold to refuse only attempts", called, err)
		}
		stateIs(t, g, callgate.StateHeld, reset)
		time.Sleep(20 * time.Minute)
		runsOn(t, b, rt, u, "core")
	})
}

func TestPrimaryHoldEndsAtAnswerReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reset := time.Now().Add(20 * time.Minute)
		_, b, rt, u := pooled(t, func(c *callgate.Config) {
			c.Budget = func() []callgate.Pool {
				return []callgate.Pool{{Name: "core", Remaining: 0, Limit: 5000, Reset: reset.Add(10 * time.Minute)}}
			}
		})
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Pool: "core", Reset: reset})))
		heldOn(t, b, rt, u, "core", reset)
		time.Sleep(20 * time.Minute)
		runsOn(t, b, rt, u, "core")
	})
}

func TestPoolHoldWithRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, b, rt, u := pooled(t)
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Pool: "core", RetryAfter: 90 * time.Second, Reset: start.Add(time.Hour)})))
		heldOn(t, b, rt, u, "core", start.Add(90*time.Second))
	})
}

func TestDownloadQuotaHoldsOnlyDownload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, b, rt, u := pooled(t)
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{Pool: "download", RetryAfter: 6 * time.Hour})))
		heldOn(t, b, rt, u, "download", start.Add(6*time.Hour))
		runsOn(t, b, rt, u, "search")
		cleared, err := g.Probe(t.Context(), secret("key-a"), attempt(rt, "search", nil))
		if err != nil || cleared {
			t.Errorf("Probe during a download hold = %v, %v; want it run and pass", cleared, err)
		}
		for _, pool := range []string{"download", ""} {
			before := len(u.sends())
			cleared, err := g.Probe(t.Context(), secret("key-a"), attempt(rt, pool, nil))
			if cleared {
				t.Errorf("Probe with an attempt on pool %q cleared during a download hold", pool)
			}
			refusedUntil(t, err, "upstream_held", start.Add(6*time.Hour))
			if got := u.sends(); len(got) != before {
				t.Errorf("Probe's attempt on pool %q was sent: %v", pool, got[before:])
			}
		}
		stateIs(t, g, callgate.StateHeld, start.Add(6*time.Hour))
	})
}

// TestPoolHoldInsideOneCall: within one call, an attempt on a held pool is
// refused inside Wrap before it is sent, after an attempt on another pool
// was sent, and the other pool still sends.
func TestPoolHoldInsideOneCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, b, rt, u := pooled(t)
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{Pool: "download", RetryAfter: 6 * time.Hour})))
		before := len(u.sends())
		err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			if err := send(ctx, rt, http.MethodGet, "search", nil); err != nil {
				return err
			}
			return send(ctx, rt, http.MethodGet, "download", nil)
		})
		refusedUntil(t, err, "upstream_held", start.Add(6*time.Hour))
		if got := u.sends()[before:]; !slices.Equal(got, []string{"search"}) {
			t.Errorf("sent %v, want the search attempt alone", got)
		}
		runsOn(t, b, rt, u, "search")
		stateIs(t, g, callgate.StateHeld, start.Add(6*time.Hour))
	})
}

// TestHoldOutlivesSuccess: a success ends no hold, since the upstream named
// the hold's end; it only resets the curve the next hold starts from.
func TestHoldOutlivesSuccess(t *testing.T) {
	inBubble(t, "pool", func(t *testing.T) {
		_, b, rt, u := pooled(t)
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{Pool: "search", RetryAfter: time.Hour})))
		runsOn(t, b, rt, u, "download")
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		heldOn(t, b, rt, u, "search", start.Add(time.Hour))
		time.Sleep(time.Hour)
		runsOn(t, b, rt, u, "search")
	})
	inBubble(t, "service", func(t *testing.T) {
		b := newGate(t, newStore()).Bind(t.Context(), secret("key-a"))
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, func(context.Context) error {
			_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{RetryAfter: time.Hour})))
			return nil
		})
		_, err := ran(t, b, callgate.Person)
		refusedUntil(t, err, callgate.CodeHeld, start.Add(time.Hour))
	})
}

// TestPoolHoldWithoutPoolOf: with no PoolOf a pool answer still holds only
// its pool, and Wrap refuses every attempt while it runs, since none names
// a pool; a call that sends nothing runs.
func TestPoolHoldWithoutPoolOf(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		u := &upstream{}
		g := newGate(t, newStore())
		b, rt := g.Bind(t.Context(), secret("key-a")), g.Wrap(u)
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, returns(limited(callgate.Answer{Pool: "download", RetryAfter: 2 * time.Minute})))
		if called, err := ran(t, b, callgate.Person); !called || err != nil {
			t.Errorf("a call sending nothing under a pool hold: ran %v, err %v; want it run", called, err)
		}
		heldOn(t, b, rt, u, "", start.Add(2*time.Minute))
		stateIs(t, g, callgate.StateHeld, start.Add(2*time.Minute))
		time.Sleep(2 * time.Minute)
		if err := sendOn(t, b, rt, ""); err != nil {
			t.Errorf("an attempt after the pool hold ended: %v", err)
		}
	})
}

func TestNamedPoolWithoutEndHoldsService(t *testing.T) {
	for name, a := range map[string]callgate.Answer{
		"no_end":     {Pool: "core"},
		"past_reset": {Pool: "core", Reset: time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		inBubble(t, name, func(t *testing.T) {
			g, b, _, _ := pooled(t)
			start := time.Now()
			_ = b.Call(t.Context(), callgate.Background, returns(limited(a)))
			_, err := ran(t, b, callgate.Person)
			refusedUntil(t, err, "upstream_held", start.Add(time.Minute))
			stateIs(t, g, callgate.StateSlowed, start.Add(time.Minute))
		})
	}
}

func TestUnnamedAttemptRefusedWhilePoolHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, b, rt, u := pooled(t)
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Pool: "core", RetryAfter: time.Minute})))
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Pool: "search", RetryAfter: 3 * time.Minute})))
		heldOn(t, b, rt, u, "", start.Add(3*time.Minute))
		runsOn(t, b, rt, u, "graphql")
	})
}

func TestHoldCurveAndStatedEnd(t *testing.T) {
	inBubble(t, "curve", func(t *testing.T) {
		_, b, _, _ := pooled(t)
		var got []time.Duration
		for range 6 {
			_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{})))
			_, err := ran(t, b, callgate.Person)
			d := waitOf(t, err, "upstream_held")
			got = append(got, d)
			time.Sleep(d)
		}
		if want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute}; !slices.Equal(got, want) {
			t.Errorf("holds = %v, want %v", got, want)
		}
		_ = b.Call(t.Context(), callgate.Person, returns(nil))
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{})))
		_, err := ran(t, b, callgate.Person)
		if d := waitOf(t, err, "upstream_held"); d != time.Minute {
			t.Errorf("the hold after a success is %v, want the curve reset to 1m", d)
		}
	})
	inBubble(t, "retry_after_days", func(t *testing.T) {
		_, b, _, _ := pooled(t)
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{RetryAfter: 3 * 24 * time.Hour})))
		_, err := ran(t, b, callgate.Person)
		if d := waitOf(t, err, "upstream_held"); d != 3*24*time.Hour {
			t.Errorf("a three-day Retry-After holds %v, want 72h", d)
		}
	})
	inBubble(t, "reset_days", func(t *testing.T) {
		_, b, rt, u := pooled(t)
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Pool: "core", Reset: start.Add(3 * 24 * time.Hour)})))
		heldOn(t, b, rt, u, "core", start.Add(3*24*time.Hour))
		time.Sleep(3*24*time.Hour - time.Second)
		heldOn(t, b, rt, u, "core", start.Add(3*24*time.Hour))
		time.Sleep(time.Second)
		runsOn(t, b, rt, u, "core")
	})
	inBubble(t, "later_hold_kept", func(t *testing.T) {
		_, b, _, _ := pooled(t)
		start := time.Now()
		// The inner call was admitted before the outer's answer, so both
		// answers are learned: the later end stays.
		_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			_ = b.Call(ctx, callgate.Person, returns(limited(callgate.Answer{RetryAfter: time.Hour})))
			return limited(callgate.Answer{RetryAfter: time.Minute})
		})
		_, err := ran(t, b, callgate.Person)
		refusedUntil(t, err, "upstream_held", start.Add(time.Hour))
	})
}

func TestLimitedWithoutEndHoldsOneMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newStore()
		g := newGate(t, st, func(c *callgate.Config) { c.PoolOf = poolOf })
		b := g.Bind(t.Context(), secret("key-a"))
		var got []time.Duration
		for range 3 {
			// The message-only 403 at remaining 4000 with a reset 50 minutes
			// ahead: its classifier hands no Pool and no Reset.
			_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Status: http.StatusForbidden})))
			_, err := ran(t, b, callgate.Person)
			d := waitOf(t, err, "upstream_held")
			got = append(got, d)
			time.Sleep(d)
		}
		if got[0] != time.Minute {
			t.Errorf("the first hold is %v, want 1m", got[0])
		}
		if _, found := st.record(t); found {
			t.Error("three secondary limits disabled the credential")
		}
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		if d := waitOf(t, b.Call(t.Context(), callgate.Person, returns(nil)), "upstream_credential_wait"); d != 5*time.Minute {
			t.Errorf("the first refusal after three limits waits %v, want 5m", d)
		}
	})
}

// TestGitHubRowsAsAnswers drives the package doc's GitHub table with the
// Answer values a GitHub classifier hands the gate.
func TestGitHubRowsAsAnswers(t *testing.T) {
	type check struct {
		code  errcode.Code
		pool  string
		until time.Duration // from the answer; 0 with code "" is sent
	}
	cases := []struct {
		name   string
		answer error
		state  callgate.StateCode
		checks []check
	}{
		{
			name:   "secondary_retry_after",
			answer: limited(callgate.Answer{RetryAfter: 2 * time.Minute, Status: http.StatusForbidden}),
			state:  callgate.StateSlowed,
			checks: []check{{"upstream_held", "core", 2 * time.Minute}, {"upstream_held", "graphql", 2 * time.Minute}},
		},
		{
			name:   "secondary_remaining_zero",
			answer: limited(callgate.Answer{Reset: synctestEpoch().Add(20 * time.Minute), Status: http.StatusForbidden}),
			state:  callgate.StateSlowed,
			checks: []check{{"upstream_held", "core", 20 * time.Minute}, {"upstream_held", "search", 20 * time.Minute}},
		},
		{
			name:   "secondary_budget_left",
			answer: limited(callgate.Answer{Status: http.StatusForbidden}),
			state:  callgate.StateSlowed,
			checks: []check{{"upstream_held", "core", time.Minute}, {"upstream_held", "graphql", time.Minute}},
		},
		{
			name:   "primary",
			answer: limited(callgate.Answer{Pool: "core", Reset: synctestEpoch().Add(30 * time.Minute), Status: http.StatusForbidden}),
			state:  callgate.StateHeld,
			checks: []check{{"upstream_held", "core", 30 * time.Minute}, {"", "graphql", 0}},
		},
		{
			name:   "other_429",
			answer: limited(callgate.Answer{Status: http.StatusTooManyRequests}),
			state:  callgate.StateSlowed,
			checks: []check{{"upstream_held", "core", time.Minute}},
		},
		{
			name:   "token_refused",
			answer: attributedRefused(),
			state:  callgate.StateCredentialDisabled,
			checks: []check{{"upstream_credential_disabled", "core", 0}},
		},
		{
			name:   "request_refused",
			answer: okErr(http.StatusForbidden),
			checks: []check{{"", "core", 0}, {"", "graphql", 0}},
		},
	}
	for _, tc := range cases {
		inBubble(t, tc.name, func(t *testing.T) {
			g, b, rt, u := pooled(t)
			start := time.Now()
			if err := b.Call(t.Context(), callgate.Background, returns(tc.answer)); err == nil {
				t.Fatal("the answer's error came back nil")
			}
			if s := g.State(); s.Code != tc.state {
				t.Errorf("State = %+v, want code %q", s, tc.state)
			}
			for _, c := range tc.checks {
				before := len(u.sends())
				err := sendOn(t, b, rt, c.pool)
				switch {
				case c.code == "":
					if err != nil {
						t.Errorf("pool %s: %v; want it sent", c.pool, err)
					}
				case c.until == 0:
					refusal(t, err, c.code)
				default:
					refusedUntil(t, err, c.code, start.Add(c.until))
				}
				if sent := len(u.sends()) > before; sent != (c.code == "") {
					t.Errorf("pool %s: sent %v, want %v", c.pool, sent, c.code == "")
				}
			}
		})
	}
	inBubble(t, "request_refused_teaches_nothing", func(t *testing.T) {
		st := newStore()
		b := newGate(t, st).Bind(t.Context(), secret("key-a"))
		for range 5 {
			_ = b.Call(t.Context(), callgate.Person, returns(okErr(http.StatusForbidden)))
		}
		if _, found := st.record(t); found {
			t.Error("bare 403s disabled the credential")
		}
		_ = b.Call(t.Context(), callgate.Person, returns(refused()))
		if d := waitOf(t, b.Call(t.Context(), callgate.Person, returns(nil)), "upstream_credential_wait"); d != 5*time.Minute {
			t.Errorf("the refusal after bare 403s waits %v, want 5m", d)
		}
	})
}

// synctestEpoch is a synctest bubble's start time, the instant the cases'
// answers are built against.
func synctestEpoch() time.Time { return time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC) }

func TestRefusedAttemptClosesBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, b, rt, u := pooled(t)
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Pool: "core", RetryAfter: time.Minute})))
		body := &closeBody{}
		err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test/", body)
			if err != nil {
				return err
			}
			req.Header.Set("X-Pool", "core")
			resp, err := rt.RoundTrip(req)
			if err == nil {
				_ = resp.Body.Close()
			}
			return err
		})
		refusal(t, err, "upstream_held")
		if !body.closed || len(u.sends()) != 0 {
			t.Errorf("a refused attempt: body closed %v, sent %v; want closed and not sent", body.closed, u.sends())
		}
	})
}

type closeBody struct{ closed bool }

func (*closeBody) Read([]byte) (int, error) { return 0, io.EOF }
func (c *closeBody) Close() error           { c.closed = true; return nil }

// TestWholeHoldNamedOverPoolHold: a service hold and a pool hold ending at
// one instant read as the whole service slowed, since the service's hold
// refuses every call.
func TestWholeHoldNamedOverPoolHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, b, _, _ := pooled(t)
		start := time.Now()
		answer := make(chan struct{})
		var wg sync.WaitGroup
		for _, a := range []callgate.Answer{{Pool: "search", RetryAfter: time.Hour}, {RetryAfter: time.Hour}} {
			wg.Go(func() {
				_ = b.Call(t.Context(), callgate.Person, func(context.Context) error { <-answer; return limited(a) })
			})
		}
		synctest.Wait()
		close(answer)
		wg.Wait()
		stateIs(t, g, callgate.StateSlowed, start.Add(time.Hour))
		if s := g.State(); s.Reason != "rate limited" {
			t.Errorf("State reason = %q, want the service's own %q", s.Reason, "rate limited")
		}
	})
}

// TestHeldReadAfterAnsweredRead: a Call that reads a free pool and is then
// refused on a held one learns nothing from the refusal, so five such calls
// leave Background running.
func TestHeldReadAfterAnsweredRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, b, rt, _ := pooled(t)
		_ = b.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{Pool: "core", Reset: time.Now().Add(20 * time.Minute)})))
		two := func(ctx context.Context) error {
			if err := send(ctx, rt, http.MethodGet, "graphql", nil); err != nil {
				return err
			}
			return send(ctx, rt, http.MethodGet, "core", nil)
		}
		for range 5 {
			refusal(t, b.Call(t.Context(), callgate.Person, two), "upstream_held")
		}
		if s := g.State(); s.Code == callgate.StateUnreachable {
			t.Errorf("State = %+v after five answered reads, want no cooldown", s)
		}
		if called, err := ran(t, b, callgate.Background); !called {
			t.Errorf("Background after five Calls refused upstream_held on their second read: err %v; want it run", err)
		}
	})
}

// TestLimitJoinedWithDeadline: a decoded limit joined with fn's own deadline
// holds, through Call and Probe, and the caller still gets both errors.
func TestLimitJoinedWithDeadline(t *testing.T) {
	joined := func() error {
		return errors.Join(limited(callgate.Answer{RetryAfter: time.Hour}), context.DeadlineExceeded)
	}
	for name, run := range map[string]func(*testing.T, *callgate.Gate, *callgate.Binding) error{
		"call": func(t *testing.T, _ *callgate.Gate, b *callgate.Binding) error {
			return b.Call(t.Context(), callgate.Person, returns(joined()))
		},
		"probe": func(t *testing.T, g *callgate.Gate, _ *callgate.Binding) error {
			_, err := g.Probe(t.Context(), secret("key-a"), returns(joined()))
			return err
		},
	} {
		inBubble(t, name, func(t *testing.T) {
			g := newGate(t, newStore())
			b := g.Bind(t.Context(), secret("key-a"))
			start := time.Now()
			err := run(t, g, b)
			if _, limit := errors.AsType[*upErr](err); !limit || !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("the joined call answered %v, want the limit and the deadline", err)
			}
			_, err = ran(t, b, callgate.Person)
			refusedUntil(t, err, callgate.CodeHeld, start.Add(time.Hour))
		})
	}
}

// TestClassifyPanicClosesBody: a Classify that panics on an attempt's status
// still leaves the response body closed.
func TestClassifyPanicClosesBody(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		unchecked := func(err error) callgate.Answer {
			return err.(*upErr).a //nolint:errorlint,forcetypeassert // the unchecked assertion under test
		}
		g := newGate(t, newStore(), func(c *callgate.Config) { c.Classify = unchecked })
		body := &closeBody{}
		up := &scripted{answer: func(r *http.Request) *http.Response { return reply(r, http.StatusNotFound, nil, body) }}
		client := &http.Client{Transport: g.Wrap(up)}
		func() {
			defer func() {
				if recover() == nil {
					t.Error("the classifier's panic did not reach the caller")
				}
			}()
			_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/missing") })
		}()
		if !body.closed {
			t.Error("the response body was left open after the classifier panicked")
		}
	})
}
