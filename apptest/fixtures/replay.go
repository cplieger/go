package fixtures

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// MaxRequestBody is the most request body a Replay keeps; a longer request
// is answered 413 and kept as a miss.
const MaxRequestBody = 1 << 20

// Replay answers requests with recorded answers and keeps each request. It
// is safe for concurrent use.
type Replay struct {
	all      *Answer
	routes   map[string]Answer
	requests []Request
	misses   []miss
	mu       sync.Mutex
}

// miss is a request given no recorded answer: its number in Requests,
// counting from 1, and why.
type miss struct {
	why string
	n   int
}

// Request is one request a Replay received.
type Request struct {
	Header http.Header
	Method string
	URI    string // the request URI, path and query, as r.URL.RequestURI returns it
	Body   []byte
}

// Route returns the request's route, "METHOD URI".
func (r Request) Route() string { return r.Method + " " + r.URI }

// NewReplay returns a Replay answering a request whose route, "METHOD
// RequestURI", is a key of routes with that answer, and any other with 404,
// no recorded header and no body, kept as a miss; a body ServeHTTP refuses
// overrides both. A malformed key, or an answer Encode would refuse for its
// status, headers or body, fails t, naming the route by its number in key
// order, counting from 1.
func NewReplay(t testing.TB, routes map[string]Answer) *Replay {
	t.Helper()
	p := &Replay{routes: make(map[string]Answer, len(routes))}
	for i, route := range slices.Sorted(maps.Keys(routes)) {
		if err := checkRoute(route); err != nil {
			t.Fatalf("fixtures: route %d: %v", i+1, err)
		}
		a := routes[route]
		if err := servable(&a); err != nil {
			t.Fatalf("fixtures: route %d: %v", i+1, err)
		}
		p.routes[route] = cloneAnswer(&a)
	}
	return p
}

// ReplayAll returns a Replay answering every request with a, unless
// ServeHTTP refuses its body. An answer Encode would refuse for its status,
// headers or body fails t.
func ReplayAll(t testing.TB, a Answer) *Replay { //nolint:gocritic // hugeParam: a test builds an Answer inline, and a value leaves the caller's unchanged
	t.Helper()
	if err := servable(&a); err != nil {
		t.Fatalf("fixtures: %v", err)
	}
	a = cloneAnswer(&a)
	return &Replay{all: &a}
}

func checkRoute(route string) error {
	method, uri, ok := strings.Cut(route, " ")
	switch {
	case !ok || !isToken(method):
		return errors.New("is not METHOD URI")
	case !strings.HasPrefix(uri, "/") || strings.ContainsFunc(uri, func(r rune) bool { return r <= ' ' || r == 0x7f }):
		return errors.New("has a URI that is not a path and query")
	}
	return nil
}

// ServeHTTP writes the request's answer: its status, its headers under their
// recorded names and its body; Go's server controls the framing and
// connection headers. A request whose body is longer than MaxRequestBody
// is answered 413, even when the read also failed, and any other whose body
// cannot be read 400; both are kept as misses.
func (p *Replay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxRequestBody+1))
	req := Request{Header: r.Header.Clone(), Method: r.Method, URI: r.URL.RequestURI(), Body: body}
	a, ok := p.answer(req.Route())
	var why string
	switch {
	case len(body) > MaxRequestBody:
		req.Body = body[:MaxRequestBody]
		a, why = Answer{Status: http.StatusRequestEntityTooLarge}, "its body is longer than MaxRequestBody"
	case err != nil:
		a, why = Answer{Status: http.StatusBadRequest}, "its body could not be read"
	case !ok:
		a, why = Answer{Status: http.StatusNotFound}, "no route is its method and URI"
	}
	p.keep(req, why)
	write(w, &a)
}

func (p *Replay) answer(route string) (Answer, bool) {
	if p.all != nil {
		return *p.all, true
	}
	a, ok := p.routes[route]
	return a, ok
}

// keep records req, and records it as a miss when why is set.
func (p *Replay) keep(req Request, why string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, req)
	if why != "" {
		p.misses = append(p.misses, miss{why: why, n: len(p.requests)})
	}
}

// write assigns each header by its recorded name, since Header.Set would
// canonicalize it. net/http adds Date, and a sniffed Content-Type, unless
// the canonical key is present; a nil value keeps the key and writes no
// line.
func write(w http.ResponseWriter, a *Answer) {
	h := w.Header()
	for name, values := range a.Header {
		h[name] = slices.Clone(values)
	}
	for _, name := range []string{contentType, "Date"} {
		if _, ok := h[name]; !ok {
			h[name] = nil
		}
	}
	w.WriteHeader(a.Status)
	_, _ = w.Write(a.Body)
}

// Server serves p on an httptest server closed at t's cleanup, where each
// miss fails t naming the request by its number in Requests, counting from
// 1, and why it was missed, never its method, URI, headers or body.
func (p *Replay) Server(t testing.TB) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(p)
	t.Cleanup(func() {
		srv.Close()
		p.mu.Lock()
		misses := slices.Clone(p.misses)
		p.mu.Unlock()
		for _, m := range misses {
			t.Errorf("fixtures: request %d has no recorded answer: %s", m.n, m.why)
		}
	})
	return srv
}

// Requests returns every request served, answered or not, in the order they
// were recorded, each once the read of its body ended, a failed or capped
// read included; requests sent at the same time come in no set order.
func (p *Replay) Requests() []Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return cloneRequests(p.requests)
}

// Misses returns the requests given no recorded answer, because no route
// matched or ServeHTTP refused the body, in the order of Requests.
func (p *Replay) Misses() []Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Request, len(p.misses))
	for i, m := range p.misses {
		out[i] = p.requests[m.n-1]
	}
	return cloneRequests(out)
}

func cloneRequests(rs []Request) []Request {
	out := make([]Request, len(rs))
	for i, r := range rs {
		r.Header, r.Body = r.Header.Clone(), bytes.Clone(r.Body)
		out[i] = r
	}
	return out
}

func cloneAnswer(a *Answer) Answer {
	c := *a
	c.Header, c.Body = a.Header.Clone(), bytes.Clone(a.Body)
	return c
}
