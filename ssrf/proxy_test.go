package ssrf

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/proxyrule"
)

// The proxy credentials are distinctive so a leak into any error or log text
// is found by a substring search.
const (
	proxyUser     = "agent-Kq4w"
	proxyPassword = "pw-Zq7rLx3vT9" // gitleaks:allow
)

var (
	publicV4 = netip.MustParseAddr("8.8.8.8")
	publicV6 = netip.MustParseAddr("2001:4860:4860::8888")
)

// connectRequest is what a test proxy saw of one CONNECT request.
type connectRequest struct{ line, host, auth string }

// String renders the Proxy-Authorization by its length, so a failed
// comparison never prints the test credentials.
func (r connectRequest) String() string {
	return fmt.Sprintf("{line:%s host:%s auth:%d bytes}", r.line, r.host, len(r.auth))
}

// basicCredential is the test credentials as a Basic Proxy-Authorization
// carries them.
var basicCredential = base64.StdEncoding.EncodeToString([]byte(proxyUser + ":" + proxyPassword))

// connectProxy is an HTTP CONNECT proxy on loopback. It records every request
// and answers with status when set, or refuseStatus (403 when unset) to the
// refuse authority, never answers the hang authority, else hands the hijacked
// connection to answer when set, else answers established (an HTTP/1.1 200
// by default) and splices the tunnel to origin, whatever address the request
// named.
type connectProxy struct {
	srv          *httptest.Server
	answer       func(net.Conn)
	origin       string
	refuse       string
	hang         string
	established  string
	seen         []connectRequest
	mu           sync.Mutex
	conns        atomic.Int32
	status       int
	refuseStatus int
}

func newConnectProxy(t *testing.T, useTLS bool, configure func(*connectProxy)) *connectProxy {
	t.Helper()
	p := &connectProxy{}
	if configure != nil {
		configure(p)
	}
	p.srv = httptest.NewUnstartedServer(http.HandlerFunc(p.serve))
	p.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	p.srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			p.conns.Add(1)
		}
	}
	if useTLS {
		p.srv.StartTLS()
	} else {
		p.srv.Start()
	}
	t.Cleanup(p.srv.Close)
	return p
}

func (p *connectProxy) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.seen = append(p.seen, connectRequest{
		line: r.Method + " " + r.RequestURI + " " + r.Proto,
		host: r.Host, auth: r.Header.Get("Proxy-Authorization"),
	})
	p.mu.Unlock()
	if p.status != 0 {
		w.WriteHeader(p.status)
		return
	}
	if r.RequestURI == p.refuse {
		w.WriteHeader(cmp.Or(p.refuseStatus, http.StatusForbidden))
		return
	}
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	if r.RequestURI == p.hang {
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	if p.answer != nil {
		p.answer(conn)
		return
	}
	up, err := net.Dial("tcp", p.origin)
	if err != nil {
		return
	}
	defer up.Close()
	established := p.established
	if established == "" {
		established = "HTTP/1.1 200 Connection established"
	}
	_, _ = io.WriteString(conn, established+"\r\n\r\n")
	go func() {
		_, _ = io.Copy(up, buf.Reader)
		_ = up.Close()
	}()
	_, _ = io.Copy(conn, up)
}

func (p *connectProxy) requests() []connectRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]connectRequest(nil), p.seen...)
}

// url is the proxy's URL with the test credentials.
func (p *connectProxy) url(scheme string) *url.URL {
	return &url.URL{Scheme: scheme, User: url.UserPassword(proxyUser, proxyPassword), Host: p.srv.Listener.Addr().String()}
}

func (p *connectProxy) port() uint16 {
	return p.srv.Listener.Addr().(*net.TCPAddr).AddrPort().Port()
}

// rawAnswer hands back b to the CONNECT and holds the connection open until
// the client closes it, so a failure is never read as the proxy closing.
func rawAnswer(b string) func(net.Conn) {
	return func(c net.Conn) {
		_, _ = io.WriteString(c, b)
		_, _ = io.Copy(io.Discard, c)
	}
}

// proxyAt is a WithProxy function naming u for every request.
func proxyAt(u *url.URL) func(*http.Request) (*url.URL, error) {
	return func(*http.Request) (*url.URL, error) { return u, nil }
}

// tlsOrigin is an HTTPS origin answering with the Host it was asked for, and
// a pool trusting its certificate, which names example.com and 127.0.0.1.
func tlsOrigin(t *testing.T) (*httptest.Server, *x509.CertPool, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, "origin:"+r.Host)
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, pool, &hits
}

