package ssrf

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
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
)

// TestWithURLPolicyRefusesTheFirstRequestBeforeAnyDial pins that the first
// request is judged: a refused URL is answered with the policy's *Error
// before the transport resolves a name, asks a WithProxy function or dials.
func TestWithURLPolicyRefusesTheFirstRequestBeforeAnyDial(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		target string
		kind   ErrorKind
	}{
		{name: "cleartext scheme", target: "http://cdn.example.com/f?token=secret", kind: KindBadScheme},
		{name: "localhost", target: "https://localhost/f", kind: KindLocalhost},
		{name: "bare hostname", target: "https://internal/f", kind: KindBareHostname},
		{name: "private literal", target: "https://10.0.0.1/f", kind: KindNonPublicIP},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := &tallyResolver{names: nameResolver{}}
			var asked atomic.Int32
			proxy := func(*http.Request) (*url.URL, error) {
				asked.Add(1)
				return nil, nil
			}
			tr := SafeTransport(WithURLPolicy(NewURLPolicy()), WithResolver(res), WithProxy(proxy))
			t.Cleanup(tr.CloseIdleConnections)
			_, err := getBody(t, &http.Client{Transport: tr}, tt.target)
			var se *Error
			if !errors.As(err, &se) {
				t.Fatalf("err = %v, want an *Error", err)
			}
			if se.Kind != tt.kind {
				t.Errorf("Kind = %v, want %v", se.Kind, tt.kind)
			}
			if !strings.HasPrefix(se.Msg, "request blocked (SSRF): ") {
				t.Errorf("Msg = %q, want the request-blocked prefix", se.Msg)
			}
			if n := res.calls.Load(); n != 0 {
				t.Errorf("resolver asked %d times, want 0", n)
			}
			if n := asked.Load(); n != 0 {
				t.Errorf("WithProxy function asked %d times, want 0", n)
			}
		})
	}
}

// TestWithURLPolicyJudgesEveryHop pins that an allowed request goes through
// and that a redirect hop, which re-enters RoundTrip, is judged too: a hop to
// a refused scheme never reaches the server.
func TestWithURLPolicyJudgesEveryHop(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/done", http.StatusFound)
		case "/cleartext":
			http.Redirect(w, r, "http://"+r.Host+"/done", http.StatusFound)
		default:
			_, _ = io.WriteString(w, "done")
		}
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	_, portText, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tr := SafeTransport(WithURLPolicy(NewURLPolicy()),
		WithResolver(nameResolver{"example.com": {netip.MustParseAddr("127.0.0.1")}}),
		WithAddressPolicy(func(netip.Addr) bool { return true }), WithAllowedPorts(uint16(port)))
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr}
	origin := "https://example.com:" + portText

	t.Run("allowed hop followed", func(t *testing.T) {
		body, err := getBody(t, client, origin+"/same")
		if err != nil || body != "done" {
			t.Errorf("body, err = %q, %v, want done, nil", body, err)
		}
	})
	t.Run("hop to a refused scheme", func(t *testing.T) {
		before := hits.Load()
		_, err := getBody(t, client, origin+"/cleartext")
		var se *Error
		if !errors.As(err, &se) || se.Kind != KindBadScheme {
			t.Errorf("err = %v, want a KindBadScheme *Error", err)
		}
		if n := hits.Load() - before; n != 1 {
			t.Errorf("server reached %d times, want 1 (the hop must not be sent)", n)
		}
	})
}

// TestWithURLPolicyOptionRules pins what the option installs: nothing without
// it, a last call that replaces an earlier one, and a check NewClientConn
// meets too.
func TestWithURLPolicyOptionRules(t *testing.T) {
	t.Parallel()
	judge := func(t *testing.T, tr *http.Transport, target string) error {
		t.Helper()
		if tr.Proxy == nil {
			t.Fatal("WithURLPolicy installed no check")
		}
		u, err := url.Parse(target)
		if err != nil {
			t.Fatalf("Setup: %v", err)
		}
		got, err := tr.Proxy(&http.Request{URL: u, Header: http.Header{}})
		if got != nil {
			t.Errorf("Proxy named %v, want no proxy", got)
		}
		return err
	}
	t.Run("without the option no check", func(t *testing.T) {
		t.Parallel()
		if tr := SafeTransport(); tr.Proxy != nil {
			t.Error("Proxy set without WithURLPolicy")
		}
	})
	t.Run("allowed URL passes", func(t *testing.T) {
		t.Parallel()
		if err := judge(t, SafeTransport(WithURLPolicy(URLPolicy{})), "https://cdn.example.com/f"); err != nil {
			t.Errorf("err = %v, want nil", err)
		}
	})
	t.Run("last call wins", func(t *testing.T) {
		t.Parallel()
		tr := SafeTransport(WithURLPolicy(NewURLPolicy("http")), WithURLPolicy(NewURLPolicy()))
		var se *Error
		if err := judge(t, tr, "http://cdn.example.com/f"); !errors.As(err, &se) || se.Kind != KindBadScheme {
			t.Errorf("err = %v, want a KindBadScheme *Error", err)
		}
	})
	t.Run("NewClientConn is judged", func(t *testing.T) {
		t.Parallel()
		tr := SafeTransport(WithURLPolicy(URLPolicy{}))
		_, err := tr.NewClientConn(t.Context(), "http", "cdn.example.com:80")
		var se *Error
		if !errors.As(err, &se) || se.Kind != KindBadScheme {
			t.Errorf("err = %v, want a KindBadScheme *Error", err)
		}
	})
}

// TestWithURLPolicyLogsOnTheTransportLogger pins that a refusal is logged on
// the transport's logger with its reason label and without the URL.
func TestWithURLPolicyLogsOnTheTransportLogger(t *testing.T) {
	t.Parallel()
	var own, policyLog bytes.Buffer
	policy := NewURLPolicy().WithLogger(slog.New(slog.NewJSONHandler(&policyLog, nil)))
	tr := SafeTransport(WithURLPolicy(policy), WithLogger(slog.New(slog.NewJSONHandler(&own, nil))))
	t.Cleanup(tr.CloseIdleConnections)
	if _, err := getBody(t, &http.Client{Transport: tr}, "http://cdn.example.com/f?token=secret"); err == nil {
		t.Fatal("request allowed, want a refusal")
	}
	line := own.String()
	if !strings.Contains(line, `"msg":"ssrf request blocked"`) || !strings.Contains(line, `"reason":"scheme"`) {
		t.Errorf("transport log = %q, want the request-blocked line with reason scheme", line)
	}
	for _, leak := range []string{"cdn.example.com", "token", "secret"} {
		if strings.Contains(line, leak) {
			t.Errorf("transport log carries %q: %q", leak, line)
		}
	}
	if policyLog.Len() != 0 {
		t.Errorf("policy logger written: %q, want nothing", policyLog.String())
	}
}
