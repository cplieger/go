package callgate_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient/v2"
)

// pathPool names an attempt's pool by its path, "/core" drawing on "core".
func pathPool(r *http.Request) string { return strings.TrimPrefix(r.URL.Path, "/") }

// blockedStore is a writeStore whose AddWrite signals entered, then waits
// for release.
type blockedStore struct {
	*writeStore
	entered, release chan struct{}
	once             sync.Once
}

func (b *blockedStore) AddWrite(ctx context.Context, at time.Time) error {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return b.writeStore.AddWrite(ctx, at)
}

// poolHeld fails t unless g's State reads pool held until until.
func poolHeld(t *testing.T, g *callgate.Gate, pool string, until time.Time) {
	t.Helper()
	pools := g.State().Pools
	i := slices.IndexFunc(pools, func(p callgate.PoolState) bool { return p.Name == pool })
	if i < 0 {
		t.Fatalf("State().Pools = %+v, want a %s row", pools, pool)
	}
	if p := pools[i]; p.Code != callgate.StateHeld || !p.Until.Equal(until) {
		t.Errorf("pool %s reads %s until %v, want %s until %v", pool, p.Code, p.Until, callgate.StateHeld, until)
	}
}

// TestHoldCheckedAtGrant: an attempt that passed the hold check before
// another call's 429 was read, while its write commits or while that 429's
// classifier runs, is refused at its grant and never sent. A write refused
// there stays counted in the write cap's window until the window passes.
func TestHoldCheckedAtGrant(t *testing.T) {
	up := func() *scripted {
		return &scripted{answer: func(r *http.Request) *http.Response {
			if r.Method == http.MethodGet && r.URL.Path == "/read" {
				return reply(r, http.StatusTooManyRequests, retryAfter60(), nil)
			}
			return reply(r, http.StatusOK, nil, nil)
		}}
	}
	inBubble(t, "write_commit", func(t *testing.T) {
		bs := &blockedStore{writeStore: &writeStore{}, entered: make(chan struct{}), release: make(chan struct{})}
		u := up()
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.Classify = limitedOf
			c.WriteCap = &callgate.WriteCap{Store: bs, Windows: []callgate.WriteWindow{{Limit: 10, Window: time.Hour}}}
		})
		b := g.Bind(t.Context(), secret("key-a"))
		rt := g.Wrap(u)
		start := time.Now()
		got := make(chan error, 1)
		go func() {
			got <- b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
				return send(ctx, rt, http.MethodPost, "", nil)
			})
		}()
		<-bs.entered
		_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			return fetch(ctx, &http.Client{Transport: rt}, "/read")
		})
		close(bs.release)
		refusedUntil(t, <-got, callgate.CodeHeld, start.Add(time.Minute))
		if sent := u.sends(); !slices.Equal(sent, []string{"/read"}) {
			t.Errorf("upstream received %v, want only /read: the write committed during the hold was sent", sent)
		}
		if n := len(bs.writes()); n != 1 {
			t.Errorf("the store holds %d writes after the refused grant, want 1: the committed unit stays counted", n)
		}
		time.Sleep(time.Hour + time.Second)
		if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			return send(ctx, rt, http.MethodPost, "", nil)
		}); err != nil {
			t.Fatalf("a write once the window passed = %v, want it sent", err)
		}
		if n := len(bs.writes()); n != 1 {
			t.Errorf("the store holds %d writes once the window passed, want 1: the refused unit outlived its window", n)
		}
	})
	inBubble(t, "classification_running", func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		u := up()
		g := newGate(t, newStore(), func(c *callgate.Config) {
			c.Classify = func(err error) callgate.Answer {
				if se, ok := errors.AsType[*httpclient.StatusError](err); ok && se.Code == http.StatusTooManyRequests {
					once.Do(func() { close(entered); <-release })
				}
				return limitedOf(err)
			}
		})
		b := g.Bind(t.Context(), secret("key-a"))
		client := &http.Client{Transport: g.Wrap(u)}
		start := time.Now()
		go func() {
			_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/read") })
		}()
		<-entered
		got := make(chan error, 1)
		go func() {
			got <- b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/other") })
		}()
		synctest.Wait()
		notSent(t, u, "/other")
		close(release)
		refusedUntil(t, <-got, callgate.CodeHeld, start.Add(time.Minute))
		notSent(t, u, "/other")
	})
}