// proxiedClient is a client on a SafeTransport built from opts that trusts
// the origin's certificate.
func proxiedClient(t *testing.T, origin *x509.CertPool, opts ...TransportOption) *http.Client {
	t.Helper()
	tr := SafeTransport(opts...)
	tr.TLSClientConfig = &tls.Config{RootCAs: origin, MinVersion: tls.VersionTLS12}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func getBody(t *testing.T, client *http.Client, target string) (string, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	if err != nil {
		t.Fatalf("Setup: NewRequest: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return string(body), err
}

// nameResolver answers the addresses listed for a name and not-found for any
// other.
type nameResolver map[string][]netip.Addr

func (m nameResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if ips, ok := m[host]; ok {
		return ips, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

// The proxy is asked for a tunnel to the checked IP, never the name, and the
// origin's certificate is still verified against the requested name, which
// the checked IP does not match.
func TestWithProxy_tunnelsToTheCheckedAddress(t *testing.T) {
	t.Parallel()
	wantAuth := "Basic " + basicCredential
	cases := map[string]struct {
		ip        netip.Addr
		proxyName bool
	}{
		"ipv4":                {ip: publicV4},
		"ipv6 is bracketed":   {ip: publicV6},
		"proxy named by host": {ip: publicV4, proxyName: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin, pool, hits := tlsOrigin(t)
			p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
			resolver := nameResolver{"example.com": {tc.ip}}
			u := p.url("http")
			if tc.proxyName {
				resolver["proxy.lan"] = []netip.Addr{netip.MustParseAddr("127.0.0.1")}
				u.Host = net.JoinHostPort("proxy.lan", strconv.Itoa(int(p.port())))
			}
			client := proxiedClient(t, pool, WithResolver(resolver), WithProxy(proxyAt(u)))

			body, err := getBody(t, client, "https://example.com/")
			if err != nil {
				t.Fatalf("GET through the proxy: %v", err)
			}
			if body != "origin:example.com" || hits.Load() != 1 {
				t.Errorf("origin answered %q after %d hits, want origin:example.com after 1", body, hits.Load())
			}
			authority := net.JoinHostPort(tc.ip.String(), "443")
			want := connectRequest{line: "CONNECT " + authority + " HTTP/1.1", host: authority, auth: wantAuth}
			if got := p.requests(); len(got) != 1 || got[0] != want {
				t.Errorf("proxy saw %+v, want exactly %+v", got, want)
			}
		})
	}
}

// A 2xx answer over HTTP/1.0 or HTTP/1.1 opens the tunnel.
func TestWithProxy_acceptsAnHTTP1Answer(t *testing.T) {
	t.Parallel()
	for name, established := range map[string]string{
		"version 1.0": "HTTP/1.0 200 Connection established",
		"version 1.1": "HTTP/1.1 204 No Content",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin, pool, _ := tlsOrigin(t)
			p := newConnectProxy(t, false, func(p *connectProxy) {
				p.origin, p.established = origin.Listener.Addr().String(), established
			})
			client := proxiedClient(t, pool, WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(proxyAt(p.url("http"))))
			if body, err := getBody(t, client, "https://example.com/"); err != nil || body != "origin:example.com" {
				t.Errorf("GET = %q, %v; want origin:example.com", body, err)
			}
		})
	}
}

// A target answering any address the policy refuses is refused before a
// connection to the proxy opens, the proxy's own address included: the
// exemption covers dialling the proxy, never a target.
func TestWithProxy_refusesAPrivateTargetBeforeTheProxy(t *testing.T) {
	t.Parallel()
	cases := map[string][]netip.Addr{
		"private":                 {netip.MustParseAddr("10.0.0.1")},
		"public then private":     {publicV4, netip.MustParseAddr("10.0.0.1")},
		"the proxy's own address": {netip.MustParseAddr("127.0.0.1")},
		"mapped loopback":         {netip.MustParseAddr("::ffff:127.0.0.1")},
	}
	for name, ips := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newConnectProxy(t, false, nil)
			tr := SafeTransport(WithResolver(&mockResolver{ips: ips}), WithProxy(proxyAt(p.url("http"))),
				WithAllowedPorts(443, p.port()))
			for _, port := range []uint16{443, p.port()} {
				conn, err := tr.DialContext(t.Context(), "tcp", net.JoinHostPort("internal.example.com", strconv.Itoa(int(port))))
				if err == nil {
					_ = conn.Close()
					t.Fatalf("dial on port %d succeeded, want a refusal", port)
				}
				if e, ok := errors.AsType[*Error](err); !ok || e.Kind != KindNonPublicIP {
					t.Errorf("dial on port %d: error = %v, want an *Error of KindNonPublicIP", port, err)
				}
			}
			if n := p.conns.Load(); n != 0 {
				t.Errorf("proxy accepted %d connections, want 0", n)
			}
		})
	}
}

// rebindResolver answers a public address on its first lookup and a private
// one on every later lookup.
type rebindResolver struct{ calls atomic.Int32 }

func (r *rebindResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	if r.calls.Add(1) == 1 {
		return []netip.Addr{publicV4}, nil
	}
	return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
}

// Every connection resolves and checks the target again, so a name that
// rebinds to a private address after its first answer never gets a tunnel to
// it.
func TestWithProxy_rebindingNeverReachesThePrivateAddress(t *testing.T) {
	t.Parallel()
	origin, _, _ := tlsOrigin(t)
	p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
	tr := SafeTransport(WithResolver(&rebindResolver{}), WithProxy(proxyAt(p.url("http"))))

	first, err := tr.DialContext(t.Context(), "tcp", "rebind.example.com:443")
	if err != nil {
		t.Fatalf("first dial: %v", err)
	}
	_ = first.Close()
	for range 2 {
		conn, err := tr.DialContext(t.Context(), "tcp", "rebind.example.com:443")
		if err == nil {
			_ = conn.Close()
			t.Fatal("dial after the rebind succeeded, want a refusal")
		}
		if _, ok := errors.AsType[*Error](err); !ok {
			t.Errorf("dial after the rebind: error = %v, want an *Error", err)
		}
	}
	want := connectRequest{
		line: "CONNECT 8.8.8.8:443 HTTP/1.1", host: "8.8.8.8:443",
		auth: "Basic " + basicCredential,
	}
	if got := p.requests(); len(got) != 1 || got[0] != want {
		t.Errorf("proxy saw %+v, want only %+v", got, want)
	}
}

