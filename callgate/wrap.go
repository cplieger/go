package callgate

import (
	"cmp"
	"context"
	"net"
	"net/http"
	"net/url"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/urlform"
)

// Wrap returns the per-attempt round tripper over next: Admit for an
// *http.Request, its pool from Config.PoolOf, its write fact from
// Config.WriteOf and its write-cap count from WriteCap.Mutates, after
// refusing a write's method-changing redirect and an attempt outside
// Config.Destinations (docs/write-cap.md). A sent attempt's time counts at its
// body's end or its transport error. An [http.Transport] as next is watched, so
// [httpclient.Unsent] can judge an attempt's error, and an attempt ended with a cause
// of the context's own fails with ctx.Err(). next and its client must not retry, the
// gate's hold being the retry policy: [http.Transport] resends on a failed
// reused HTTP/1 connection and retries HTTP/2 streams (docs/actions.md).
func (g *Gate) Wrap(next http.RoundTripper) http.RoundTripper {
	return &gateTransport{g: g, next: httpclient.WitnessSend(next)}
}

type gateTransport struct {
	g    *Gate
	next http.RoundTripper
}

func (t *gateTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	g := t.g
	cfg := g.config()
	seen := g.attemptsOf(r.Context())
	// net/http sets r.Response only on a redirect it follows.
	rewritten := r.Response != nil && r.Response.Request != nil && r.Method != r.Response.Request.Method
	if seen != nil {
		seen.arrive(rewritten)
	}
	a, err := g.admitRequest(r, &cfg, seen, rewritten)
	if err != nil {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, err
	}
	if seen != nil && a.write {
		// fn can return while the write is still on its way.
		seen.add(true, &sent{ok: true, outcome: OutcomeUnknown})
	}
	resp, err := t.next.RoundTrip(r)
	// A Classify that panics in answered leaves resp to no caller.
	handed := false
	defer func() {
		if !handed && resp != nil {
			_ = resp.Body.Close()
		}
	}()
	a.answered(resp, err)
	handed = true
	if err != nil {
		a.count()
		return nil, err
	}
	if resp.Request == nil {
		// RoundTrip reads the request a redirect follows from here.
		resp.Request = r
	}
	resp.Body = &countedBody{ReadCloser: resp.Body, done: a.count}
	return resp, nil
}

// admitRequest is Wrap's rules that read the request, then Admit's, seen
// being the call r runs under on this gate, nil for none. r's context is
// read again after each app callback, which can outlast it, and its error
// comes before any refusal.
func (g *Gate) admitRequest(r *http.Request, cfg *Config, seen *attempts, rewritten bool) (*Admitted, error) {
	ended := r.Context().Err
	if err := ended(); err != nil {
		return nil, err
	}
	poolOf := cfg.PoolOf
	if seen != nil {
		poolOf = seen.poolOf
	}
	var at Attempt
	if poolOf != nil {
		at.Pool = poolOf(r)
		if err := ended(); err != nil {
			return nil, err
		}
	}
	at.Write, at.Known = cfg.writeOf(r)
	if err := ended(); err != nil {
		return nil, err
	}
	redirected := false
	if rewritten {
		redirected = cfg.mayWrite(r.Response.Request)
		if err := ended(); err != nil {
			return nil, err
		}
	}
	switch {
	case redirected:
		// net/http sends a GET after a 301, 302 or 303 answers any method
		// but GET or HEAD, which shows nothing of whether the write ran.
		// Before the destination rule: when both match, the write before
		// this redirect may have run, which only write_redirect says.
		return nil, &RefusedError{Code: CodeWriteRedirect, Service: cfg.Service, Err: ErrWriteRedirect}
	case !inside(destsOf(cfg, seen), r.URL):
		// On a redirect net/http drops only its own credential headers, and
		// only off the first host's domain: a key in the client's own header
		// goes along.
		return nil, &RefusedError{Code: CodeDestinationRefused, Service: cfg.Service, Err: ErrDestinationRefused}
	}
	counts := cfg.WriteCap != nil && mutates(cfg.WriteCap, r, at.Write, at.Known)
	return g.admit(r.Context(), cfg, seen, at, counts, r.Method)
}

// destsOf is the Destinations an attempt is judged by: its call's, from the
// Config the call was admitted under, else cfg's.
func destsOf(cfg *Config, seen *attempts) []destination {
	if seen != nil {
		return seen.dests
	}
	return cfg.Destinations.list
}

// origin is u's scheme, host and port, an http or https scheme and the host
// in ASCII lower case, the port the scheme's default when u names none.
func origin(u *url.URL) string {
	scheme, port := u.Scheme, u.Port()
	switch {
	case urlform.EqualASCIIFold(scheme, "http"):
		scheme, port = "http", cmp.Or(port, "80")
	case urlform.EqualASCIIFold(scheme, "https"):
		scheme, port = "https", cmp.Or(port, "443")
	}
	return scheme + "://" + net.JoinHostPort(urlform.FoldHostASCII(u.Hostname()), port)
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
