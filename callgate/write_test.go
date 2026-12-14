package callgate_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient/v2"
)

// githubWrites is forge-scout's write cap: 400 an hour and 60 a minute.
func githubWrites(ws *writeStore) func(*callgate.Config) {
	return func(c *callgate.Config) {
		c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 400, Window: time.Hour}, {Limit: 60, Window: time.Minute}}}
	}
}

// capped is the binding and the wrapped transport of a gate over ws with
// windows, and its upstream.
func capped(t *testing.T, ws *writeStore, windows ...callgate.WriteWindow) (*callgate.Binding, http.RoundTripper, *upstream) {
	t.Helper()
	u := &upstream{}
	g := newGate(t, newStore(), func(c *callgate.Config) {
		c.WriteCap = &callgate.WriteCap{Store: ws, Windows: windows}
	})
	return g.Bind(t.Context(), secret("key-a")), g.Wrap(u), u
}

// write sends one POST through rt, which the cap counts by its method.
func write(t *testing.T, b *callgate.Binding, rt http.RoundTripper) error {
	t.Helper()
	return b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
		return send(ctx, rt, http.MethodPost, "", nil)
	})
}

func TestWriteCapCommitsBeforeSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{}
		var counted []int
		probe := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			counted = append(counted, len(ws.writes()))
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		})
		g := newGate(t, newStore(), githubWrites(ws))
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(probe)
		for range 3 {
			if err := write(t, b, rt); err != nil {
				t.Fatalf("a write under the cap: %v", err)
			}
		}
		if want := []int{1, 2, 3}; len(counted) != 3 || counted[0] != want[0] || counted[1] != want[1] || counted[2] != want[2] {
			t.Errorf("writes counted when each request was sent = %v, want %v", counted, want)
		}
	})
}

func TestWriteCapFailingCommitSendsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{addErr: errBusy}
		b, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 1, Window: time.Hour})
		err := write(t, b, rt)
		refusal(t, err, "store_unavailable")
		if !errors.Is(err, errBusy) {
			t.Errorf("err = %v, want it to wrap the store's error", err)
		}
		if got := u.sends(); len(got) != 0 {
			t.Errorf("a write whose commit failed was sent %d times", len(got))
		}
		ws.fail(nil, nil, nil)
		if err := write(t, b, rt); err != nil {
			t.Errorf("the window's one write after a failed commit: %v; want it sent", err)
		}
		if len(u.sends()) != 1 || len(ws.writes()) != 1 {
			t.Errorf("sent %d, counted %d; want 1 and 1", len(u.sends()), len(ws.writes()))
		}
	})
}

func TestWriteCapCountsEachWrite(t *testing.T) {
	inBubble(t, "write_sent_and_counted", func(t *testing.T) {
		ws := &writeStore{}
		b, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 400, Window: time.Hour})
		if err := write(t, b, rt); err != nil {
			t.Errorf("a write under the cap: %v; want it sent", err)
		}
		if len(u.sends()) != 1 || len(ws.writes()) != 1 {
			t.Errorf("a write under the cap: sent %d, counted %d; want 1 and 1", len(u.sends()), len(ws.writes()))
		}
	})
	inBubble(t, "read_uncounted", func(t *testing.T) {
		ws := &writeStore{}
		b, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 400, Window: time.Hour})
		for _, m := range []string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace} {
			if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return send(ctx, rt, m, "", nil) }); err != nil {
				t.Errorf("a %s under the cap: %v; want it sent", m, err)
			}
		}
		if len(u.sends()) != 4 || len(ws.writes()) != 0 {
			t.Errorf("sent %d reads, counted %d; want 4 and 0", len(u.sends()), len(ws.writes()))
		}
	})
	inBubble(t, "mutates_decides", func(t *testing.T) {
		ws := &writeStore{}
		u := &upstream{}
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: []callgate.WriteWindow{{Limit: 400, Window: time.Hour}}, Mutates: func(r *http.Request) bool { return r.Header.Get("X-Pool") == "write" }}
		})
		rt := g.Wrap(u)
		b := g.Bind(t.Context(), secret("key-a"))
		if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return send(ctx, rt, http.MethodPost, "read", nil) }); err != nil {
			t.Errorf("a POST Mutates does not mark: %v; want it sent uncounted", err)
		}
		if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return send(ctx, rt, http.MethodGet, "write", nil) }); err != nil {
			t.Errorf("a GET Mutates marks: %v; want it sent and counted", err)
		}
		if len(u.sends()) != 2 || len(ws.writes()) != 1 {
			t.Errorf("sent %d, counted %d; want 2 and the GET Mutates marks", len(u.sends()), len(ws.writes()))
		}
	})
}