// An https proxy is verified against WithProxyTLS's roots, and against the
// system roots without it, before the CONNECT is sent.
func TestWithProxy_httpsProxyVerifiesItsCertificate(t *testing.T) {
	t.Parallel()
	t.Run("private CA", func(t *testing.T) {
		t.Parallel()
		origin, pool, _ := tlsOrigin(t)
		p := newConnectProxy(t, true, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
		proxyRoots := x509.NewCertPool()
		proxyRoots.AddCert(p.srv.Certificate())
		client := proxiedClient(t, pool, WithResolver(&mockResolver{ips: []netip.Addr{publicV4}}),
			WithProxy(proxyAt(p.url("https"))), WithProxyTLS(&tls.Config{RootCAs: proxyRoots, MinVersion: tls.VersionTLS12}))
		body, err := getBody(t, client, "https://example.com/")
		if err != nil || body != "origin:example.com" {
			t.Fatalf("GET through the https proxy = %q, %v; want origin:example.com", body, err)
		}
		if got := p.requests(); len(got) != 1 || got[0].line != "CONNECT 8.8.8.8:443 HTTP/1.1" {
			t.Errorf("proxy saw %+v, want one CONNECT 8.8.8.8:443", got)
		}
	})
	t.Run("untrusted certificate", func(t *testing.T) {
		t.Parallel()
		p := newConnectProxy(t, true, nil)
		tr := SafeTransport(WithResolver(&mockResolver{ips: []netip.Addr{publicV4}}), WithProxy(proxyAt(p.url("https"))))
		conn, err := tr.DialContext(t.Context(), "tcp", "example.com:443")
		if err == nil {
			_ = conn.Close()
			t.Fatal("dial through an untrusted https proxy succeeded")
		}
		pe, ok := errors.AsType[*ProxyError](err)
		if !ok || pe.Reason != ProxyTLSFailed {
			t.Fatalf("error = %v, want a *ProxyError with reason tls_failed", err)
		}
		if _, ok := errors.AsType[x509.UnknownAuthorityError](err); !ok {
			t.Errorf("error = %v, want it to unwrap to x509.UnknownAuthorityError", err)
		}
		if got := p.requests(); len(got) != 0 {
			t.Errorf("proxy saw %+v, want no CONNECT before its certificate is trusted", got)
		}
	})
}

// proxyFailure is one way a proxied request fails. setup returns the options
// beyond the resolver, its test proxy splicing a tunnel to origin; reason 0
// means a refusal of the target, an *Error.
type proxyFailure struct {
	setup  func(t *testing.T, origin string) []TransportOption
	reason ProxyReason
}

// answering is a proxyFailure through a plain-http test proxy set up by
// configure.
func answering(reason ProxyReason, configure func(*connectProxy)) proxyFailure {
	return proxyFailure{reason: reason, setup: func(t *testing.T, origin string) []TransportOption {
		t.Helper()
		p := newConnectProxy(t, false, func(p *connectProxy) {
			p.origin = origin
			configure(p)
		})
		return []TransportOption{WithProxy(proxyAt(p.url("http")))}
	}}
}

// withProxyURL is a proxyFailure through the proxy URL edit makes of a live
// test proxy's URL.
func withProxyURL(reason ProxyReason, edit func(*url.URL)) proxyFailure {
	return proxyFailure{reason: reason, setup: func(t *testing.T, _ string) []TransportOption {
		t.Helper()
		u := newConnectProxy(t, false, nil).url("http")
		edit(u)
		return []TransportOption{WithProxy(proxyAt(u))}
	}}
}

// closedPort is a loopback address nothing listens on.
func closedPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Setup: listen: %v", err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func proxyFailures() map[string]proxyFailure {
	m := map[string]proxyFailure{
		"407":                  answering(ProxyAuthRequired, func(p *connectProxy) { p.status = http.StatusProxyAuthRequired }),
		"403":                  answering(ProxyRefused, func(p *connectProxy) { p.status = http.StatusForbidden }),
		"502":                  answering(ProxyUnavailable, func(p *connectProxy) { p.status = http.StatusBadGateway }),
		"closes":               answering(ProxyClosed, func(p *connectProxy) { p.answer = func(net.Conn) {} }),
		"not HTTP":             answering(ProxyBadResponse, func(p *connectProxy) { p.answer = rawAnswer("SSH-2.0-OpenSSH_9.9\r\n\r\n") }),
		"version 1.2":          answering(ProxyBadResponse, func(p *connectProxy) { p.answer = rawAnswer("HTTP/1.2 200 OK\r\n\r\n") }),
		"version not a number": answering(ProxyBadResponse, func(p *connectProxy) { p.answer = rawAnswer("HTTP/1.x 200 OK\r\n\r\n") }),
		"data after 200": answering(ProxyBadResponse, func(p *connectProxy) {
			p.answer = rawAnswer("HTTP/1.1 200 OK\r\n\r\nHTTP/1.1 200 OK\r\n\r\n")
		}),
		"oversized answer": answering(ProxyBadResponse, func(p *connectProxy) {
			p.answer = rawAnswer("HTTP/1.1 200 OK\r\nX-Pad: " + strings.Repeat("a", maxConnectResponse) + "\r\n\r\n")
		}),
		"silent": answering(ProxyTimeout, func(p *connectProxy) {
			p.answer = func(c net.Conn) { _, _ = io.Copy(io.Discard, c) }
		}),
		"echoes the login":         answering(ProxyBadResponse, func(p *connectProxy) { p.answer = rawAnswer(proxyUser + ":" + proxyPassword + "\r\n\r\n") }),
		"echoes the encoded login": answering(ProxyBadResponse, func(p *connectProxy) { p.answer = rawAnswer("Basic " + basicCredential + "\r\n\r\n") }),
		"407 echoes the encoded login": answering(ProxyAuthRequired, func(p *connectProxy) {
			p.answer = rawAnswer("HTTP/1.1 407 Basic " + basicCredential + "\r\n\r\n")
		}),
		"untrusted https proxy": {reason: ProxyTLSFailed, setup: func(t *testing.T, _ string) []TransportOption {
			t.Helper()
			return []TransportOption{WithProxy(proxyAt(newConnectProxy(t, true, nil).url("https")))}
		}},
		"nothing listening": {reason: ProxyDialFailed, setup: func(t *testing.T, _ string) []TransportOption {
			t.Helper()
			u := &url.URL{Scheme: "http", User: url.UserPassword(proxyUser, proxyPassword), Host: closedPort(t)}
			return []TransportOption{WithProxy(proxyAt(u))}
		}},
		"proxy name unknown": {reason: ProxyLookupFailed, setup: func(t *testing.T, _ string) []TransportOption {
			t.Helper()
			u := &url.URL{Scheme: "http", User: url.UserPassword(proxyUser, proxyPassword), Host: "proxy.invalid:3128"}
			return []TransportOption{WithProxy(proxyAt(u)), WithResolver(nameResolver{"example.com": {publicV4}})}
		}},
		"proxy URL has a path": withProxyURL(ProxyInvalidURL, func(u *url.URL) { u.Path = "/" + proxyPassword }),
		"scheme refused":       withProxyURL(ProxySchemeRefused, func(u *url.URL) { u.Scheme = "socks5h" }),
		"function fails": {reason: ProxyFuncFailed, setup: func(t *testing.T, _ string) []TransportOption {
			t.Helper()
			u := newConnectProxy(t, false, nil).url("http")
			return []TransportOption{WithProxy(func(*http.Request) (*url.URL, error) {
				return nil, fmt.Errorf("invalid proxy address %q", u.String())
			})}
		}},
		"private target": {setup: func(t *testing.T, origin string) []TransportOption {
			t.Helper()
			p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin })
			return []TransportOption{
				WithProxy(proxyAt(p.url("http"))),
				WithResolver(&mockResolver{ips: []netip.Addr{netip.MustParseAddr("10.0.0.1")}}),
			}
		}},
	}
	maps.Copy(m, socksFailures())
	return m
}

