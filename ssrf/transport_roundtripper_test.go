package ssrf

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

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
	untimed := &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey && len(groups) == 0 {
			return slog.Attr{}
		}
		return a
	}}
	f.rt = SafeRoundTripper(WithURLPolicy(policy), WithResolver(f.res),
		WithProxy(func(*http.Request) (*url.URL, error) { f.proxied.Add(1); return nil, nil }),
		WithLogger(slog.New(slog.NewJSONHandler(&f.transportLog, untimed))))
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

// checkBlockedLine wants the transport log to be exactly one Warn record with
// the reason attribute alone, so no host, URL or query text can reach it.
func (f *guardedFixture) checkBlockedLine(t *testing.T, kind ErrorKind) {
	t.Helper()
	want := `{"level":"WARN","msg":"ssrf request blocked","reason":"` + kind.String() + "\"}\n"
	if got := f.transportLog.String(); got != want {
		t.Errorf("transport log = %q, want %q", got, want)
	}
	if f.policyLog.Len() != 0 {
		t.Errorf("policy log = %q, want nothing", f.policyLog.String())
	}
}

// TestSafeRoundTripperRefusesBeforeDispatch pins that a request the policy
// refuses fails before net/http dispatches it: a scheme the policy does not
// allow gets KindBadScheme, a protocol registered on the transport included,
// and a request net/http would send over HTTP/1 only is judged as well.
func TestSafeRoundTripperRefusesBeforeDispatch(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		target string
		edit   func(*http.Request)
		kind   ErrorKind
	}{
		"ftp":                               {target: "ftp://cdn.example.com/f", kind: KindBadScheme},
		"registered custom scheme":          {target: "kafka://cdn.example.com/f", kind: KindBadScheme},
		"cleartext http on an allowed port": {target: "http://cdn.example.com:443/f?token=secret", kind: KindBadScheme},
		"empty scheme": {
			target: "https://cdn.example.com/f", kind: KindBadScheme,
			edit: func(r *http.Request) { r.URL.Scheme = "" },
		},
		"other-case custom scheme": {
			target: "kafka://cdn.example.com/f", kind: KindBadScheme,
			edit: func(r *http.Request) { r.URL.Scheme = "Kafka" },
		},
		"upgrade request to a bare host": {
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
			f.checkBlockedLine(t, tc.kind)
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
	f.checkBlockedLine(t, KindInvalidURL)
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
// CloseIdleConnections reaches the transport behind the check and closes the
// connection it pooled.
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
	pooled := make(chan error, 1)
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{PutIdleConn: func(err error) { pooled <- err }})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin, http.NoBody)
	if err != nil {
		t.Fatalf("Setup: NewRequest: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "ok" {
		t.Fatalf("body = %q, %v, want ok", body, err)
	}
	select {
	case err := <-pooled:
		if err != nil {
			t.Fatalf("the connection did not enter the idle pool: %v", err)
		}
	default:
		t.Fatal("the connection was not offered to the idle pool before the body's EOF")
	}
	select {
	case <-closed:
		t.Fatal("the connection closed before CloseIdleConnections")
	default:
	}
	client.CloseIdleConnections()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Error("the idle connection stayed open after CloseIdleConnections")
	}
}