// TestWriteCapRefusesAtTheWrite: a batch learns the cap is full from the
// refusal at the write that meets it; the writes before it were sent.
func TestWriteCapRefusesAtTheWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{}
		b, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		start := time.Now()
		err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			for range 3 {
				if err := send(ctx, rt, http.MethodPost, "", nil); err != nil {
					return err
				}
			}
			return nil
		})
		refusedUntil(t, err, "write_cap_reached", start.Add(time.Hour))
		if len(u.sends()) != 2 || len(ws.writes()) != 2 {
			t.Errorf("a batch of 3 under a limit of 2: sent %d, counted %d; want 2 and 2", len(u.sends()), len(ws.writes()))
		}
	})
}

func TestWriteCapNeverOverCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{}
		g := newGate(t, newStore(), githubWrites(ws))
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(&upstream{})
		var ok, capped atomic.Int32
		var wg sync.WaitGroup
		for range 64 {
			wg.Go(func() {
				err := write(t, b, rt)
				switch re, isRefusal := errors.AsType[*callgate.RefusedError](err); {
				case err == nil:
					ok.Add(1)
				case isRefusal && re.Code == "write_cap_reached":
					capped.Add(1)
				default:
					t.Errorf("a write answered %v", err)
				}
			})
		}
		wg.Wait()
		if ok.Load() != 60 || capped.Load() != 4 {
			t.Errorf("64 writes at once: %d sent, %d refused; want 60 and 4 (the minute window)", ok.Load(), capped.Load())
		}
		if n := len(ws.writes()); n != 60 {
			t.Errorf("counted %d writes, want 60", n)
		}
	})
}

func TestWriteCapMinuteWindow(t *testing.T) {
	inBubble(t, "fits_hour_not_minute", func(t *testing.T) {
		ws := &writeStore{}
		g := newGate(t, newStore(), githubWrites(ws))
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(&upstream{})
		start := time.Now()
		for i := range 60 {
			if i > 0 {
				time.Sleep(time.Second)
			}
			if err := write(t, b, rt); err != nil {
				t.Fatalf("write %d: %v", i+1, err)
			}
		}
		refusedUntil(t, write(t, b, rt), "write_cap_reached", start.Add(time.Minute))
	})
	inBubble(t, "fits_neither", func(t *testing.T) {
		ws := &writeStore{}
		b, rt, _ := capped(t, ws, callgate.WriteWindow{Limit: 3, Window: time.Hour}, callgate.WriteWindow{Limit: 2, Window: time.Minute})
		start := time.Now()
		for _, at := range []time.Duration{0, 59*time.Minute + 10*time.Second, 59*time.Minute + 20*time.Second} {
			time.Sleep(time.Until(start.Add(at)))
			if err := write(t, b, rt); err != nil {
				t.Fatalf("write at %v: %v", at, err)
			}
		}
		time.Sleep(10 * time.Second)
		// The hour window fits again at 1h, when the first write leaves it,
		// and the minute window at 1h0m10s: the later of the two.
		refusedUntil(t, write(t, b, rt), "write_cap_reached", start.Add(time.Hour+10*time.Second))
	})
}

func TestWriteCapSurvivesReopen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{}
		b, rt, _ := capped(t, ws, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		for range 2 {
			if err := write(t, b, rt); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(30 * time.Minute)
		again, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		refusal(t, write(t, again, rt), "write_cap_reached")
		if len(u.sends()) != 0 {
			t.Error("a gate over the same store inside the hour forgot the count")
		}
	})
}

func TestPruneKeepsLongestWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ws := &writeStore{}
		b, rt, _ := capped(t, ws, callgate.WriteWindow{Limit: 400, Window: time.Hour}, callgate.WriteWindow{Limit: 60, Window: time.Minute})
		start := time.Now()
		for _, at := range []time.Duration{0, 30 * time.Minute, 90 * time.Minute} {
			time.Sleep(time.Until(start.Add(at)))
			if err := write(t, b, rt); err != nil {
				t.Fatal(err)
			}
		}
		got := ws.writes()
		if len(got) != 2 || !got[0].Equal(start.Add(30*time.Minute)) || !got[1].Equal(start.Add(90*time.Minute)) {
			t.Errorf("writes kept = %v, want those at 30m and 90m (inside the hour)", got)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWriteCapUntilWhenSeveralMustLeave(t *testing.T) {
	inBubble(t, "second_oldest", func(t *testing.T) {
		start := time.Now()
		ws := &writeStore{at: []time.Time{start, start.Add(10 * time.Minute), start.Add(20 * time.Minute)}}
		b, rt, _ := capped(t, ws, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		time.Sleep(30 * time.Minute)
		// A store over the Limit, such as one the gate shares, fits one
		// more write once the writes at 0 and 10m have left the hour.
		refusedUntil(t, write(t, b, rt), "write_cap_reached", start.Add(time.Hour+10*time.Minute))
	})
	inBubble(t, "same_instant", func(t *testing.T) {
		start := time.Now()
		ws := &writeStore{at: []time.Time{start, start, start.Add(10 * time.Minute)}}
		b, rt, _ := capped(t, ws, callgate.WriteWindow{Limit: 2, Window: time.Hour})
		time.Sleep(20 * time.Minute)
		refusedUntil(t, write(t, b, rt), "write_cap_reached", start.Add(time.Hour))
	})
}

func TestWriteCapStoreErrors(t *testing.T) {
	inBubble(t, "store_unreadable", func(t *testing.T) {
		ws := &writeStore{}
		b, rt, u := capped(t, ws, callgate.WriteWindow{Limit: 1, Window: time.Hour})
		ws.fail(nil, errBusy, nil)
		err := write(t, b, rt)
		refusal(t, err, "store_unavailable")
		if !errors.Is(err, errBusy) {
			t.Errorf("err = %v, want it to wrap the store's error", err)
		}
		if len(u.sends()) != 0 || len(ws.writes()) != 0 {
			t.Errorf("a write over an unreadable store: sent %d, counted %d; want neither", len(u.sends()), len(ws.writes()))
		}
		ws.fail(nil, nil, nil)
		if err := write(t, b, rt); err != nil {
			t.Errorf("after the store recovered: %v; want the write sent", err)
		}
	})
	inBubble(t, "store_error_holding_a_sentinel", func(t *testing.T) {
		ws := &writeStore{}
		b, rt, _ := capped(t, ws, callgate.WriteWindow{Limit: 1, Window: time.Hour})
		ws.fail(nil, fmt.Errorf("%w: %w", errBusy, callgate.ErrPaced), nil)
		err := write(t, b, rt)
		refusal(t, err, "store_unavailable")
		if !errors.Is(err, callgate.ErrStoreUnavailable) || !errors.Is(err, errBusy) || errors.Is(err, callgate.ErrPaced) {
			t.Errorf("err = %v, want it to match ErrStoreUnavailable and the store's error, never the ErrPaced inside it", err)
		}
	})
}

// sentThenRefused is a gate whose keyed write is answered by first once and
// whose retry the write cap refuses, its one write spent, with the action's
// fn.
func sentThenRefused(t *testing.T, first roundTripFunc) (*callgate.Binding, func(context.Context) error) {
	t.Helper()
	g := newGate(t, newStore(), writesBy, func(c *callgate.Config) {
		c.WriteCap = &callgate.WriteCap{Store: &writeStore{}, Windows: []callgate.WriteWindow{{Limit: 1, Window: time.Hour}}}
	})
	retry := httpclient.NewRetryRoundTripper(g.Wrap(first), httpclient.TransportConfig{MaxAttempts: 3, BaseDelay: time.Second})
	fn := func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://upstream.test/", http.NoBody)
		if err != nil {
			return err
		}
		req.Header.Set("X-Write", "write")
		req.Header.Set("Idempotency-Key", "k1")
		resp, err := retry.RoundTrip(req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}
	return g.Bind(t.Context(), secret("key-a")), fn
}

// cut is an attempt the connection reset before any answer.
func cut(*http.Request) (*http.Response, error) {
	return nil, &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
}

// status is an attempt answered code.
func status(code int) roundTripFunc {
	return func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}
}

// TestRefusedRetryAfterSentWrite: a write sent once and then refused on its
// retry may have run. The gate learns the sent attempt from its own answer,
// or as Transient when it got none, never from its own refusal.
func TestRefusedRetryAfterSentWrite(t *testing.T) {
	for _, tc := range []struct {
		name   string
		first  roundTripFunc
		cooled bool
	}{
		{"cut", cut, true},
		{"answered_503", status(http.StatusServiceUnavailable), true},
	} {
		inBubble(t, tc.name+"/act_is_unknown", func(t *testing.T) {
			b, fn := sentThenRefused(t, tc.first)
			res := b.Act(t.Context(), callgate.Person, fn)
			if res.Outcome != callgate.OutcomeUnknown {
				t.Errorf("Act = %+v, want OutcomeUnknown for a write sent before its retry was refused", res)
			}
			refusal(t, res.Err, "write_cap_reached")
		})
		inBubble(t, tc.name+"/call_learns", func(t *testing.T) {
			b, fn := sentThenRefused(t, tc.first)
			for range 4 {
				_ = b.Call(t.Context(), callgate.Person, returns(transient(httpclient.CauseReset)))
			}
			_ = b.Call(t.Context(), callgate.Person, fn)
			if called, err := ran(t, b, callgate.Background); called == tc.cooled {
				t.Errorf("Background after four transients and a sent write refused on retry: ran %v, err %v; want cooled %v", called, err, tc.cooled)
			}
		})
	}
}

// TestRefusedRetryAfterRateLimit: a 429 on one pool, learned when the gate
// refuses its retry, holds that pool alone for its own Retry-After, counted
// from the 429's arrival, and the refusal never holds it again.
func TestRefusedRetryAfterRateLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.PoolOf = poolOf
			c.TimeCap = &callgate.TimeCap{Window: time.Hour, PoolCap: map[string]time.Duration{"download": time.Second}}
		})
		b := g.Bind(t.Context(), secret("key-a"))
		rt := httpclient.NewRetryRoundTripper(g.Wrap(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if poolOf(r) != "download" {
				return status(http.StatusOK)(r)
			}
			time.Sleep(time.Second)
			resp, err := status(http.StatusTooManyRequests)(r)
			resp.Header.Set("Retry-After", "30")
			return resp, err
		})), httpclient.TransportConfig{MaxAttempts: 3, BaseDelay: time.Second})
		want := time.Now().Add(31 * time.Second)
		got := make(chan error, 1)
		go func() { got <- b.Call(t.Context(), callgate.Background, attempt(rt, "download", nil)) }()
		time.Sleep(2 * time.Second)
		if err := b.Call(t.Context(), callgate.Person, attempt(rt, "search", nil)); err != nil {
			t.Errorf("a search during the download pool's Retry-After: %v; want it sent", err)
		}
		refusedUntil(t, b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			return send(ctx, g.Wrap(&upstream{}), http.MethodGet, "download", nil)
		}), "upstream_held", want)
		refusal(t, <-got, "upstream_paced")
		if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			return send(ctx, g.Wrap(&upstream{}), http.MethodGet, "download", nil)
		}); err != nil {
			t.Errorf("a download after the 429's Retry-After: %v; want it sent", err)
		}
	})
}