// Every proxy failure fails the request closed, with its fixed reason, and
// the origin each test proxy would splice a tunnel to is never reached. The
// silent proxy waits out the 10-second handshake bound.
func TestWithProxy_failuresFailClosed(t *testing.T) {
	t.Parallel()
	for name, tc := range proxyFailures() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin, pool, hits := tlsOrigin(t)
			opts := append([]TransportOption{WithResolver(&mockResolver{ips: []netip.Addr{publicV4}})},
				tc.setup(t, origin.Listener.Addr().String())...)
			body, err := getBody(t, proxiedClient(t, pool, opts...), "https://example.com/")
			if err == nil {
				t.Errorf("GET = %q, want a failure", body)
			}
			if tc.reason == 0 {
				if _, ok := errors.AsType[*Error](err); !ok {
					t.Errorf("error = %v, want an *Error refusing the target", err)
				}
			} else if pe, ok := errors.AsType[*ProxyError](err); !ok || pe.Reason != tc.reason {
				t.Errorf("error = %v, want a *ProxyError with reason %s", err, tc.reason)
			}
			if hits.Load() != 0 {
				t.Errorf("origin reached %d times, want 0", hits.Load())
			}
		})
	}
}

// No failure, a proxy echoing the login included, renders the proxy's
// username, password or Basic credential in any error of the chain, under %v
// or %+v, or in any log record. A failure names the text, never prints it.
func TestWithProxy_failuresNeverRenderTheCredentials(t *testing.T) {
	t.Parallel()
	secrets := map[string]string{"username": proxyUser, "password": proxyPassword, "Basic credential": basicCredential}
	for name, tc := range proxyFailures() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			opts := append([]TransportOption{WithLogger(logger), WithResolver(&mockResolver{ips: []netip.Addr{publicV4}})},
				tc.setup(t, "")...)
			_, err := getBody(t, proxiedClient(t, nil, opts...), "https://example.com/")
			if err == nil {
				t.Fatal("GET succeeded, want a failure")
			}
			texts := map[string]string{"the log": logs.String()}
			depth := 0
			for e := err; e != nil; e = errors.Unwrap(e) {
				texts[fmt.Sprintf("error %d of the chain under %%v", depth)] = e.Error()
				texts[fmt.Sprintf("error %d of the chain under %%+v", depth)] = fmt.Sprintf("%+v", e)
				depth++
			}
			for where, text := range texts {
				for what, secret := range secrets {
					if strings.Contains(text, secret) {
						t.Errorf("%s carries the proxy %s", where, what)
					}
				}
			}
			if logs.Len() == 0 {
				t.Error("no log record, want the failure logged")
			}
		})
	}
}

// A proxy URL that is not a bare scheme, host and port, or carries userinfo
// Basic or RFC 1929 cannot send, is refused without a connection to the
// proxy. The error names the proxy whenever the URL holds a valid host and
// port, the scheme's default port included.
func TestWithProxy_refusesAnUnusableProxyURL(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		edit  func(*url.URL)
		addr  string
		want  ProxyReason
		named bool
	}{
		"path":                  {edit: func(u *url.URL) { u.Path = "/proxy" }, want: ProxyInvalidURL, named: true},
		"query":                 {edit: func(u *url.URL) { u.RawQuery = "a=1" }, want: ProxyInvalidURL, named: true},
		"empty query":           {edit: func(u *url.URL) { u.ForceQuery = true }, want: ProxyInvalidURL, named: true},
		"fragment":              {edit: func(u *url.URL) { u.Fragment = "f" }, want: ProxyInvalidURL, named: true},
		"opaque":                {edit: func(u *url.URL) { u.Opaque = "x" }, want: ProxyInvalidURL, named: true},
		"no host":               {edit: func(u *url.URL) { u.Host = ":3128" }, want: ProxyInvalidURL},
		"port 0":                {edit: func(u *url.URL) { u.Host = "127.0.0.1:0" }, want: ProxyInvalidURL},
		"port over 65535":       {edit: func(u *url.URL) { u.Host = "127.0.0.1:65536" }, want: ProxyInvalidURL},
		"zone":                  {edit: func(u *url.URL) { u.Host = "[fe80::1%25lo]:3128" }, want: ProxyInvalidURL},
		"numeric last label":    {edit: func(u *url.URL) { u.Host = "proxy.123:3128" }, want: ProxyInvalidURL},
		"colon in username":     {edit: func(u *url.URL) { u.User = url.UserPassword("a:b", "pw") }, want: ProxyInvalidURL, named: true},
		"socks5 empty username": {edit: func(u *url.URL) { u.Scheme, u.User = "socks5", url.UserPassword("", "pw") }, want: ProxyInvalidURL, named: true},
		"socks5 username over 255 bytes": {
			edit: func(u *url.URL) { u.Scheme, u.User = "socks5", url.UserPassword(strings.Repeat("u", 256), "pw") },
			want: ProxyInvalidURL, named: true,
		},
		"socks5 password over 255 bytes": {
			edit: func(u *url.URL) { u.Scheme, u.User = "socks5", url.UserPassword("u", strings.Repeat("p", 256)) },
			want: ProxyInvalidURL, named: true,
		},
		"path on the default port": {
			edit: func(u *url.URL) { u.Host, u.Path = "proxy.lan", "/x" }, addr: "proxy.lan:80", want: ProxyInvalidURL,
		},
		"ftp":                     {edit: func(u *url.URL) { u.Scheme = "ftp" }, want: ProxySchemeRefused, named: true},
		"no scheme":               {edit: func(u *url.URL) { u.Scheme = "" }, want: ProxySchemeRefused, named: true},
		"socks5h on its default":  {edit: func(u *url.URL) { u.Scheme, u.Host = "socks5h", "proxy.lan" }, addr: "proxy.lan:1080", want: ProxySchemeRefused},
		"hand-built uppercase":    {edit: func(u *url.URL) { u.Scheme = "HTTP" }, want: ProxySchemeRefused, named: true},
		"unknown scheme, no port": {edit: func(u *url.URL) { u.Scheme, u.Host = "ftp", "proxy.lan" }, want: ProxySchemeRefused},
		"socks5h with a path":     {edit: func(u *url.URL) { u.Scheme, u.Path = "socks5h", "/x" }, want: ProxyInvalidURL, named: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newConnectProxy(t, false, nil)
			u := p.url("http")
			tc.edit(u)
			tr := SafeTransport(WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(proxyAt(u)))
			conn, err := tr.DialContext(t.Context(), "tcp", "example.com:443")
			if err == nil {
				_ = conn.Close()
				t.Fatal("dial succeeded, want a refusal")
			}
			want := "ssrf proxy: " + tc.want.String()
			if tc.named {
				tc.addr = p.srv.Listener.Addr().String()
			}
			if tc.addr != "" {
				want = "ssrf proxy " + tc.addr + ": " + tc.want.String()
			}
			pe, ok := errors.AsType[*ProxyError](err)
			if !ok || pe.Reason != tc.want || pe.Error() != want {
				t.Errorf("error = %v, want %s", err, want)
			}
			if n := p.conns.Load(); n != 0 {
				t.Errorf("proxy accepted %d connections, want 0", n)
			}
		})
	}
	t.Run("a bare slash is accepted", func(t *testing.T) {
		t.Parallel()
		origin, _, _ := tlsOrigin(t)
		p := newConnectProxy(t, false, func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
		u := p.url("http")
		u.Path = "/"
		tr := SafeTransport(WithResolver(&mockResolver{ips: []netip.Addr{publicV4}}), WithProxy(proxyAt(u)))
		conn, err := tr.DialContext(t.Context(), "tcp", "example.com:443")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		_ = conn.Close()
	})
}

