package callgate

import (
	"context"
	"net/http"
	"time"
)

// Wrap returns the per-attempt round tripper over next. An attempt on a held
// pool, or naming no pool while any pool is held, is refused upstream_held;
// a Background attempt on a pool at its TimeCap.PoolCap is refused
// upstream_paced; a write the WriteCap counts is committed to its store and
// drawn from the context's Reservation before it is sent (see Reserve),
// counted under the WriteCap that Reservation was taken from. A refused
// attempt is sent nowhere. Every attempt sent adds its response time, from
// the request to its body's end, to the time cap's window.
func (g *Gate) Wrap(next http.RoundTripper) http.RoundTripper {
	return &gateTransport{g: g, next: next}
}

type gateTransport struct {
	g    *Gate
	next http.RoundTripper
}

func (t *gateTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	g := t.g
	cfg := g.config()
	pool := ""
	if cfg.PoolOf != nil {
		pool = cfg.PoolOf(r)
	}
	seen, _ := r.Context().Value(sentKey).(*attempts)
	if seen != nil && seen.g != g {
		seen = nil
	}
	if seen != nil {
		seen.arrive()
	}
	err := g.admitAttempt(r, pool)
	wc := cfg.WriteCap
	res, _ := r.Context().Value(reservationKey).(*Reservation)
	if res != nil && res.g == g {
		wc = res.wc
	}
	write := mutates(wc, r)
	if err == nil && wc != nil && write {
		err = g.turnOver(r, res, wc, cfg.Service)
	}
	if err != nil {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, err
	}
	start := time.Now()
	resp, err := t.next.RoundTrip(r)
	if seen != nil {
		seen.answered(write, resp, err)
	}
	if err != nil {
		g.count(pool, start)
		return nil, err
	}
	resp.Body = &countedBody{ReadCloser: resp.Body, done: func() { g.count(pool, start) }}
	return resp, nil
}

// admitAttempt is the rules per attempt that read the service's state.
func (g *Gate) admitAttempt(r *http.Request, pool string) error {
	g.mu.Lock()
	defer g.unlock()
	now := time.Now()
	if until, held := g.heldFor(pool, now); held {
		return g.refuse(CodeHeld, until)
	}
	if classOf(r.Context()) == Background {
		if until, capped := g.poolPaced(now, pool); capped {
			return g.refuse(CodePaced, until)
		}
	}
	return nil
}

// config is the gate's Config now.
func (g *Gate) config() Config {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cfg
}

// WithPriority marks a Background call to be served in Person order: a
// person's Refresh, which still meets the time cap and a cooldown.
func WithPriority(ctx context.Context) context.Context {
	return context.WithValue(ctx, priorityKey, true)
}
