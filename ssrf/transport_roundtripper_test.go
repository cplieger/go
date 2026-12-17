package ssrf

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// roundTripFunc is a protocol handler a test registers on the transport.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// guardedFixture is SafeRoundTripper under a URL policy, with a counting
// resolver, WithProxy function and kafka protocol, and its two log buffers.
type guardedFixture struct {
	rt                      http.RoundTripper
	res                     *tallyResolver
	transportLog, policyLog bytes.Buffer
	proxied, handled        atomic.Int32
}

func newGuardedFixture(t *testing.T, schemes ...string) *guardedFixture {
	t.Helper()
	f := &guardedFixture{res: &tallyResolver{names: nameResolver{}}}
	policy := NewURLPolicy(schemes...).WithLogger(slog.New(slog.NewJSONHandler(&f.policyLog, nil)))
	f.rt = SafeRoundTripper(WithURLPolicy(policy), WithResolver(f.res),
		WithProxy(func(*http.Request) (*url.URL, error) { f.proxied.Add(1); return nil, nil }),
		WithLogger(slog.New(slog.NewJSONHandler(&f.transportLog, nil))))
	g, ok := f.rt.(guarded)
	if !ok {
		t.Fatalf("SafeRoundTripper with WithURLPolicy = %T, want its guarded transport", f.rt)
	}
	g.tr.RegisterProtocol("kafka", roundTripFunc(func(req *http.Request) (*http.Response, error) {
		f.handled.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok")), Request: req}, nil
	}))
	t.Cleanup(g.tr.CloseIdleConnections)
	return f
}

// checkBlockedLine wants logged to be one Warn "ssrf request blocked" record
// with reason and nothing else but its time.
func checkBlockedLine(t *testing.T, logged, reason string) {
	t.Helper()
	var rec map[string]any
	if strings.Count(logged, "\n") != 1 || json.Unmarshal([]byte(logged), &rec) != nil {
		t.Errorf("transport log = %q, want one JSON record", logged)
		return
	}
	delete(rec, "time")
	if len(rec) != 3 || rec["level"] != "WARN" || rec["msg"] != "ssrf request blocked" || rec["reason"] != reason {
		t.Errorf("transport log record = %v, want level WARN, msg ssrf request blocked and reason %s only", rec, reason)
	}
}

// TestSafeRoundTripperRefusesEveryOtherScheme pins that a scheme the policy
// does not allow is refused with KindBadScheme before net/http dispatches it,
// a protocol registered on the transport included, and that an HTTP/1-only
// request is judged as well.
func TestSafeRoundTripperRefusesEveryOtherScheme(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		target string
		edit   func(*http.Request)
		kind   ErrorKind
	}{
		"ftp":                      {target: "ftp://cdn.example.com/f", kind: KindBadScheme},
		"registered custom scheme": {target: "kafka://cdn.example.com/f", kind: KindBadScheme},
		"cleartext http":           {target: "http://cdn.example.com/f?token=secret", kind: KindBadScheme},
		"empty scheme": {
			target: "https://cdn.example.com/f", kind: KindBadScheme,
			edit: func(r *http.Request) { r.URL.Scheme = "" },
		},
		"mixed-case registered scheme": {
			target: "kafka://cdn.example.com/f", kind: KindBadScheme,
			edit: func(r *http.Request) { r.URL.Scheme = "Kafka" },
		},
		"HTTP/1-only upgrade": {
			target: "https://intranet/f", kind: KindBareHostname,
			edit: func(r *http.Request) { r.Header.Set("Connection", "Upgrade"); r.Header.Set("Upgrade", "websocket") },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newGuardedFixture(t)
			body := &closeTally{Reader: strings.NewReader("payload")}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, tc.target, body)
			if err != nil {
				t.Fatalf("Setup: NewRequest: %v", err)
			}
			host := req.URL.Hostname()
			if tc.edit != nil {
				tc.edit(req)
			}
			resp, err := (&http.Client{Transport: f.rt}).Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			if se, ok := errors.AsType[*Error](err); !ok || se.Kind != tc.kind || !strings.HasPrefix(se.Msg, "request blocked (SSRF): ") {
				t.Errorf("err = %v, want a request-blocked *Error of %v", err, tc.kind)
			}
			if n := body.closed.Load(); n != 1 {
				t.Errorf("body closed %d times, want 1", n)
			}
			if r, p, h := f.res.calls.Load(), f.proxied.Load(), f.handled.Load(); r != 0 || p != 0 || h != 0 {
				t.Errorf("resolver %d, WithProxy %d, kafka handler %d calls, want none", r, p, h)
			}
			logged := f.transportLog.String()
			checkBlockedLine(t, logged, tc.kind.String())
			if strings.Contains(logged, host) || strings.Contains(logged, "secret") {
				t.Errorf("transport log = %q, want no host or query", logged)
			}
			if f.policyLog.Len() != 0 {
				t.Errorf("policy log = %q, want nothing", f.policyLog.String())
			}
		})
	}
}