// The table pins which failed CONNECT answers and SOCKS5 REP codes (RFC 1928
// section 6) are the proxy failing on its side, logged at Debug, and which
// are a refusal, logged at Warn. No rendering carries the status or the REP.
func TestWithProxy_answerReasons(t *testing.T) {
	t.Parallel()
	type answer struct {
		want   ProxyReason
		status int
		rep    byte
	}
	cases := map[string]answer{
		"connect 500": {status: 500, want: ProxyUnavailable},
		"connect 501": {status: 501, want: ProxyRefused},
		"connect 502": {status: 502, want: ProxyUnavailable},
		"connect 503": {status: 503, want: ProxyUnavailable},
		"connect 504": {status: 504, want: ProxyUnavailable},
		"connect 599": {status: 599, want: ProxyUnavailable},
		"connect 511": {status: 511, want: ProxyRefused},
		"connect 302": {status: 302, want: ProxyRefused},
		"connect 400": {status: 400, want: ProxyRefused},
		"connect 403": {status: 403, want: ProxyRefused},
		"connect 404": {status: 404, want: ProxyRefused},
		"connect 451": {status: 451, want: ProxyRefused},
		"connect 407": {status: 407, want: ProxyAuthRequired},
		"socks5 0x01": {rep: 0x01, want: ProxyUnavailable},
		"socks5 0x02": {rep: 0x02, want: ProxyRefused},
		"socks5 0x03": {rep: 0x03, want: ProxyUnavailable},
		"socks5 0x04": {rep: 0x04, want: ProxyUnavailable},
		"socks5 0x05": {rep: 0x05, want: ProxyUnavailable},
		"socks5 0x06": {rep: 0x06, want: ProxyUnavailable},
		"socks5 0x07": {rep: 0x07, want: ProxyRefused},
		"socks5 0x08": {rep: 0x08, want: ProxyRefused},
		"socks5 0x09": {rep: 0x09, want: ProxyRefused},
		"socks5 0xff": {rep: 0xff, want: ProxyRefused},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var u *url.URL
			if tc.status != 0 {
				u = newConnectProxy(t, false, func(p *connectProxy) { p.status = tc.status }).url("http")
			} else {
				u = newSOCKSProxy(t, func(s *socksProxy) { s.rep = tc.rep }).url(false)
			}
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			tr := SafeTransport(WithLogger(logger), WithResolver(nameResolver{"example.com": {publicV4}}), WithProxy(proxyAt(u)))
			conn, err := tr.DialContext(t.Context(), "tcp", "example.com:443")
			if err == nil {
				_ = conn.Close()
				t.Fatal("dial succeeded, want a failure")
			}
			if pe, ok := errors.AsType[*ProxyError](err); !ok || pe.Reason != tc.want {
				t.Errorf("error = %v, want a *ProxyError with reason %s", err, tc.want)
			}
			wantLevel := slog.LevelWarn
			if tc.want == ProxyUnavailable {
				wantLevel = slog.LevelDebug
			}
			var failed []string
			for line := range strings.Lines(logs.String()) {
				var rec struct{ Level, Msg, Reason string }
				if jsonErr := json.Unmarshal([]byte(line), &rec); jsonErr != nil {
					t.Fatalf("log line %q: %v", line, jsonErr)
				}
				if rec.Msg == "ssrf proxy failed" {
					failed = append(failed, rec.Level+" "+rec.Reason)
				}
			}
			if want := wantLevel.String() + " " + tc.want.String(); len(failed) != 1 || failed[0] != want {
				t.Errorf("ssrf proxy failed records = %q, want one %q", failed, want)
			}
			text := "ssrf proxy " + u.Host + ": " + tc.want.String()
			renderings := map[string][2]string{
				"Error": {err.Error(), text},
				"%v":    {fmt.Sprintf("%v", err), text},
				"%+v":   {fmt.Sprintf("%+v", err), text},
				"%#v":   {fmt.Sprintf("%#v", err), fmt.Sprintf("%#v", &ProxyError{Reason: tc.want, addr: u.Host})},
			}
			for verb, r := range renderings {
				if r[0] != r[1] {
					t.Errorf("%s renders %q, want %q", verb, r[0], r[1])
				}
			}
			if cause := errors.Unwrap(err); cause != nil {
				t.Errorf("Unwrap = %v, want nil: the answer is not a cause", cause)
			}
		})
	}
}