// TestWriteCapCountsByWriteOf: with no Mutates the cap counts an attempt by
// the same write fact Act reads, so the two never disagree; a set Mutates
// stays the cap's own counter.
func TestWriteCapCountsByWriteOf(t *testing.T) {
	window := []callgate.WriteWindow{{Limit: 10, Window: time.Hour}}
	readThenWrite := func(rt http.RoundTripper) func(context.Context) error {
		return func(ctx context.Context) error {
			if err := sendAs(ctx, rt, http.MethodPost, "graphql", "read", nil); err != nil {
				return err
			}
			return sendAs(ctx, rt, http.MethodPost, "", "write", nil)
		}
	}
	for _, by := range []string{"act", "call"} {
		inBubble(t, by+"_read_post_uncounted", func(t *testing.T) {
			ws := &writeStore{}
			g := newGate(t, newStore(), writesBy, func(c *callgate.Config) {
				c.WriteCap = &callgate.WriteCap{Store: ws, Windows: window}
			})
			b := g.Bind(t.Context(), secret("key-a"))
			u := &upstream{}
			rt := g.Wrap(u)
			var err error
			if by == "act" {
				err = b.Act(t.Context(), callgate.Person, readThenWrite(rt)).Err
			} else {
				err = b.Call(t.Context(), callgate.Person, readThenWrite(rt))
			}
			if err != nil || len(u.sends()) != 2 || len(ws.writes()) != 1 {
				t.Errorf("err %v, sent %d, counted %d; want both sent and the one write counted", err, len(u.sends()), len(ws.writes()))
			}
		})
	}
	inBubble(t, "safe_method_uncounted", func(t *testing.T) {
		ws := &writeStore{}
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.WriteOf = func(*http.Request) (bool, bool) { return true, true }
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: window}
		})
		u := &upstream{}
		err := g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, attempt(g.Wrap(u), "", nil))
		if err != nil || len(ws.writes()) != 0 {
			t.Errorf("err %v, counted %d; want a GET sent and never counted", err, len(ws.writes()))
		}
	})
	inBubble(t, "unknown_counts_by_method", func(t *testing.T) {
		ws := &writeStore{}
		g := newGate(t, newStore(), writesBy, func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: window}
		})
		err := g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			return send(ctx, g.Wrap(&upstream{}), http.MethodPost, "", nil)
		})
		if err != nil || len(ws.writes()) != 1 {
			t.Errorf("err %v, counted %d; want a POST WriteOf does not know sent and counted by its method", err, len(ws.writes()))
		}
	})
	inBubble(t, "mutates_set_counts", func(t *testing.T) {
		ws := &writeStore{}
		g := newGate(t, newStore(), writesBy, func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ws, Windows: window, Mutates: func(*http.Request) bool { return false }}
		})
		u := &upstream{}
		rt := g.Wrap(u)
		res := g.Bind(t.Context(), secret("key-a")).Act(t.Context(), callgate.Person, func(ctx context.Context) error {
			return sendAs(ctx, rt, http.MethodPost, "", "write", nil)
		})
		if res.Outcome != callgate.OutcomeOK || len(u.sends()) != 1 || len(ws.writes()) != 0 {
			t.Errorf("Act = %+v, sent %d, counted %d; want the write sent and Mutates counting none", res, len(u.sends()), len(ws.writes()))
		}
	})
}