// TestHeadersHoldWithRetryAfter: a hook that reports its attempt's headers
// holds for their Retry-After, kept when the caller leaves before Done.
func TestHeadersHoldWithRetryAfter(t *testing.T) {
	stated := func(err error) callgate.Answer {
		if se, ok := errors.AsType[*httpclient.StatusError](err); ok && se.Code == http.StatusServiceUnavailable && se.RetryAfter() > 0 {
			return callgate.Answer{Kind: callgate.Limited, Status: se.Code, RetryAfter: se.RetryAfter()}
		}
		return classify(err)
	}
	ra := func(s string) http.Header { return http.Header{"Retry-After": []string{s}} }
	// cancelled runs a call whose attempt on at reports status and hdr at
	// Headers, then its caller leaves before Done.
	cancelled := func(t *testing.T, g *callgate.Gate, at callgate.Attempt, status int, hdr http.Header) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		err := g.Bind(t.Context(), secret("key-a")).Call(ctx, callgate.Person, func(ctx context.Context) error {
			adm := admitted(t, ctx, g, at)
			adm.Headers(status, hdr)
			cancel()
			adm.Done(true, status)
			return ctx.Err()
		})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Call = %v, want context.Canceled", err)
		}
	}
	inBubble(t, "503_retry_after", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed, func(c *callgate.Config) { c.Classify = stated })
		start := time.Now()
		cancelled(t, g, read, http.StatusServiceUnavailable, ra("300"))
		if re := refusedAdmit(t, t.Context(), g, read, "upstream_held"); !re.Until.Equal(start.Add(5 * time.Minute)) {
			t.Errorf("Until = %v, want the 503's five minutes, %v", re.Until, start.Add(5*time.Minute))
		}
		time.Sleep(5 * time.Minute)
		admitted(t, t.Context(), g, read).Done(true, http.StatusOK)
	})
	inBubble(t, "pooled_429_retry_after", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		core := callgate.Attempt{Pool: "core", Known: true}
		start := time.Now()
		cancelled(t, g, core, http.StatusTooManyRequests, ra("120"))
		if re := refusedAdmit(t, t.Context(), g, core, "upstream_held"); !re.Until.Equal(start.Add(2 * time.Minute)) {
			t.Errorf("Until = %v, want the 429's two minutes, %v", re.Until, start.Add(2*time.Minute))
		}
		admitted(t, t.Context(), g, callgate.Attempt{Pool: "search", Known: true}).Done(true, http.StatusOK)
	})
	inBubble(t, "done_after_headers_reads_nothing", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		adm := admitted(t, t.Context(), g, read)
		adm.Headers(http.StatusOK, http.Header{})
		adm.Done(true, http.StatusTooManyRequests)
		admitted(t, t.Context(), g, read).Done(true, http.StatusOK)
	})
}

