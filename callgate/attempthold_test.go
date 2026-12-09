package callgate_test

import (
	"context"
	"errors"
	"io"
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

// scripted is a transport answering each request by answer, recording
// every path it was sent.
type scripted struct {
	answer func(r *http.Request) *http.Response
	sent   []string
	mu     sync.Mutex
}

func (s *scripted) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.sent = append(s.sent, r.URL.Path)
	s.mu.Unlock()
	return s.answer(r), nil
}

func (s *scripted) sends() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

// reply is a response to r with code, hdr and body, nil for none.
func reply(r *http.Request, code int, hdr http.Header, body io.ReadCloser) *http.Response {
	if hdr == nil {
		hdr = http.Header{}
	}
	if body == nil {
		body = io.NopCloser(strings.NewReader("x"))
	}
	return &http.Response{StatusCode: code, Header: hdr, Body: body, Request: r}
}

func retryAfter60() http.Header { return http.Header{"Retry-After": []string{"60"}} }

// limitedOf reads a 429 *httpclient.StatusError as a whole-service limit
// with its Retry-After, and any other error as classify does.
func limitedOf(err error) callgate.Answer {
	if se, ok := errors.AsType[*httpclient.StatusError](err); ok && se.Code == http.StatusTooManyRequests {
		return callgate.Answer{Kind: callgate.Limited, Status: se.Code, RetryAfter: se.RetryAfter()}
	}
	return classify(err)
}

// fetch GETs path through c and returns its status error once the body
// has drained, as an app's client reports a non-2xx.
func fetch(ctx context.Context, c *http.Client, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://upstream.test"+path, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	serr := httpclient.CheckStatus(resp)
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return err
	}
	return serr
}

// limitGate is a gate reading 429s by limitedOf, a binding on it and a
// client through its Wrap over up.
func limitGate(t *testing.T, up http.RoundTripper) (*callgate.Gate, *callgate.Binding, *http.Client) {
	t.Helper()
	g := newGate(t, newStore(), func(c *callgate.Config) { c.Classify = limitedOf })
	return g, g.Bind(t.Context(), secret("key-a")), &http.Client{Transport: g.Wrap(up)}
}

func notSent(t *testing.T, up *scripted, path string) {
	t.Helper()
	if slices.Contains(up.sends(), path) {
		t.Errorf("upstream received %s during the hold: %v", path, up.sends())
	}
}

// TestHoldCheckedAtEverySend: a call admitted before another call's 429 is
// refused at its next send, whether a retry, a redirect hop or an Admit.
func TestHoldCheckedAtEverySend(t *testing.T) {
	setup := func(t *testing.T, redirect <-chan struct{}) (*callgate.Gate, *callgate.Binding, *http.Client, *scripted) {
		up := &scripted{answer: func(r *http.Request) *http.Response {
			switch r.URL.Path {
			case "/limited":
				return reply(r, http.StatusTooManyRequests, retryAfter60(), nil)
			case "/redirect":
				<-redirect
				return reply(r, http.StatusFound, http.Header{"Location": []string{"/hop"}}, nil)
			}
			return reply(r, http.StatusOK, nil, nil)
		}}
		g, b, client := limitGate(t, up)
		return g, b, client, up
	}
	limit := func(t *testing.T, b *callgate.Binding, client *http.Client) {
		t.Helper()
		if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/limited") }); err == nil {
			t.Fatal("the 429 call returned nil")
		}
	}
	inBubble(t, "retry", func(t *testing.T) {
		_, b, client, up := setup(t, nil)
		sent, limitSet, retried := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			_ = b.Call(t.Context(), callgate.Background, func(ctx context.Context) error {
				_ = fetch(ctx, client, "/first")
				close(sent)
				<-limitSet
				err := fetch(ctx, client, "/retry")
				retried <- err
				return err
			})
		}()
		<-sent
		limit(t, b, client)
		close(limitSet)
		refusal(t, <-retried, callgate.CodeHeld)
		notSent(t, up, "/retry")
	})
	inBubble(t, "redirect_hop", func(t *testing.T) {
		limitSet := make(chan struct{})
		_, b, client, up := setup(t, limitSet)
		hop := make(chan error, 1)
		go func() {
			hop <- b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/redirect") })
		}()
		synctest.Wait()
		limit(t, b, client)
		close(limitSet)
		refusal(t, <-hop, callgate.CodeHeld)
		notSent(t, up, "/hop")
	})
	inBubble(t, "admit", func(t *testing.T) {
		g, b, client, _ := setup(t, nil)
		sent, limitSet, second := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			_ = b.Call(t.Context(), callgate.Background, func(ctx context.Context) error {
				admitted(t, ctx, g, read).Done(true, http.StatusOK)
				close(sent)
				<-limitSet
				_, err := g.Admit(ctx, read)
				second <- err
				return err
			})
		}()
		<-sent
		limit(t, b, client)
		close(limitSet)
		refusal(t, <-second, callgate.CodeHeld)
	})
}