// TestSafeRoundTripperRefusesANilURL pins that a request with no URL handed
// to RoundTrip directly is refused with its body closed, as http.Transport
// refuses one, rather than panicking.
func TestSafeRoundTripperRefusesANilURL(t *testing.T) {
	t.Parallel()
	f := newGuardedFixture(t)
	body := &closeTally{Reader: strings.NewReader("payload")}
	resp, err := f.rt.RoundTrip(&http.Request{Method: http.MethodPost, Header: http.Header{}, Body: body})
	if resp != nil {
		_ = resp.Body.Close()
	}
	if se, ok := errors.AsType[*Error](err); !ok || se.Kind != KindInvalidURL {
		t.Errorf("err = %v, want a KindInvalidURL *Error", err)
	}
	if n := body.closed.Load(); n != 1 {
		t.Errorf("body closed %d times, want 1", n)
	}
	checkBlockedLine(t, f.transportLog.String(), KindInvalidURL.String())
}

// TestSafeRoundTripperJudgesAnAllowedScheme pins that a scheme the policy
// allows reaches its registered protocol only with a host the policy allows,
// and that an allowed request reaches the WithProxy function and the
// resolver, which the refusal tests count.
func TestSafeRoundTripperJudgesAnAllowedScheme(t *testing.T) {
	t.Parallel()
	f := newGuardedFixture(t, "https", "kafka")
	client := &http.Client{Transport: f.rt}
	if body, err := getBody(t, client, "kafka://cdn.example.com/f"); err != nil || body != "ok" {
		t.Fatalf("allowed kafka request = %q, %v, want its handler's ok", body, err)
	}
	_, err := getBody(t, client, "kafka://localhost/f")
	if se, ok := errors.AsType[*Error](err); !ok || se.Kind != KindLocalhost {
		t.Errorf("kafka://localhost err = %v, want KindLocalhost", err)
	}
	if n := f.handled.Load(); n != 1 {
		t.Errorf("kafka handler ran %d times, want only for the allowed host", n)
	}
	_, err = getBody(t, client, "https://cdn.example.com/f")
	if se, ok := errors.AsType[*Error](err); !ok || se.Kind != KindDNSFailed {
		t.Errorf("https://cdn.example.com err = %v, want the resolver's KindDNSFailed", err)
	}
	if p, r := f.proxied.Load(), f.res.calls.Load(); p == 0 || r == 0 {
		t.Errorf("WithProxy %d, resolver %d calls for an allowed request, want both asked", p, r)
	}
}

// localRoundTripper is SafeRoundTripper allowing http to srv, reached as
// example.com, with the URL of srv's root under that name.
func localRoundTripper(t *testing.T, srv *httptest.Server) (http.RoundTripper, string) {
	t.Helper()
	_, portText, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	rt := SafeRoundTripper(WithURLPolicy(NewURLPolicy("http")),
		WithResolver(nameResolver{"example.com": {netip.MustParseAddr("127.0.0.1")}}),
		WithAddressPolicy(func(netip.Addr) bool { return true }), WithAllowedPorts(uint16(port)))
	return rt, "http://example.com:" + portText + "/"
}

// TestSafeRoundTripperJudgesRedirectHops pins that a hop http.Client follows
// on its own is judged too: a redirect to a scheme the policy does not allow
// fails without the hop being sent.
func TestSafeRoundTripperJudgesRedirectHops(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "ftp://"+r.Host+"/f", http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	rt, origin := localRoundTripper(t, srv)
	client := &http.Client{Transport: rt}
	t.Cleanup(client.CloseIdleConnections)
	_, err := getBody(t, client, origin)
	if se, ok := errors.AsType[*Error](err); !ok || se.Kind != KindBadScheme {
		t.Errorf("err = %v, want KindBadScheme for the ftp hop", err)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("server reached %d times, want 1", n)
	}
}

// TestSafeRoundTripperWithoutURLPolicy pins that with no URL policy there is
// nothing to put in front of SafeTransport's transport.
func TestSafeRoundTripperWithoutURLPolicy(t *testing.T) {
	t.Parallel()
	if rt := SafeRoundTripper(); !isTransport(rt) {
		t.Errorf("SafeRoundTripper() = %T, want SafeTransport's *http.Transport", rt)
	}
}

func isTransport(rt http.RoundTripper) bool {
	_, ok := rt.(*http.Transport)
	return ok
}

// TestSafeRoundTripperClosesIdleConnections pins that http.Client's
// CloseIdleConnections reaches the transport behind the check.
func TestSafeRoundTripperClosesIdleConnections(t *testing.T) {
	t.Parallel()
	closed := make(chan struct{}, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	rt, origin := localRoundTripper(t, srv)
	client := &http.Client{Transport: rt}
	if body, err := getBody(t, client, origin); err != nil || body != "ok" {
		t.Fatalf("request = %q, %v, want ok", body, err)
	}
	select {
	case <-closed:
		t.Fatal("the connection closed before CloseIdleConnections")
	default:
	}
	// Reading the body to EOF put the connection in the idle pool first
	// (net/http/transport.go, readLoop).
	client.CloseIdleConnections()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Error("the idle connection stayed open after CloseIdleConnections")
	}
}