// CheckProxyURL refuses exactly the proxy URLs a WithProxy dial refuses
// before connecting, with the same reason and text, and accepts every URL
// the dial would use, with or without userinfo. Its error carries no part of
// the URL beyond the proxy's host and port.
func TestCheckProxyURL_matchesTheDial(t *testing.T) {
	t.Parallel()
	login := url.UserPassword(proxyUser, proxyPassword)
	cases := map[string]struct {
		user   *url.Userinfo
		edit   func(*url.URL)
		scheme string
		want   ProxyReason
	}{
		"http":                        {scheme: "http"},
		"http with userinfo":          {scheme: "http", user: login},
		"https":                       {scheme: "https"},
		"https with userinfo":         {scheme: "https", user: login},
		"socks5":                      {scheme: schemeSOCKS5},
		"socks5 with userinfo":        {scheme: schemeSOCKS5, user: login},
		"socks5 colon in username":    {scheme: schemeSOCKS5, user: url.UserPassword("a:"+proxyUser, proxyPassword)},
		"bare slash":                  {scheme: "http", user: login, edit: func(u *url.URL) { u.Path = "/" }},
		"hand-built uppercase scheme": {scheme: "http", user: login, edit: func(u *url.URL) { u.Scheme = "HTTP" }, want: ProxySchemeRefused},
		"socks5h": {
			scheme: schemeSOCKS5, user: login, want: ProxySchemeRefused, edit: func(u *url.URL) { u.Scheme = "socks5h" },
		},
		"ftp":      {scheme: "http", user: login, want: ProxySchemeRefused, edit: func(u *url.URL) { u.Scheme = "ftp" }},
		"path":     {scheme: "http", user: login, want: ProxyInvalidURL, edit: func(u *url.URL) { u.Path = "/" + proxyPassword }},
		"query":    {scheme: "http", user: login, want: ProxyInvalidURL, edit: func(u *url.URL) { u.RawQuery = "k=" + proxyPassword }},
		"fragment": {scheme: "http", user: login, want: ProxyInvalidURL, edit: func(u *url.URL) { u.Fragment = proxyPassword }},
		"opaque": {
			scheme: "http", user: login, want: ProxyInvalidURL, edit: func(u *url.URL) { u.Opaque = proxyPassword },
		},
		"numeric last label": {
			scheme: "http", user: login, want: ProxyInvalidURL, edit: func(u *url.URL) { u.Host = "proxy.123:3128" },
		},
		"zoned address": {
			scheme: "http", user: login, want: ProxyInvalidURL, edit: func(u *url.URL) { u.Host = "[fe80::1%25lo]:3128" },
		},
		"port 0": {scheme: "http", user: login, want: ProxyInvalidURL, edit: func(u *url.URL) { u.Host = "127.0.0.1:0" }},
		"colon in the Basic user name": {
			scheme: "https", user: url.UserPassword("a:"+proxyUser, proxyPassword), want: ProxyInvalidURL,
		},
		"socks5 username over 255 bytes": {
			scheme: schemeSOCKS5, user: url.UserPassword(strings.Repeat("u", 256), proxyPassword), want: ProxyInvalidURL,
		},
		"socks5 password over 255 bytes": {
			scheme: schemeSOCKS5, user: url.UserPassword(proxyUser, strings.Repeat(proxyPassword, 30)), want: ProxyInvalidURL,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			origin, _, _ := tlsOrigin(t)
			opts := []TransportOption{WithResolver(nameResolver{"example.com": {publicV4}})}
			var u *url.URL
			var conns *atomic.Int32
			if tc.scheme == schemeSOCKS5 {
				s := newSOCKSProxy(t, func(s *socksProxy) {
					s.origin = origin.Listener.Addr().String()
					if tc.user != nil {
						s.user = tc.user.Username()
						s.pass, _ = tc.user.Password()
					}
				})
				u, conns = s.url(false), &s.conns
			} else {
				p := newConnectProxy(t, tc.scheme == "https", func(p *connectProxy) { p.origin = origin.Listener.Addr().String() })
				u, conns = p.url(tc.scheme), &p.conns
				if tc.scheme == "https" {
					roots := x509.NewCertPool()
					roots.AddCert(p.srv.Certificate())
					opts = append(opts, WithProxyTLS(&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}))
				}
			}
			u.User = tc.user
			if tc.edit != nil {
				tc.edit(u)
			}
			checkErr := CheckProxyURL(u)
			tr := SafeTransport(append(opts, WithProxy(proxyAt(u)))...)
			conn, dialErr := tr.DialContext(t.Context(), "tcp", "example.com:443")
			if dialErr == nil {
				_ = conn.Close()
			}
			if tc.want == 0 {
				if checkErr != nil || dialErr != nil {
					t.Errorf("CheckProxyURL = %v and the dial = %v, want both nil", checkErr, dialErr)
				}
				return
			}
			checkPE, ok := checkErr.(*ProxyError)
			if !ok || checkPE.Reason != tc.want {
				t.Fatalf("CheckProxyURL = %v, want a *ProxyError with reason %s", checkErr, tc.want)
			}
			if dialPE, ok := errors.AsType[*ProxyError](dialErr); !ok || dialPE.Reason != tc.want || dialPE.Error() != checkPE.Error() {
				t.Errorf("dial error = %v, want %q as CheckProxyURL gave", dialErr, checkPE.Error())
			}
			if n := conns.Load(); n != 0 {
				t.Errorf("proxy accepted %d connections, want 0", n)
			}
			renderings := map[string]string{
				"Error": checkPE.Error(), "%v": fmt.Sprintf("%v", checkErr),
				"%+v": fmt.Sprintf("%+v", checkErr), "%#v": fmt.Sprintf("%#v", checkErr),
			}
			for verb, text := range renderings {
				if strings.Contains(text, proxyUser) || strings.Contains(text, proxyPassword) {
					t.Errorf("%s of the CheckProxyURL error carries the proxy username or password", verb)
				}
			}
		})
	}
}

func TestCheckProxyURL_nil(t *testing.T) {
	t.Parallel()
	pe, ok := CheckProxyURL(nil).(*ProxyError)
	if !ok || pe.Reason != ProxyInvalidURL || pe.Error() != "ssrf proxy: invalid_url" {
		t.Errorf("CheckProxyURL(nil) = %v, want ssrf proxy: invalid_url", pe)
	}
}