// TestLimitHoldsAtHeaders: a 429 holds the service once its headers
// arrive, before its call returns, for other calls and its own.
func TestLimitHoldsAtHeaders(t *testing.T) {
	inBubble(t, "other_call_while_body_drains", func(t *testing.T) {
		release := make(chan struct{})
		up := &scripted{answer: func(r *http.Request) *http.Response {
			if r.URL.Path == "/limited" {
				pr, pw := io.Pipe()
				go func() { <-release; _, _ = pw.Write([]byte("slow down")); _ = pw.Close() }()
				return reply(r, http.StatusTooManyRequests, retryAfter60(), pr)
			}
			return reply(r, http.StatusOK, nil, nil)
		}}
		_, b, client := limitGate(t, up)
		headers, done := make(chan struct{}), make(chan error, 1)
		go func() {
			done <- b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://upstream.test/limited", http.NoBody)
				resp, err := client.Do(req)
				if err != nil {
					return err
				}
				close(headers)
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				return httpclient.CheckStatus(resp)
			})
		}()
		<-headers
		err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/other") })
		close(release)
		<-done
		refusal(t, err, callgate.CodeHeld)
		notSent(t, up, "/other")
	})
	inBubble(t, "classify_limited_while_body_drains", func(t *testing.T) {
		release := make(chan struct{})
		up := &scripted{answer: func(r *http.Request) *http.Response {
			if r.URL.Path == "/unavailable" {
				pr, pw := io.Pipe()
				go func() { <-release; _ = pw.Close() }()
				return reply(r, http.StatusServiceUnavailable, nil, pr)
			}
			return reply(r, http.StatusOK, nil, nil)
		}}
		unavailable := func(err error) callgate.Answer {
			if se, ok := errors.AsType[*httpclient.StatusError](err); ok && se.Code == http.StatusServiceUnavailable {
				return callgate.Answer{Kind: callgate.Limited, Status: se.Code, RetryAfter: time.Minute}
			}
			return classify(err)
		}
		g := newGate(t, newStore(), func(c *callgate.Config) { c.Classify = unavailable })
		b, client := g.Bind(t.Context(), secret("key-a")), &http.Client{Transport: g.Wrap(up)}
		start := time.Now()
		go func() {
			_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/unavailable") })
		}()
		synctest.Wait()
		err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/other") })
		close(release)
		refusedUntil(t, err, callgate.CodeHeld, start.Add(time.Minute))
		notSent(t, up, "/other")
	})
	inBubble(t, "same_call_after_its_429", func(t *testing.T) {
		up := &scripted{answer: func(r *http.Request) *http.Response {
			if r.URL.Path == "/robots.txt" {
				return reply(r, http.StatusTooManyRequests, retryAfter60(), nil)
			}
			return reply(r, http.StatusOK, nil, nil)
		}}
		_, b, client := limitGate(t, up)
		_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			robots := fetch(ctx, client, "/robots.txt")
			if err := fetch(ctx, client, "/content"); err != nil {
				return err
			}
			return robots
		})
		notSent(t, up, "/content")
	})
	inBubble(t, "admitted_done", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		b := g.Bind(t.Context(), secret("key-a"))
		start := time.Now()
		_ = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			admitted(t, ctx, g, read).Done(true, http.StatusTooManyRequests)
			_, err := g.Admit(ctx, read)
			refusedUntil(t, err, callgate.CodeHeld, start.Add(time.Minute))
			return err
		})
		_, err := g.Admit(t.Context(), read)
		refusedUntil(t, err, callgate.CodeHeld, start.Add(time.Minute))
	})
	inBubble(t, "admitted_done_outside_a_call", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		start := time.Now()
		admitted(t, t.Context(), g, read).Done(true, http.StatusTooManyRequests)
		_, err := g.Admit(t.Context(), read)
		refusedUntil(t, err, callgate.CodeHeld, start.Add(time.Minute))
	})
	inBubble(t, "admitted_done_holds_its_pool_alone", func(t *testing.T) {
		g := newGate(t, newStore(), hookFed)
		core, search := callgate.Attempt{Known: true, Pool: "core"}, callgate.Attempt{Known: true, Pool: "search"}
		start := time.Now()
		admitted(t, t.Context(), g, core).Done(true, http.StatusTooManyRequests)
		_, err := g.Admit(t.Context(), core)
		refusedUntil(t, err, callgate.CodeHeld, start.Add(time.Minute))
		admitted(t, t.Context(), g, search).Done(true, http.StatusOK)
		if called, err := ran(t, g.Bind(t.Context(), secret("key-a")), callgate.Person); !called || err != nil {
			t.Errorf("a call during core's hold: ran %v, err %v, want it run", called, err)
		}
	})
}

