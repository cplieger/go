package httpclient

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/cplieger/go/outbound/internal/proxyrule"
	"golang.org/x/net/http/httpproxy"
)

// TransportOption configures the transport of [New], [Transport] and
// [CATransport].
type TransportOption func(*http.Transport)

// WithProxy sends requests through the proxy that proxy names, or directly when
// it answers nil. [ProxyFunc] makes such a function from an app's settings. A
// proxy URL whose scheme is not http, https, socks5 or socks5h in lowercase
// fails the request: net/http would talk to an "HTTPS" proxy without TLS,
// password included.
func WithProxy(proxy func(*http.Request) (*url.URL, error)) TransportOption {
	return func(t *http.Transport) {
		if proxy == nil {
			return
		}
		t.Proxy = func(req *http.Request) (*url.URL, error) {
			u, err := proxy(req)
			if err == nil && u != nil && proxyrule.CheckURL(u) == proxyrule.UnsupportedScheme {
				return nil, &settingError{text: "the proxy URL is refused: " + proxyrule.UnsupportedScheme.String()}
			}
			return u, err
		}
		t.OnProxyConnectResponse = connectAnswer
		dial := t.DialContext
		t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dial(ctx, network, addr)
			if tcp, ok := conn.(*net.TCPConn); ok {
				return &connectConn{TCPConn: tcp}, err
			}
			return conn, err
		}
	}
}

// ProxyFunc makes the function for [WithProxy] from the values of HTTP_PROXY,
// HTTPS_PROXY and NO_PROXY, "" for one that is not set. localhost and loopback
// addresses are never sent to a proxy. Its error names the setting and the rule
// it breaks, never the value, which can hold a password.
func ProxyFunc(httpProxy, httpsProxy, noProxy string) (func(*http.Request) (*url.URL, error), error) {
	for _, s := range []struct{ name, value string }{{"HTTP_PROXY", httpProxy}, {"HTTPS_PROXY", httpsProxy}} {
		if s.value == "" {
			continue
		}
		if _, broken := proxyrule.ParseURL(s.value); broken != 0 {
			return nil, &settingError{text: "invalid " + s.name + ": " + broken.String()}
		}
	}
	forURL := (&httpproxy.Config{HTTPProxy: httpProxy, HTTPSProxy: httpsProxy, NoProxy: noProxy}).ProxyFunc()
	return func(req *http.Request) (*url.URL, error) { return forURL(req.URL) }, nil
}

// ProxyFromEnv is [ProxyFunc] of the usual settings http_proxy, https_proxy and
// no_proxy, or the same in capitals. lookup is os.LookupEnv.
func ProxyFromEnv(lookup func(string) (string, bool)) (func(*http.Request) (*url.URL, error), error) {
	get := func(name string) string {
		if v, _ := lookup(name); v != "" {
			return v
		}
		v, _ := lookup(strings.ToUpper(name))
		return v
	}
	return ProxyFunc(get("http_proxy"), get("https_proxy"), get("no_proxy"))
}

// ProxyConnectReason names how the way through a proxy failed.
type ProxyConnectReason int

const (
	// ProxyAuthRequired means the proxy wants a login or refused the one sent.
	ProxyAuthRequired ProxyConnectReason = iota + 1
	// ProxyRefused means the proxy does not open this connection, now or later.
	ProxyRefused
	// ProxyUnavailable means the proxy failed on its side, most often because it
	// did not reach the server. Another try may help.
	ProxyUnavailable
	// ProxyDialFailed means the proxy was not reached, or went away before it
	// answered.
	ProxyDialFailed
	// ProxyLookupFailed means the proxy's name did not resolve.
	ProxyLookupFailed
	// ProxyTLSFailed means the TLS handshake with an https proxy failed.
	ProxyTLSFailed
)

var proxyConnectReasonNames = [...]string{
	ProxyAuthRequired: "proxy_auth_required",
	ProxyRefused:      "proxy_refused",
	ProxyUnavailable:  "proxy_unavailable",
	ProxyDialFailed:   "proxy_dial_failed",
	ProxyLookupFailed: "proxy_lookup_failed",
	ProxyTLSFailed:    "proxy_tls_failed",
}

// String returns the reason's snake_case name.
func (r ProxyConnectReason) String() string {
	if r >= ProxyAuthRequired && int(r) < len(proxyConnectReasonNames) {
		return proxyConnectReasonNames[r]
	}
	return "ProxyConnectReason(" + strconv.Itoa(int(r)) + ")"
}