// proxyrule.CheckURL returns only a bare *proxyrule.Error today, so these
// rows feed ruleReason the errors it must still refuse if that changes.
func TestRuleReason(t *testing.T) {
	t.Parallel()
	var typedNil *proxyrule.Error
	cases := map[string]struct {
		err  error
		want ProxyReason
	}{
		"unsupported scheme":         {&proxyrule.Error{Reason: proxyrule.UnsupportedScheme}, ProxySchemeRefused},
		"wrapped unsupported scheme": {fmt.Errorf("check: %w", &proxyrule.Error{Reason: proxyrule.UnsupportedScheme}), ProxySchemeRefused},
		"another rule":               {&proxyrule.Error{Reason: proxyrule.BadHost}, ProxyInvalidURL},
		"typed nil":                  {typedNil, ProxyInvalidURL},
		"unrelated error":            {errors.New("not a rule"), ProxyInvalidURL},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := ruleReason(tc.err); got != tc.want {
				t.Errorf("ruleReason = %s, want %s", got, tc.want)
			}
		})
	}
}

// tallyResolver is a nameResolver counting its lookups.
type tallyResolver struct {
	names nameResolver
	calls atomic.Int32
}

func (r *tallyResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	r.calls.Add(1)
	return r.names.LookupNetIP(ctx, network, host)
}

// Each checked address gets its own tunnel attempt, in the resolver's order
// and up to maxDialIPs of them, as on a direct dial. A failure of the proxy
// itself ends the dial: the proxy is resolved once and a 407 is not resent.
func TestWithProxy_triesEachCheckedAddress(t *testing.T) {
	t.Parallel()
	t.Run("the second address after a refusal", func(t *testing.T) {
		t.Parallel()
		origin, _, _ := tlsOrigin(t)
		p := newConnectProxy(t, false, func(p *connectProxy) {
			p.origin, p.refuse = origin.Listener.Addr().String(), "8.8.8.8:443"
		})
		ips := []netip.Addr{publicV4, netip.MustParseAddr("8.8.4.4")}
		tr := SafeTransport(WithResolver(&mockResolver{ips: ips}), WithProxy(proxyAt(p.url("http"))))
		conn, err := tr.DialContext(t.Context(), "tcp", "example.com:443")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		_ = conn.Close()
		got := p.requests()
		if len(got) != 2 || got[0].line != "CONNECT 8.8.8.8:443 HTTP/1.1" || got[1].line != "CONNECT 8.8.4.4:443 HTTP/1.1" {
			t.Errorf("proxy saw %+v, want CONNECT 8.8.8.8:443 then 8.8.4.4:443", got)
		}
	})
	t.Run("the second address after an unavailable answer", func(t *testing.T) {
		t.Parallel()
		origin, _, _ := tlsOrigin(t)
		p := newConnectProxy(t, false, func(p *connectProxy) {
			p.origin, p.refuse, p.refuseStatus = origin.Listener.Addr().String(), "8.8.8.8:443", http.StatusBadGateway
		})
		ips := []netip.Addr{publicV4, netip.MustParseAddr("8.8.4.4")}
		tr := SafeTransport(WithResolver(&mockResolver{ips: ips}), WithProxy(proxyAt(p.url("http"))))
		conn, err := tr.DialContext(t.Context(), "tcp", "example.com:443")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		_ = conn.Close()
		if got := p.requests(); len(got) != 2 || got[1].line != "CONNECT 8.8.4.4:443 HTTP/1.1" {
			t.Errorf("proxy saw %+v, want CONNECT 8.8.8.8:443 then 8.8.4.4:443", got)
		}
	})
	t.Run("capped at maxDialIPs", func(t *testing.T) {
		t.Parallel()
		p := newConnectProxy(t, false, func(p *connectProxy) { p.status = http.StatusForbidden })
		ips := make([]netip.Addr, maxDialIPs+1)
		for i := range ips {
			ips[i] = netip.AddrFrom4([4]byte{8, 8, 8, byte(i + 1)})
		}
		tr := SafeTransport(WithResolver(&mockResolver{ips: ips}), WithProxy(proxyAt(p.url("http"))))
		_, err := tr.DialContext(t.Context(), "tcp", "example.com:443")
		if pe, ok := errors.AsType[*ProxyError](err); !ok || pe.Reason != ProxyRefused {
			t.Errorf("error = %v, want a *ProxyError with reason refused", err)
		}
		if got := p.requests(); len(got) != maxDialIPs {
			t.Errorf("proxy saw %d CONNECTs, want %d", len(got), maxDialIPs)
		}
	})
	t.Run("a 407 is not resent", func(t *testing.T) {
		t.Parallel()
		p := newConnectProxy(t, false, func(p *connectProxy) { p.status = http.StatusProxyAuthRequired })
		ips := []netip.Addr{publicV4, netip.MustParseAddr("8.8.4.4")}
		tr := SafeTransport(WithResolver(&mockResolver{ips: ips}), WithProxy(proxyAt(p.url("http"))))
		_, err := tr.DialContext(t.Context(), "tcp", "example.com:443")
		if pe, ok := errors.AsType[*ProxyError](err); !ok || pe.Reason != ProxyAuthRequired {
			t.Errorf("error = %v, want a *ProxyError with reason auth_required", err)
		}
		if got := p.requests(); len(got) != 1 || got[0].line != "CONNECT 8.8.8.8:443 HTTP/1.1" {
			t.Errorf("proxy saw %+v, want one CONNECT 8.8.8.8:443", got)
		}
	})
	t.Run("a socks5 login closed unanswered is not resent", func(t *testing.T) {
		t.Parallel()
		var logins atomic.Int32
		s := newSOCKSProxy(t, func(s *socksProxy) {
			s.answer = func(c net.Conn) {
				greeting := make([]byte, 4)
				if _, err := io.ReadFull(c, greeting); err != nil {
					return
				}
				if _, err := c.Write([]byte{socksVersion, socksUserPass}); err != nil {
					return
				}
				if _, ok := s.authenticate(c, &socksRequest{}); ok {
					logins.Add(1)
				}
			}
		})
		ips := []netip.Addr{publicV4, netip.MustParseAddr("8.8.4.4")}
		tr := SafeTransport(WithResolver(&mockResolver{ips: ips}), WithProxy(proxyAt(s.url(true))))
		_, err := tr.DialContext(t.Context(), "tcp", "example.com:443")
		if pe, ok := errors.AsType[*ProxyError](err); !ok || pe.Reason != ProxyClosed {
			t.Errorf("error = %v, want a *ProxyError with reason closed", err)
		}
		if n := logins.Load(); n != 1 {
			t.Errorf("socks5 proxy received %d logins, want 1", n)
		}
	})
	t.Run("the proxy is resolved once", func(t *testing.T) {
		t.Parallel()
		origin, _, _ := tlsOrigin(t)
		p := newConnectProxy(t, false, func(p *connectProxy) {
			p.origin, p.refuse = origin.Listener.Addr().String(), "8.8.8.8:443"
		})
		resolver := &tallyResolver{names: nameResolver{
			"example.com": {publicV4, netip.MustParseAddr("8.8.4.4")},
			"proxy.lan":   {netip.MustParseAddr("127.0.0.1")},
		}}
		u := p.url("http")
		u.Host = net.JoinHostPort("proxy.lan", strconv.Itoa(int(p.port())))
		tr := SafeTransport(WithResolver(resolver), WithProxy(proxyAt(u)))
		conn, err := tr.DialContext(t.Context(), "tcp", "example.com:443")
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		_ = conn.Close()
		if got := p.requests(); len(got) != 2 {
			t.Errorf("proxy saw %+v, want two CONNECTs", got)
		}
		if n := resolver.calls.Load(); n != 2 {
			t.Errorf("resolver asked %d times over two CONNECTs, want 2: the target and the proxy once", n)
		}
	})
}

