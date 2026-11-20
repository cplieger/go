package callgate

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// errNotBuilt answers what the write cap, the outcome, the open check and
// the cache do until they are built.
var errNotBuilt = errors.New("callgate: not built")

// Reservation is write-cap units taken by Reserve.
type Reservation struct {
	g *Gate
}

// Wrap returns the per-attempt round tripper over next. An attempt on a held
// pool, or naming no pool while any pool is held, is refused upstream_held;
// a Background attempt on a pool at its TimeCap.PoolCap is refused
// upstream_paced. A refused attempt is sent nowhere. Every attempt sent adds
// its response time, from the request to its body's end, to the time cap's
// window.
func (g *Gate) Wrap(next http.RoundTripper) http.RoundTripper {
	return &gateTransport{g: g, next: next}
}

type gateTransport struct {
	g    *Gate
	next http.RoundTripper
}

func (t *gateTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	g := t.g
	pool := ""
	if poolOf := g.config().PoolOf; poolOf != nil {
		pool = poolOf(r)
	}
	if err := g.admitAttempt(r, pool); err != nil {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, err
	}
	start := time.Now()
	resp, err := t.next.RoundTrip(r)
	if err != nil {
		g.count(pool, start)
		return nil, err
	}
	resp.Body = &countedBody{ReadCloser: resp.Body, done: func() { g.count(pool, start) }}
	return resp, nil
}

// admitAttempt is the rules per attempt.
func (g *Gate) admitAttempt(r *http.Request, pool string) error {
	g.mu.Lock()
	defer g.unlock()
	now := time.Now()
	if until, held := g.heldFor(pool, now); held {
		return g.refuse("upstream_held", until)
	}
	if classOf(r.Context()) == Background {
		if until, capped := g.poolPaced(now, pool); capped {
			return g.refuse("upstream_paced", until)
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

// Reserve checks the write cap for n writes and takes them in one step.
func (g *Gate) Reserve(ctx context.Context, n int) (*Reservation, error) {
	return nil, errNotBuilt
}

// Release drops the units r still holds.
func (r *Reservation) Release() {}

// WithPriority marks a Background call to be served in Person order: a
// person's Refresh, which still meets the time cap and a cooldown.
func WithPriority(ctx context.Context) context.Context {
	return context.WithValue(ctx, priorityKey, true)
}

// WithReservation carries r for the call's writes to turn over.
func WithReservation(ctx context.Context, r *Reservation) context.Context {
	return ctx
}