// TestCallClassifiesWithItsConfig: a Reconfigure between two attempts of
// one call leaves the call's attempts read by the classifier and pool
// mapping it was admitted under, through Wrap, Probe and Admit.
func TestCallClassifiesWithItsConfig(t *testing.T) {
	robots := func(err error) callgate.Answer {
		if se, ok := errors.AsType[*httpclient.StatusError](err); ok && se.Code == http.StatusServiceUnavailable {
			return callgate.Answer{Kind: callgate.Limited, Status: se.Code, RetryAfter: time.Hour, Pool: "robots"}
		}
		return classify(err)
	}
	first := func(c *callgate.Config) {
		c.Classify = robots
		c.PoolOf = func(r *http.Request) string {
			if r.URL.Path == "/robots.txt" {
				return "robots"
			}
			return "api"
		}
	}
	second := func(c *callgate.Config) {
		c.Classify = classify
		c.PoolOf = func(*http.Request) string { return "robots" }
	}
	up := func() *scripted {
		return &scripted{answer: func(r *http.Request) *http.Response {
			if r.URL.Path == "/robots.txt" {
				return reply(r, http.StatusServiceUnavailable, nil, nil)
			}
			return reply(r, http.StatusOK, nil, nil)
		}}
	}
	inBubble(t, "wrap", func(t *testing.T) {
		st, u := newStore(), up()
		g := newGate(t, st, first)
		client := &http.Client{Transport: g.Wrap(u)}
		start := time.Now()
		err := g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			if err := fetch(ctx, client, "/api"); err != nil {
				return err
			}
			if err := g.Reconfigure(config(st, second)); err != nil {
				return err
			}
			_ = fetch(ctx, client, "/robots.txt")
			return fetch(ctx, client, "/api")
		})
		if err != nil {
			t.Errorf("Call = %v, want the second /api sent on its own pool", err)
		}
		if sent := u.sends(); !slices.Equal(sent, []string{"/api", "/robots.txt", "/api"}) {
			t.Errorf("upstream received %v", sent)
		}
		poolHeld(t, g, "robots", start.Add(time.Hour))
	})
	inBubble(t, "probe", func(t *testing.T) {
		st, u := newStore(), up()
		g := newGate(t, st, first)
		client := &http.Client{Transport: g.Wrap(u)}
		start := time.Now()
		_, _ = g.Probe(t.Context(), secret("key-a"), func(ctx context.Context) error {
			if err := g.Reconfigure(config(st, second)); err != nil {
				return err
			}
			_ = fetch(ctx, client, "/robots.txt")
			return nil
		})
		poolHeld(t, g, "robots", start.Add(time.Hour))
	})
	inBubble(t, "admit", func(t *testing.T) {
		st := newStore()
		g := newGate(t, st, hookFed, first)
		start := time.Now()
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			if err := g.Reconfigure(config(st, hookFed, second)); err != nil {
				return err
			}
			admitted(t, ctx, g, callgate.Attempt{Pool: "robots", Known: true}).Done(true, http.StatusServiceUnavailable)
			return nil
		})
		poolHeld(t, g, "robots", start.Add(time.Hour))
	})
}