// secondStore counts writes the way a store keeping Unix seconds does: a
// write in since's second is counted whatever its nanoseconds. It fails a
// call past max, so a search that keeps asking ends the test.
type secondStore struct {
	*writeStore
	calls, max int
}

func (s *secondStore) CountSince(_ context.Context, since time.Time) (int, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.calls > s.max {
		return 0, time.Time{}, errors.New("CountSince called again on its own answer")
	}
	n, oldest := 0, time.Time{}
	for _, at := range s.at {
		if at.Unix() < since.Unix() {
			continue
		}
		if n == 0 || at.Before(oldest) {
			oldest = at
		}
		n++
	}
	return n, oldest, nil
}

func TestWriteCapCoarseStoreRefuses(t *testing.T) {
	inBubble(t, "one_window", func(t *testing.T) {
		ss := &secondStore{writeStore: &writeStore{at: []time.Time{time.Now()}}, max: 2}
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ss, Windows: []callgate.WriteWindow{{Limit: 1, Window: time.Hour}}}
		})
		if re := refusal(t, write(t, g.Bind(t.Context(), secret("key-a")), g.Wrap(&upstream{})), "write_cap_reached"); !re.Until.IsZero() {
			t.Errorf("Until = %v, want zero: a store that still counts the oldest write gives no known moment", re.Until)
		}
		if ss.calls != 2 {
			t.Errorf("CountSince called %d times, want 2: the window, then once past its oldest write", ss.calls)
		}
	})
	inBubble(t, "one_window_unknown", func(t *testing.T) {
		// The write a nanosecond before a whole second leaves the hour at a
		// known moment; the minute window's write stays counted past itself.
		now := time.Now()
		ss := &secondStore{writeStore: &writeStore{at: []time.Time{now.Add(-30*time.Minute - 1), now}}, max: 4}
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ss, Windows: []callgate.WriteWindow{{Limit: 2, Window: time.Hour}, {Limit: 1, Window: time.Minute}}}
		})
		if re := refusal(t, write(t, g.Bind(t.Context(), secret("key-a")), g.Wrap(&upstream{})), "write_cap_reached"); !re.Until.IsZero() {
			t.Errorf("Until = %v, want zero: one refusing window has no known moment", re.Until)
		}
	})
}

// sharedStore is a store another gate writes to between this gate's two
// counts: its second CountSince first takes a sibling's write made now.
type sharedStore struct {
	*writeStore
	calls int
}

func (s *sharedStore) CountSince(ctx context.Context, since time.Time) (int, time.Time, error) {
	s.calls++
	if s.calls == 2 {
		if err := s.AddWrite(ctx, time.Now()); err != nil {
			return 0, time.Time{}, err
		}
	}
	return s.writeStore.CountSince(ctx, since)
}

func TestWriteCapSharedStoreUntil(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		ss := &sharedStore{writeStore: &writeStore{at: []time.Time{now.Add(-50 * time.Minute), now.Add(-40 * time.Minute)}}}
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.WriteCap = &callgate.WriteCap{Store: ss, Windows: []callgate.WriteWindow{{Limit: 2, Window: time.Hour}}}
		})
		// The write at now-50m leaves at now+10m, but the sibling's write
		// keeps the count level; the one at now-40m leaves at now+20m.
		refusedUntil(t, write(t, g.Bind(t.Context(), secret("key-a")), g.Wrap(&upstream{})), "write_cap_reached", now.Add(20*time.Minute))
	})
}