// ctxBody blocks each Read until ctx ends, then answers ctx's error.
type ctxBody struct{ ctx context.Context }

func (c *ctxBody) Read([]byte) (int, error) { <-c.ctx.Done(); return 0, c.ctx.Err() }
func (*ctxBody) Close() error               { return nil }

// TestLimitSurvivesCancel: 429 headers arrive, then the caller leaves or a
// deadline passes while the body drains, or fn returns a limit after its
// caller left; the next call is still held.
func TestLimitSurvivesCancel(t *testing.T) {
	cancelAt := func(t *testing.T, headers <-chan struct{}) context.Context {
		ctx, cancel := context.WithCancel(t.Context())
		go func() { <-headers; cancel() }()
		return ctx
	}
	type run = func(t *testing.T, g *callgate.Gate, b *callgate.Binding, client *http.Client, headers <-chan struct{}) error
	cases := map[string]struct {
		want error
		run  run
	}{
		"caller_cancels": {context.Canceled, func(t *testing.T, _ *callgate.Gate, b *callgate.Binding, client *http.Client, headers <-chan struct{}) error {
			return b.Call(cancelAt(t, headers), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/limited") })
		}},
		"caller_deadline": {context.DeadlineExceeded, func(t *testing.T, _ *callgate.Gate, b *callgate.Binding, client *http.Client, _ <-chan struct{}) error {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			return b.Call(ctx, callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/limited") })
		}},
		"fn_deadline": {context.DeadlineExceeded, func(t *testing.T, _ *callgate.Gate, b *callgate.Binding, client *http.Client, _ <-chan struct{}) error {
			return b.Call(t.Context(), callgate.Person, func(ctx context.Context) error {
				ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				return fetch(ctx, client, "/limited")
			})
		}},
		"probe_caller_cancels": {context.Canceled, func(t *testing.T, g *callgate.Gate, _ *callgate.Binding, client *http.Client, headers <-chan struct{}) error {
			_, err := g.Probe(cancelAt(t, headers), secret("key-a"), func(ctx context.Context) error { return fetch(ctx, client, "/limited") })
			return err
		}},
		"fn_limit_after_cancel": {context.Canceled, func(t *testing.T, _ *callgate.Gate, b *callgate.Binding, _ *http.Client, _ <-chan struct{}) error {
			ctx, cancel := context.WithCancel(t.Context())
			return b.Call(ctx, callgate.Person, func(context.Context) error {
				cancel()
				return limited(callgate.Answer{RetryAfter: time.Minute})
			})
		}},
		"probe_fn_limit_after_cancel": {context.Canceled, func(t *testing.T, g *callgate.Gate, _ *callgate.Binding, _ *http.Client, _ <-chan struct{}) error {
			ctx, cancel := context.WithCancel(t.Context())
			_, err := g.Probe(ctx, secret("key-a"), func(context.Context) error {
				cancel()
				return limited(callgate.Answer{RetryAfter: time.Minute})
			})
			return err
		}},
	}
	for name, tc := range cases {
		inBubble(t, name, func(t *testing.T) {
			headers := make(chan struct{})
			var once sync.Once
			up := &scripted{answer: func(r *http.Request) *http.Response {
				if r.URL.Path == "/limited" {
					once.Do(func() { close(headers) })
					return reply(r, http.StatusTooManyRequests, retryAfter60(), &ctxBody{ctx: r.Context()})
				}
				return reply(r, http.StatusOK, nil, nil)
			}}
			g, b, client := limitGate(t, up)
			start := time.Now()
			if err := tc.run(t, g, b, client, headers); !errors.Is(err, tc.want) {
				t.Errorf("the 429 call answered %v, want %v", err, tc.want)
			}
			err := b.Call(t.Context(), callgate.Background, func(ctx context.Context) error { return fetch(ctx, client, "/next") })
			refusedUntil(t, err, callgate.CodeHeld, start.Add(time.Minute))
			notSent(t, up, "/next")
		})
	}
}

// TestHoldOutlivesRebuiltClient: a pool hold lives on the gate, so after a
// Reconfigure a fresh client, a new binding and Probe all meet it.
func TestHoldOutlivesRebuiltClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		robots := func(r *http.Request) string {
			switch r.URL.Path {
			case "/robots.txt":
				return "robots:" + r.URL.Host
			case "/api":
				return "api"
			}
			return ""
		}
		held := func(err error) callgate.Answer {
			if se, ok := errors.AsType[*httpclient.StatusError](err); ok && se.Code == http.StatusServiceUnavailable {
				return callgate.Answer{Kind: callgate.Limited, Status: se.Code, RetryAfter: time.Hour, Pool: "robots:upstream.test"}
			}
			return classify(err)
		}
		mod := func(c *callgate.Config) { c.Classify = held; c.PoolOf = robots }
		st := newStore()
		g := newGate(t, st, mod)
		until := time.Now().Add(time.Hour)
		old := &scripted{answer: func(r *http.Request) *http.Response { return reply(r, http.StatusServiceUnavailable, nil, nil) }}
		_ = g.Bind(t.Context(), secret("key-a")).Call(t.Context(), callgate.Person, func(ctx context.Context) error {
			return fetch(ctx, &http.Client{Transport: g.Wrap(old)}, "/robots.txt")
		})

		if err := g.Reconfigure(config(st, mod, func(c *callgate.Config) { c.Spacing = 10 * time.Second })); err != nil {
			t.Fatal(err)
		}
		fresh := &scripted{answer: func(r *http.Request) *http.Response { return reply(r, http.StatusOK, nil, nil) }}
		client := &http.Client{Transport: g.Wrap(fresh)}
		b := g.Bind(t.Context(), secret("key-b"))
		_, err := g.Probe(t.Context(), secret("key-b"), func(ctx context.Context) error { return fetch(ctx, client, "/robots.txt") })
		refusedUntil(t, err, callgate.CodeHeld, until)
		err = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/robots.txt") })
		refusedUntil(t, err, callgate.CodeHeld, until)
		err = b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/content") })
		refusedUntil(t, err, callgate.CodeHeld, until)
		if err := b.Call(t.Context(), callgate.Person, func(ctx context.Context) error { return fetch(ctx, client, "/api") }); err != nil {
			t.Errorf("a call on another pool during the robots hold: %v, want it sent", err)
		}
		if got := fresh.sends(); !slices.Equal(got, []string{"/api"}) {
			t.Errorf("the fresh client sent %v during the hold, want only /api", got)
		}
		i := slices.IndexFunc(g.State().Pools, func(p callgate.PoolState) bool { return p.Name == "robots:upstream.test" })
		if i < 0 {
			t.Fatalf("State().Pools = %+v, want a robots:upstream.test row", g.State().Pools)
		}
		if p := g.State().Pools[i]; p.Code != callgate.StateHeld || !p.Until.Equal(until) {
			t.Errorf("the robots pool reads %s until %v, want %s until %v", p.Code, p.Until, callgate.StateHeld, until)
		}
	})
}
