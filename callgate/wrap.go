package callgate

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Wrap returns the per-attempt round tripper over next. It refuses an
// attempt with a *RefusedError and sends it nowhere: on a left gate or a
// released binding, a write net/http follows with another method, one
// outside Config.Destinations, inside Act one of unknown write fact, one on
// a held pool or past the time cap, and a write the WriteCap refuses; the
// rules and their order are in docs/write-cap.md. Every attempt sent adds
// its response time to the time cap's window. next and the client over it
// must not retry: the gate's hold is the retry policy. A gate with no
// Destinations sends nothing through Wrap.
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
	if seen != nil && seen.b.g != g {
		seen = nil
	}
	write, known := cfg.writeOf(r)
	if seen != nil {
		seen.arrive(r)
	}
	if err := g.refuseAttempt(r, &cfg, seen, pool, write, known); err != nil {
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
	if resp.Request == nil {
		// refuseAttempt reads the request a redirect follows from here.
		resp.Request = r
	}
	resp.Body = &countedBody{ReadCloser: resp.Body, done: func() { g.count(pool, start) }}
	return resp, nil
}

// refuseAttempt is Wrap's rules in their order, seen being the call r runs
// under on this gate, nil for none.
func (g *Gate) refuseAttempt(r *http.Request, cfg *Config, seen *attempts, pool string, write, known bool) error {
	if err := g.leftRefusal(cfg.Service, seen != nil && seen.b.released.Load()); err != nil {
		return err
	}
	switch {
	case r.Response != nil && r.Response.Request != nil && r.Method != r.Response.Request.Method && cfg.mayWrite(r.Response.Request):
		// net/http sets r.Response only on a redirect it follows, and sends a
		// GET after a 301, 302 or 303 answers any method but GET or HEAD,
		// which shows nothing of whether the write ran. Before the destination
		// rule, so destination_refused always means nothing ran.
		return &RefusedError{Code: CodeWriteRedirect, Service: cfg.Service, Err: ErrWriteRedirect}
	case !inside(destsOf(cfg, seen), r.URL):
		// On a redirect net/http drops only its own credential headers, and
		// only off the first host's domain: a key in the client's own header
		// goes along.
		return &RefusedError{Code: CodeDestinationRefused, Service: cfg.Service, Err: ErrDestinationRefused}
	case seen != nil && seen.act && !known:
		return g.writeUnclassified(r)
	}
	return g.admitSend(r, cfg, pool, write, known)
}

// admitSend is the rules per attempt after the write fact: the service's
// state, then the write cap.
func (g *Gate) admitSend(r *http.Request, cfg *Config, pool string, write, known bool) error {
	if err := g.admitAttempt(r, pool); err != nil {
		return err
	}
	if wc := cfg.WriteCap; wc != nil && mutates(wc, r, write, known) {
		return g.commit(r, wc, cfg.Service)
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

// destsOf is the Destinations an attempt is judged by: its call's, from the
// Config the call was admitted under, else cfg's.
func destsOf(cfg *Config, seen *attempts) []destination {
	if seen != nil {
		return seen.dests
	}
	return cfg.dests
}

// writeUnclassified logs and refuses an attempt inside Act whose write fact is
// unknown.
func (g *Gate) writeUnclassified(r *http.Request) error {
	g.mu.Lock()
	svc, name, logger := g.cfg.Service, g.name, g.logger
	g.mu.Unlock()
	logger.ErrorContext(r.Context(), "callgate: an attempt inside Act was refused before it was sent: its method is not safe and Config.WriteOf does not know whether it writes", "gate", name, "method", r.Method)
	return &RefusedError{Code: CodeWriteUnclassified, Service: svc, Err: ErrWriteUnclassified}
}

// origin is u's scheme, host and port, lower-cased, the port the scheme's
// default when u names none.
func origin(u *url.URL) string {
	scheme, port := strings.ToLower(u.Scheme), u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	return scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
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

// writeOf is r's write fact: a safe method is a read whatever WriteOf
// would answer, and any other method is unknown under a nil WriteOf.
func (c *Config) writeOf(r *http.Request) (write, known bool) {
	switch {
	case safe(r.Method):
		return false, true
	case c.WriteOf == nil:
		return false, false
	}
	return c.WriteOf(r)
}

// mayWrite reports r a write or an attempt of unknown write fact.
func (c *Config) mayWrite(r *http.Request) bool {
	write, known := c.writeOf(r)
	return write || !known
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