// ProxyConnectError is a proxy that did not open the way to the server, told
// apart from a server that failed. Its text is the reason alone. Find it with
// [ProxyConnectErrorOf]. Unwrap gives the network error behind it, if any.
type ProxyConnectError struct {
	cause  error
	reason ProxyConnectReason
}

func (e *ProxyConnectError) Error() string {
	return "httpclient: proxy connect failed: " + e.reason.String()
}

func (e *ProxyConnectError) Unwrap() error { return e.cause }

// ProxyConnectReason returns how it failed.
func (e *ProxyConnectError) ProxyConnectReason() ProxyConnectReason { return e.reason }

// Timeout reports whether the connection to the proxy timed out.
func (e *ProxyConnectError) Timeout() bool { return e.cause != nil && isTimeout(e.cause) }

// ProxyConnectErrorOf finds the failure at a proxy in err, also where net/http
// left it in an error of its own.
func ProxyConnectErrorOf(err error) (*ProxyConnectError, bool) {
	all := tree(err)
	if all == nil {
		return nil, false
	}
	if e, ok := errors.AsType[*ProxyConnectError](err); ok {
		return e, true
	}
	i := slices.IndexFunc(all, func(e error) bool {
		op, ok := e.(*net.OpError)
		return ok && (op.Op == proxyConnect || op.Op == socksConnect)
	})
	if i < 0 {
		return nil, false
	}
	op, _ := all[i].(*net.OpError)
	e := &ProxyConnectError{cause: op, reason: ProxyDialFailed}
	cause := CauseOf(op)
	switch {
	case cause == CauseDNS:
		e.reason = ProxyLookupFailed
	case cause == CauseTLS:
		e.reason = ProxyTLSFailed
	case op.Op == socksConnect && cause == CauseUnknown:
		e.reason = ProxyRefused // words of a later Go are no reason to try again
		if r, known := socksReasons[op.Err.Error()]; known {
			e.reason = r
		}
	}
	return e, true
}

// The Op of net/http's errors for a proxy it did not reach, and for a SOCKS5
// proxy that did not open the way.
const (
	proxyConnect = "proxyconnect"
	socksConnect = "socks connect"
)

// socksReasons has the words, the only thing there is, of net/http's SOCKS5
// client for what a proxy answers (net/http/socks_bundle.go).
var socksReasons = map[string]ProxyConnectReason{
	"no acceptable authentication methods":       ProxyAuthRequired,
	"username/password authentication failed":    ProxyAuthRequired,
	"invalid username/password":                  ProxyAuthRequired,
	"invalid username/password version":          ProxyAuthRequired,
	"unknown error general SOCKS server failure": ProxyUnavailable,
	"unknown error network unreachable":          ProxyUnavailable,
	"unknown error host unreachable":             ProxyUnavailable,
	"unknown error connection refused":           ProxyUnavailable,
	"unknown error TTL expired":                  ProxyUnavailable,
}

// connectAnswer judges a proxy's answer to a CONNECT. net/http opens the tunnel
// on 200 alone, and its own error for the rest quotes the proxy.
func connectAnswer(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
	switch {
	case resp.StatusCode == http.StatusOK:
		return nil
	case resp.StatusCode == http.StatusProxyAuthRequired:
		return &ProxyConnectError{reason: ProxyAuthRequired}
	case proxyrule.RetryableStatus(resp.StatusCode):
		return &ProxyConnectError{reason: ProxyUnavailable}
	}
	return &ProxyConnectError{reason: ProxyRefused}
}

// connectConn is a connection that may lead to an http proxy. When it breaks
// between a CONNECT and its answer, the proxy broke it, which net/http does not
// say: the error reads as the server's. To an https proxy the CONNECT goes
// encrypted, so there it still does.
type connectConn struct {
	*net.TCPConn
	waiting atomic.Bool // for the answer to a CONNECT
	begun   bool        // the first write, the CONNECT if there is one, is done
}

func (c *connectConn) Write(b []byte) (int, error) {
	if !c.begun {
		c.begun = true
		c.waiting.Store(bytes.HasPrefix(b, []byte("CONNECT ")))
	}
	n, err := c.TCPConn.Write(b)
	return n, c.named(err)
}

func (c *connectConn) Read(b []byte) (int, error) {
	n, err := c.TCPConn.Read(b)
	if n > 0 {
		c.waiting.Store(false)
	}
	return n, c.named(err)
}

func (c *connectConn) named(err error) error {
	if err == nil || !c.waiting.Load() {
		return err
	}
	return &net.OpError{Op: proxyConnect, Net: "tcp", Err: err}
}
