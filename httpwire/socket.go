package httpwire

import (
	"bufio"
	"context"
	"encoding/base64"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"

	"github.com/cplieger/go/core/slogx"
	"github.com/cplieger/go/httpwire/internal/field"
)

// AccountParam carries in the address of a Socket row what Account-Expect
// carries elsewhere, the account a page was built for, since a browser takes no
// header for a WebSocket. Its value is the hint alone, with no quotes.
const AccountParam = "account_expect"

// BindSocket binds a Socket row. may refuses like any handler, and answers nil
// to let the connection open; the row's check runs it too, so it changes
// nothing. serve then opens the WebSocket on w, with a library of the app's
// choice, and httpwire writes nothing any more. It closes the connection when
// serve returns or panics.
//
// serve runs under the context of the admission, which ends with the
// credential, and with [API.Shutdown]. context.Cause says why. The connection
// counts as held until serve returns.
func BindSocket[P, Q any](name string, may func(context.Context, Call[P, Q, None, None]) error, serve func(http.ResponseWriter, *http.Request, Call[P, Q, None, None])) Binding {
	return Binding{
		name: name, kind: bindSocket, nilHandler: may == nil || serve == nil,
		params: reflect.TypeFor[P](), query: reflect.TypeFor[Q](), body: noneType, headers: noneType,
		may:  func(ctx context.Context, d *decoded) error { return may(ctx, callOf[P, Q, None, None](d)) },
		take: func(w http.ResponseWriter, r *http.Request, d *decoded) { serve(w, r, callOf[P, Q, None, None](d)) },
	}
}

// socketCheck is the binding of the check Derive makes for b's row.
func (b *Binding) socketCheck() *Binding {
	return &Binding{
		name: b.name + "." + checkVerb, kind: bindJSON, stub: b.stub,
		params: b.params, query: b.query, body: noneType, headers: noneType, result: noneType,
		run: func(ctx context.Context, d *decoded) (reply, error) { return reply{}, b.may(ctx, d) },
	}
}

// socketChecks binds the check of each Socket row that is bound.
func (c *newChecker) socketChecks(bound map[string]*Binding) {
	for i := range c.t.Endpoints {
		if ep := &c.t.Endpoints[i]; checksSocket(ep) && bound[ep.Checks] != nil {
			bound[ep.Name] = bound[ep.Checks].socketCheck()
		}
	}
}

// checksSocket reports whether ep is the check of a Socket row.
func checksSocket(ep *Endpoint) bool { return ep.Checks != "" && ep.Request == nil }

// socketCheckOf is the check of ep, a Socket row: it runs all that stands in
// front of the connection, and opens none.
func socketCheckOf(ep *Endpoint) Endpoint {
	return Endpoint{
		Name: ep.Name + "." + checkVerb, Checks: ep.Name, Method: http.MethodGet, Path: ep.Path + "/" + checkVerb, Kind: JSON,
		Summary:     "Check " + ep.Name,
		Description: "Opens nothing. It answers what " + ep.Name + " would refuse, which a browser tells no page, and 204 where that call would open.",
		Params:      ep.Params, Query: ep.Query, Access: cloneAccess(ep.Access), Adapter: ep.Adapter,
		Codes: ep.Codes, Owners: ep.Owners, Reasons: ep.Reasons,
	}
}

// webSocket refuses a request to a Socket row that asks for no WebSocket,
// before its admission.
func (a *API) webSocket(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if opensWebSocket(r) {
			next.ServeHTTP(w, r)
			return
		}
		put(w.Header(), fieldValue{"Sec-WebSocket-Version", socketVersion})
		if r.ProtoMajor == 1 { // RFC 9113 section 8.2.2 allows neither field on HTTP/2
			put(w.Header(), fieldValue{headerUpgrade, "websocket"}, fieldValue{headerConnection, headerUpgrade})
		}
		a.table.Catalog.WriteError(w, r, &Error{Code: CodeWebsocketRequired, Message: "this address opens a WebSocket"})
	})
}

// socketVersion is the one version of the protocol, RFC 6455's.
const socketVersion = "13"

// opensWebSocket reports whether r asks for a WebSocket as RFC 6455 section
// 4.2.1 has it. What it lacks here, the app's library would refuse in words
// of its own.
func opensWebSocket(r *http.Request) bool {
	version, key := field.Values(r.Header, "Sec-WebSocket-Version"), field.Values(r.Header, "Sec-WebSocket-Key")
	return r.ProtoMajor == 1 && r.ProtoAtLeast(1, 1) && lists(r.Header, headerUpgrade, "websocket") && lists(r.Header, headerConnection, "upgrade") &&
		len(version) == 1 && version[0] == socketVersion && len(key) == 1 && isNonce(key[0])
}

// isNonce reports whether s is 16 bytes in base64.
func isNonce(s string) bool {
	b, err := base64.StdEncoding.DecodeString(s)
	return err == nil && len(b) == 16
}

