package httpclient_test

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

// The CONNECT answer bound must fire before net/http's own one-minute bound
// (transport.go, dialConn), which net/http keeps unexported: that one closes
// the connection and returns a bare context.DeadlineExceeded naming no proxy.
func TestProxyConnectError_CONNECT_answer_bound_sits_under_net_http_minute(t *testing.T) {
	if got := httpclient.ConnectAnswerTimeout(); got != 59*time.Second || got >= time.Minute {
		t.Errorf("ConnectAnswerTimeout() = %v, want 59s, under net/http's 1m", got)
	}
}

// A built transport sends its ProxyConnectHeader with every CONNECT, set
// after the build included.
func TestProxyConnectHeader_is_sent_on_a_built_transport(t *testing.T) {
	t.Parallel()
	got := make(chan string, 1)
	addr := rawProxy(t, func(c net.Conn) {
		req, err := http.ReadRequest(bufio.NewReader(c))
		if err != nil {
			return
		}
		got <- req.Header.Get("X-Tunnel")
		_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
	})
	pc := proxyCase{proxy: &url.URL{Scheme: "http", Host: addr}}
	client := pc.newClient(t)
	client.Transport.(*http.Transport).ProxyConnectHeader = http.Header{"X-Tunnel": {"kept"}}
	if err := get(t, client, "https://"+proxyTarget+"/"); err == nil {
		t.Fatal("request succeeded, want the proxy's 403")
	}
	if h := <-got; h != "kept" {
		t.Errorf("CONNECT X-Tunnel = %q, want kept", h)
	}
}

// A proxy that takes the CONNECT and never answers fails every door past the
// bound as a transient proxy_dial_failed timeout. Not parallel: it shortens
// the package-wide bound.
func TestProxyConnectError_CONNECT_answer_deadline(t *testing.T) {
	httpclient.SetConnectAnswerTimeout(t, 200*time.Millisecond)
	for _, r := range loadProxyTable(t).DialFailures {
		if !r.shortensBound() {
			continue
		}
		for doorName, d := range doors(t) {
			for _, target := range r.targets() {
				t.Run(r.Fixture+"_"+r.Scheme+"_"+doorName, func(t *testing.T) {
					pc := dialCase(t, r)
					checkProxyFailure(t, d.run(t, pc, target), pc, d.typed)
				})
			}
		}
	}
}

// untypedCase is a proxied request whose failure is net/http's own, with the
// CauseOf it reads and a check on the error it returns.
type untypedCase struct {
	pc    proxyCase
	cause httpclient.Cause
	check func(t *testing.T, err error)
}

// A failure the transport cannot tell is the proxy's stays net/http's error
// at every door: a target that closes after the proxy's 200, an https proxy
// that ends its TLS session before answering, and a malformed answer.
func TestProxyConnectError_untyped_CONNECT_failures(t *testing.T) {
	cases := map[string]func(t *testing.T) untypedCase{
		"target_closes_after_200": func(t *testing.T) untypedCase {
			t.Helper()
			addr, _ := connectProxyThen(t, false, func(rw io.ReadWriter) {
				_, _ = io.WriteString(rw, "HTTP/1.1 200 Connection established\r\n\r\n")
			})
			return untypedCase{pc: proxyCase{proxy: &url.URL{Scheme: "http", Host: addr}}, cause: httpclient.CauseReset}
		},
		"https_proxy_close_notify": func(t *testing.T) untypedCase {
			t.Helper()
			addr, roots := tlsHijackProxy(t)
			return untypedCase{
				pc: proxyCase{proxy: &url.URL{Scheme: "https", Host: addr}, roots: roots}, cause: httpclient.CauseReset,
				check: func(t *testing.T, err error) {
					t.Helper()
					if !errors.Is(err, io.ErrUnexpectedEOF) {
						t.Errorf("errors.Is(err, io.ErrUnexpectedEOF) = false for %q", httpclient.LogSafeError(err))
					}
				},
			}
		},
		"malformed_answer": func(t *testing.T) untypedCase {
			t.Helper()
			addr, _ := connectProxyThen(t, false, func(rw io.ReadWriter) { _, _ = io.WriteString(rw, "garbage\r\n\r\n") })
			return untypedCase{
				pc: proxyCase{proxy: &url.URL{Scheme: "http", Host: addr}}, cause: httpclient.CauseUnknown,
				check: func(t *testing.T, err error) {
					t.Helper()
					if got := httpclient.LogSafeError(err).Error(); !strings.Contains(got, "malformed HTTP response") {
						t.Errorf("LogSafeError = %q, want net/http's malformed HTTP response", got)
					}
				},
			}
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for doorName, d := range doors(t) {
				t.Run(doorName, func(t *testing.T) {
					uc := mk(t)
					err := d.run(t, uc.pc, "https://"+proxyTarget+"/")
					if err == nil {
						t.Fatal("request succeeded, want a failure")
					}
					if pce, ok := httpclient.ProxyConnectErrorOf(err); ok {
						t.Errorf("ProxyConnectErrorOf = %s, want nil, false", pce.ProxyConnectReason())
					}
					if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "proxyconnect" {
						t.Error("the error holds a proxyconnect *net.OpError")
					}
					if got := httpclient.CauseOf(err); got != uc.cause {
						t.Errorf("CauseOf = %s, want %s", got, uc.cause)
					}
					if uc.check != nil {
						uc.check(t, err)
					}
				})
			}
		})
	}
}
