package ssrf

import (
	"bytes"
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

// guardedFixture is SafeRoundTripper under policy, with a counting resolver,
// proxy function and kafka protocol, and its two log buffers.
type guardedFixture struct {
	rt                      http.RoundTripper
	res                     *tallyResolver
	proxied, handled        atomic.Int32
	transportLog, policyLog bytes.Buffer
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

// TestSafeRoundTripperRefusesEveryOtherScheme pins the V-23d amendment: a
// scheme the policy does not allow is refused with KindBadScheme before
// net/http dispatches it, a protocol registered on the transport included.
func TestSafeRoundTripperRefusesEveryOtherScheme(t *testing.T) {
	t.Parallel()
	for name, target := range map[string]string{
		"ftp":                      "ftp://cdn.example.com/f",
		"registered custom scheme": "kafka://cdn.example.com/f",
		"cleartext http":           "http://cdn.example.com/f?token=secret",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newGuardedFixture(t)
			body := &closeTally{Reader: strings.NewReader("payload")}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target, body)
			if err != nil {
				t.Fatalf("Setup: NewRequest: %v", err)
			}
			resp, err := (&http.Client{Transport: f.rt}).Do(req)
			if resp != nil {
				_ = resp.Body.Close()
			}
			se, ok := errors.AsType[*Error](err)
			if !ok {
				t.Fatalf("err = %v, want an *Error", err)
			}
			if se.Kind != KindBadScheme || !strings.HasPrefix(se.Msg, "request blocked (SSRF): ") {
				t.Errorf("refusal = %v %q, want KindBadScheme with the request-blocked prefix", se.Kind, se.Msg)
			}
			if n := body.closed.Load(); n != 1 {
				t.Errorf("body closed %d times, want 1", n)
			}
			if r, p, h := f.res.calls.Load(), f.proxied.Load(), f.handled.Load(); r != 0 || p != 0 || h != 0 {
				t.Errorf("resolver %d, proxy %d, kafka handler %d calls, want none", r, p, h)
			}
			line := f.transportLog.String()
			if strings.Count(line, `"msg":"ssrf request blocked"`) != 1 || !strings.Contains(line, `"reason":"scheme"`) || strings.Contains(line, "cdn.example.com") {
				t.Errorf("transport log = %q, want one request-blocked line, reason scheme, no host", line)
			}
			if f.policyLog.Len() != 0 {
				t.Errorf("policy log = %q, want nothing", f.policyLog.String())
			}
		})
	}
}

// TestSafeRoundTripperJudgesAnAllowedScheme pins that a scheme the policy
// allows reaches its registered protocol only with a host the policy allows.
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
			select {
			case closed <- struct{}{}:
			default:
			}
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	_, portText, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	client := &http.Client{Transport: SafeRoundTripper(WithURLPolicy(NewURLPolicy("http")),
		WithResolver(nameResolver{"example.com": {netip.MustParseAddr("127.0.0.1")}}),
		WithAddressPolicy(func(netip.Addr) bool { return true }), WithAllowedPorts(uint16(port)))}
	if body, err := getBody(t, client, "http://example.com:"+portText+"/"); err != nil || body != "ok" {
		t.Fatalf("request = %q, %v, want ok", body, err)
	}
	// The connection goes back to the idle pool after the body is read, so ask
	// again until it has; without the forwarding it stays open for 90 s.
	deadline := time.After(10 * time.Second)
	for {
		client.CloseIdleConnections()
		select {
		case <-closed:
			return
		case <-deadline:
			t.Fatal("the idle connection stayed open after CloseIdleConnections")
		case <-time.After(10 * time.Millisecond):
		}
	}
}