// TestOneRefusalHoldsOnce: a call's final answer about the attempt that
// held at its headers counts a Retry-After from that attempt's arrival,
// steps no curve again after the hold ended, ends a provisional hold at a
// nearer reset, and corroborates no group hold twice.
func TestOneRefusalHoldsOnce(t *testing.T) {
	slow := func(code int, hdr http.Header, took time.Duration) *scripted {
		return &scripted{answer: func(r *http.Request) *http.Response {
			if r.URL.Path == "/core" {
				return reply(r, code, hdr, &sleepyReader{took: took})
			}
			return reply(r, http.StatusOK, nil, nil)
		}}
	}
	inBubble(t, "retry_after_from_arrival", func(t *testing.T) {
		g := newGate(t, newStore(), func(c *callgate.Config) { c.PoolOf = pathPool })
		b := g.Bind(t.Context(), secret("key-a"))
		client := &http.Client{Transport: g.Wrap(slow(http.StatusTooManyRequests, retryAfter60(), 20*time.Second))}
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			_ = fetch(ctx, client, "/core")
			return limited(callgate.Answer{Pool: "core", RetryAfter: time.Minute})
		})
		poolHeld(t, g, "core", start.Add(time.Minute))
	})
	inBubble(t, "another_scope_holds_on_its_own", func(t *testing.T) {
		g := newGate(t, newStore(), func(c *callgate.Config) { c.PoolOf = pathPool })
		b := g.Bind(t.Context(), secret("key-a"))
		client := &http.Client{Transport: g.Wrap(slow(http.StatusTooManyRequests, retryAfter60(), 20*time.Second))}
		_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			_ = fetch(ctx, client, "/core")
			return limited(callgate.Answer{})
		})
		_, err := ran(t, b, callgate.Person)
		refusedUntil(t, err, callgate.CodeHeld, time.Now().Add(time.Minute))
	})
	inBubble(t, "probe_retry_after_from_arrival", func(t *testing.T) {
		g := newGate(t, newStore(), func(c *callgate.Config) { c.Classify = limitedOf })
		client := &http.Client{Transport: g.Wrap(slow(http.StatusTooManyRequests, retryAfter60(), 20*time.Second))}
		start := time.Now()
		_, _ = g.Probe(t.Context(), secret("key-a"), func(ctx context.Context) error { return fetch(ctx, client, "/core") })
		_, err := ran(t, g.Bind(t.Context(), secret("key-a")), callgate.Person)
		refusedUntil(t, err, callgate.CodeHeld, start.Add(time.Minute))
	})
	inBubble(t, "no_end_steps_once", func(t *testing.T) {
		noEnd := func(err error) callgate.Answer {
			if se, ok := errors.AsType[*httpclient.StatusError](err); ok && se.Code == http.StatusTooManyRequests {
				return callgate.Answer{Kind: callgate.Limited, Status: se.Code}
			}
			return classify(err)
		}
		g := newGate(t, newStore(), func(c *callgate.Config) { c.Classify = noEnd })
		b := g.Bind(t.Context(), secret("key-a"))
		client := &http.Client{Transport: g.Wrap(slow(http.StatusTooManyRequests, nil, 61*time.Second))}
		_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/core") })
		if called, err := ran(t, b, callgate.Person); !called || err != nil {
			t.Errorf("a call after the one-minute hold its call outlived: ran %v, err %v; want it run", called, err)
		}
	})
	inBubble(t, "provisional_ends_at_reset", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		core := callgate.Attempt{Pool: "core", Known: true}
		start := time.Now()
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			admitted(t, ctx, g, core).Done(true, http.StatusTooManyRequests)
			return limited(callgate.Answer{Pool: "core", Reset: start.Add(5 * time.Second)})
		})
		if re := refusedAdmit(t, t.Context(), g, core, "upstream_held"); !re.Until.Equal(start.Add(5 * time.Second)) {
			t.Errorf("Until = %v, want the decoded reset %v", re.Until, start.Add(5*time.Second))
		}
		time.Sleep(5 * time.Second)
		admitted(t, t.Context(), g, core).Done(true, http.StatusOK)
	})
	inBubble(t, "group_corroborates_once", func(t *testing.T) {
		var s callgate.Set
		st := newStore()
		a, _ := add(t, &s, st, "user:1", []func(*callgate.Config){func(c *callgate.Config) { c.Classify = limitedOf }}, callgate.InGroup("app:1"))
		_, bb := add(t, &s, st, "user:2", nil, callgate.InGroup("app:1"))
		_, bc := add(t, &s, st, "user:3", nil, callgate.InGroup("app:1"))
		client := &http.Client{Transport: a.Wrap(slow(http.StatusTooManyRequests, retryAfter60(), 50*time.Second))}
		_ = a.Bind(t.Context(), secret("key-user:1")).Call(t.Context(), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/core") })
		time.Sleep(20 * time.Second)
		_ = bb.Call(t.Context(), callgate.Background, returns(limited(callgate.Answer{RetryAfter: 10 * time.Second})))
		if called, err := ran(t, bc, callgate.Person); !called || err != nil {
			t.Errorf("a member after a second limit 70s from the first: ran %v, err %v; want no group hold", called, err)
		}
	})
}
