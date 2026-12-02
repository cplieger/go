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
// attempt is sent nowhere. Inside Act, an attempt whose method is not safe
// and which carries no MarkWrite is refused unmarked_write. Every attempt
// sent adds its response time, from the request to its body's end, to the
// time cap's window.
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
	write, marked := r.Context().Value(writeKey).(bool)
	if seen != nil {
		seen.arrive()
	}
	var err error
	if seen != nil && seen.act && !marked && !safe(r.Method) {
		err = g.unmarked(r)
	} else {
		err = g.admitSend(r, &cfg, pool)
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
		seen.answered(write, pool, resp, err)
	}
	if err != nil {
		g.count(pool, start)
		return nil, err
	}
	resp.Body = &countedBody{ReadCloser: resp.Body, done: func() { g.count(pool, start) }}
	return resp, nil
}

// admitSend is the rules per attempt after the write mark: the service's
// state, then the write cap of the context's reservation or of cfg.
func (g *Gate) admitSend(r *http.Request, cfg *Config, pool string) error {
	if err := g.admitAttempt(r, pool); err != nil {
		return err
	}
	wc := cfg.WriteCap
	res, _ := r.Context().Value(reservationKey).(*Reservation)
	if res != nil && res.g == g {
		wc = res.wc
	}
	if wc != nil && mutates(wc, r) {
		return g.turnOver(r, res, wc, cfg.Service)
	}
	return nil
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

// unmarked logs and refuses an attempt inside Act that may write and carries
// no mark.
func (g *Gate) unmarked(r *http.Request) error {
	g.mu.Lock()
	svc, name, logger := g.cfg.Service, g.name, g.logger
	g.mu.Unlock()
	logger.ErrorContext(r.Context(), "callgate: an attempt inside Act was refused before it was sent: its method is not safe and it carries no MarkWrite", "gate", name, "method", r.Method)
	return &RefusedError{Code: CodeUnmarkedWrite, Service: svc, Err: ErrUnmarkedWrite}
}

// safe reports a method RFC 9110 section 9.2.1 defines as safe, "" being
// GET.
func safe(method string) bool {
	switch method {
	case "", http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}

// config is the gate's Config now.
func (g *Gate) config() Config {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cfg
}

// MarkWrite marks the attempts sent on ctx as a write or not, for Act to
// decide its outcome by. Inside Act an attempt whose method RFC 9110 section
// 9.2.1 does not define as safe must carry a mark: a GraphQL query or a token
// mint sent as a POST is marked false. The mark decides nothing for the
// write cap, which counts by WriteCap.Mutates.
func MarkWrite(ctx context.Context, write bool) context.Context {
	return context.WithValue(ctx, writeKey, write)
}

// WithPriority marks a Background call to be served in Person order: a
// person's Refresh, which still meets the time cap and a cooldown.
func WithPriority(ctx context.Context) context.Context {
	return context.WithValue(ctx, priorityKey, true)
}