// lists reports whether the list field name of h holds token.
func lists(h http.Header, name, token string) bool {
	for _, line := range field.Values(h, name) {
		for s := range strings.SplitSeq(line, ",") {
			if strings.EqualFold(strings.Trim(s, " \t"), token) {
				return true
			}
		}
	}
	return false
}

// socketAccount reports whether the account r's address names is hint's. A
// page always names it, so a session with none is refused. What else is wrong
// with the query, the row's decoding says.
func socketAccount(r *http.Request, hint string, required bool) bool {
	q, _ := url.ParseQuery(r.URL.RawQuery)
	switch vs := q[AccountParam]; len(vs) {
	case 0:
		return !required
	case 1:
		return hint != "" && vs[0] == hint
	default:
		return false
	}
}

func (a *API) runSocket(aw *wireWriter, r *http.Request, b *Binding, d *decoded) {
	markRan(r)
	if err := b.may(r.Context(), d); err != nil {
		a.writeError(aw, r, aw.ep, err)
		return
	}
	ctx, done := a.sockets.open(r.Context())
	defer done()
	s := &socketWriter{w: aw.w}
	defer s.end(a, aw)
	aw.running = true
	b.take(s, r.WithContext(ctx), d)
}

// socketWriter is the server's own writer, and remembers whether the app used
// it.
type socketWriter struct {
	w     http.ResponseWriter
	conn  net.Conn
	wrote bool
}

func (s *socketWriter) Header() http.Header { return s.w.Header() }

func (s *socketWriter) Write(p []byte) (int, error) {
	s.wrote = true
	return s.w.Write(p)
}

func (s *socketWriter) WriteHeader(code int) {
	s.wrote = true
	s.w.WriteHeader(code)
}

func (s *socketWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := http.NewResponseController(s.w).Hijack()
	s.conn = c
	return c, rw, err
}

// end, deferred, closes the connection the app took, so that no page waits on
// one that nobody serves. Where it took none and wrote nothing, the row
// answers as any that failed.
func (s *socketWriter) end(a *API, aw *wireWriter) {
	v := recover()
	aw.running, aw.taken = false, s.conn != nil || s.wrote
	if aw.taken {
		aw.free()
	}
	if s.conn != nil {
		_ = s.conn.Close()
	}
	switch {
	case v != nil && (v == http.ErrAbortHandler || !aw.taken):
		panic(v)
	case v != nil:
		a.log().ErrorContext(aw.r.Context(), "httpwire.socket.panicked", logArgs(slogx.PanicAttrs(v), "detail", "The function of a Socket row panicked after it had taken the connection or tried to write an answer, and a connection that it had taken was closed.", attrRow, aw.ep.Name)...)
	case !aw.taken:
		a.failRow(aw, "httpwire.socket.not_taken", "detail", "The function of a Socket row returned and had neither taken the connection nor tried to write an answer, so the answer became internal_error: take the connection in it, and refuse in the function that runs before it.")
	}
}

// sockets are the open connections of an API's Socket rows, the open lines of its
// live lists and the waits of its Held rows, by what ends each.
type sockets struct {
	ends   map[int]context.CancelCauseFunc
	empty  chan struct{} // closed once stopped and the last has returned
	next   int
	closed bool
	mu     sync.Mutex
}

// open counts one more connection until done is called. Its context ends with
// ctx, and at Shutdown.
func (s *sockets) open(ctx context.Context) (sub context.Context, done func()) {
	sub, end := context.WithCancelCause(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ends == nil {
		s.ends, s.empty = map[int]context.CancelCauseFunc{}, make(chan struct{})
	}
	id := s.next
	s.next++
	s.ends[id] = end
	if s.closed {
		end(http.ErrServerClosed)
	}
	return sub, func() {
		end(nil)
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.ends, id)
		if s.closed && len(s.ends) == 0 {
			close(s.empty)
			s.empty = make(chan struct{})
		}
	}
}

// Shutdown ends the connections of the Socket rows, which the server's own
// Shutdown leaves open, and the lines of the live lists and the Held rows, for
// which it would wait: the context of each ends with http.ErrServerClosed as its
// cause, and a Held row then answers as when nothing has come. It
// waits until their functions have returned and each Adapter.Watch has ended, or
// until ctx ends. Call it beside the server's, not after it.
func (a *API) Shutdown(ctx context.Context) error {
	s := &a.sockets
	s.mu.Lock()
	s.closed = true
	for _, end := range s.ends {
		end(http.ErrServerClosed)
	}
	left, empty := len(s.ends), s.empty
	s.mu.Unlock()
	if left > 0 {
		if err := ended(ctx, empty); err != nil {
			return err
		}
	}
	// An adapter may wait for its last page, so it stops after the lines.
	unwatched := make(chan struct{})
	go func() {
		defer close(unwatched)
		a.unwatch()
	}()
	return ended(ctx, unwatched)
}

// ended waits for done, or answers why ctx ended first.
func ended(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