// failingWriteConn fails its write number failOn after passing the first n
// bytes of it through.
type failingWriteConn struct {
	net.Conn
	writes, failOn, n int
}

var errWriteFailed = errors.New("write failed")

func (c *failingWriteConn) Write(b []byte) (int, error) {
	c.writes++
	if c.writes != c.failOn {
		return c.Conn.Write(b)
	}
	if c.n == 0 {
		return 0, errWriteFailed
	}
	n, _ := c.Conn.Write(b[:c.n])
	return n, errWriteFailed
}

// The tunnel request counts as sent only once the proxy has all of it, so
// tunnel stops after a failed write, empty or partial, and moves on after the
// proxy refuses a request it received whole.
func TestProxyDialer_handshakeSentOnlyAfterTheWholeRequest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		scheme     string
		failOn, n  int
		refuse     bool
		wantReason ProxyReason
		wantSent   bool
	}{
		{name: "connect write fails empty", scheme: "http", failOn: 1, wantReason: ProxyClosed},
		{name: "connect write fails part way", scheme: "http", failOn: 1, n: 8, wantReason: ProxyClosed},
		{name: "connect refused after a whole write", scheme: "http", refuse: true, wantReason: ProxyRefused, wantSent: true},
		{name: "socks5 request write fails empty", scheme: schemeSOCKS5, failOn: 2, wantReason: ProxyClosed},
		{name: "socks5 request write fails part way", scheme: schemeSOCKS5, failOn: 2, n: 4, wantReason: ProxyClosed},
		{name: "socks5 refused after a whole write", scheme: schemeSOCKS5, refuse: true, wantReason: ProxyRefused, wantSent: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client, server := net.Pipe()
			done := make(chan struct{})
			go func() {
				defer close(done)
				answerOnce(server, tc.scheme, tc.refuse)
				_, _ = io.Copy(io.Discard, server)
			}()
			t.Cleanup(func() {
				_ = client.Close()
				_ = server.Close()
				<-done
			})
			pt := &proxyTarget{scheme: tc.scheme, host: "127.0.0.1", addr: "127.0.0.1:3128", port: 3128}
			conn := &failingWriteConn{Conn: client, failOn: tc.failOn, n: tc.n}
			_, reason, sent, _ := (&proxyDialer{}).handshake(t.Context(), conn, pt, tunnelTarget{ip: publicV4}, 443)
			if reason != tc.wantReason || sent != tc.wantSent {
				t.Errorf("handshake = %v, sent %t; want %v, sent %t", reason, sent, tc.wantReason, tc.wantSent)
			}
		})
	}
}

// answerOnce plays a proxy on conn: a SOCKS5 proxy takes the greeting with no
// authentication, and when refuse is set either proxy reads the whole tunnel
// request and refuses it.
func answerOnce(conn net.Conn, scheme string, refuse bool) {
	if scheme == schemeSOCKS5 {
		if _, err := io.ReadFull(conn, make([]byte, 3)); err != nil {
			return
		}
		if _, err := conn.Write([]byte{socksVersion, socksNoAuth}); err != nil || !refuse {
			return
		}
		if _, err := io.ReadFull(conn, make([]byte, 10)); err != nil {
			return
		}
		_, _ = conn.Write([]byte{socksVersion, 0x02, 0, socksATypIPv4, 0, 0, 0, 0, 0, 0})
		return
	}
	if !refuse {
		return
	}
	if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
		return
	}
	_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\n\r\n")
}

// A proxy error names the proxy's address and its reason only.
func TestProxyError_renders(t *testing.T) {
	t.Parallel()
	e := &ProxyError{Reason: ProxyRefused, addr: "127.0.0.1:3128"}
	if got := e.Error(); got != "ssrf proxy 127.0.0.1:3128: refused" {
		t.Errorf("Error() = %q", got)
	}
	if got := ProxyUnavailable.String(); got != "unavailable" {
		t.Errorf("ProxyUnavailable.String() = %q, want unavailable", got)
	}
	if got := ProxyReason(0).String(); got != "ProxyReason(0)" {
		t.Errorf("ProxyReason(0).String() = %q", got)
	}
	seen := map[string]bool{}
	for r := ProxyFuncFailed; r <= ProxyUnavailable; r++ {
		s := r.String()
		if s == "" || strings.HasPrefix(s, "ProxyReason(") || seen[s] {
			t.Errorf("ProxyReason(%d).String() = %q, want a distinct label", int(r), s)
		}
		seen[s] = true
	}
	if got := (ProxyUnavailable + 1).String(); !strings.HasPrefix(got, "ProxyReason(") {
		t.Errorf("past the last reason String() = %q, want ProxyReason(n)", got)
	}
}
