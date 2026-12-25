package ssrf

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/core/link"
	"github.com/cplieger/go/outbound/internal/proxyrule"
)

const (
	// proxyHandshakeTimeout bounds the talk with a proxy once it is connected.
	proxyHandshakeTimeout = 10 * time.Second

	// maxConnectResponse is how much of a CONNECT answer is read.
	maxConnectResponse = 16 << 10
)

// WithProxy sends each new connection through the http, https or socks5 proxy
// that fn names, or directly when it answers nil. Every request goes through a
// tunnel, http ones too, so the proxy must allow CONNECT to each allowed port.
// The proxy is given a checked address, or a name of [WithFixedHosts]; the
// proxy's own address is the app's setting and is not checked.
//
// fn is asked once per new connection, about scheme://host:port/, and must
// decide by the URL alone, since later requests share the connection. TLS to
// the server runs inside the dial, so a request that needs HTTP/1, such as an
// Upgrade, can fail against an HTTP/2 server: turn HTTP/2 off for such a client.
func WithProxy(fn func(*http.Request) (*url.URL, error)) TransportOption {
	return func(g *guard) {
		if fn != nil {
			g.proxy = fn
		}
	}
}

// WithProxyTLS sets the TLS configuration for an https proxy, copied here.
// Without it the system's roots and the proxy URL's host are used.
func WithProxyTLS(cfg *tls.Config) TransportOption {
	return func(g *guard) {
		if cfg != nil {
			g.proxyTLS = cfg.Clone()
		}
	}
}

// WithFixedHosts names hosts the proxy is asked for by name, unresolved and
// unchecked, for a proxy that allows by name. An entry with a leading dot is for
// every name below it, not for itself. Fix the list in code: never fill it from
// a setting, a request or an answer. An entry that is no public host name fails
// every connection through the proxy with [ProxyFixedHostInvalid].
func WithFixedHosts(hosts ...string) TransportOption {
	return func(g *guard) {
		g.fixed, g.fixedBad = nil, false
		for _, h := range hosts {
			name := strings.TrimSuffix(h, ".")
			g.fixedBad = g.fixedBad || checkName(strings.TrimPrefix(name, ".")) != nil
			g.fixed = append(g.fixed, link.Lower(name))
		}
	}
}

// fixedName returns host in lowercase when [WithFixedHosts] lists it, else "".
func (g *guard) fixedName(host string) string {
	name := link.Lower(strings.TrimSuffix(host, "."))
	for _, f := range g.fixed {
		listed := name == f || strings.HasPrefix(f, ".") && strings.HasSuffix(name, f)
		if listed && checkName(name) == nil {
			return name
		}
	}
	return ""
}

// ProxyReason names why a connection through a proxy failed.
type ProxyReason int

const (
	// ProxyFuncFailed means the [WithProxy] function returned an error. It is
	// dropped, because it can quote the proxy's password.
	ProxyFuncFailed ProxyReason = iota + 1
	// ProxyInvalidURL means the proxy URL is malformed.
	ProxyInvalidURL
	// ProxySchemeRefused means the scheme is not http, https or socks5 in
	// lowercase. A socks5h proxy would resolve the name itself, unchecked.
	ProxySchemeRefused
	// ProxyLookupFailed means the proxy's name did not resolve.
	ProxyLookupFailed
	// ProxyDialFailed means nothing took the connection at the proxy.
	ProxyDialFailed
	// ProxyTLSFailed means the TLS handshake with an https proxy failed.
	ProxyTLSFailed
	// ProxyTimeout means the proxy did not open the tunnel in time.
	ProxyTimeout
	// ProxyAuthRequired means the proxy wants a login or refused the one sent.
	ProxyAuthRequired
	// ProxyRefused means the proxy refused the tunnel, in a way another try does
	// not change.
	ProxyRefused
	// ProxyClosed means the proxy closed the connection before the tunnel was
	// open.
	ProxyClosed
	// ProxyBadResponse means the proxy's answer was malformed or too long, or
	// data followed it before the client spoke.
	ProxyBadResponse
	// ProxyFixedHostInvalid means a [WithFixedHosts] entry is no public host
	// name.
	ProxyFixedHostInvalid
	// ProxyUnavailable means the proxy failed on its side, most often because it
	// did not reach the server: a 5xx another try can change, or the SOCKS5
	// reply for it.
	ProxyUnavailable
)

var proxyReasonNames = [...]string{
	ProxyFuncFailed:       "func_failed",
	ProxyInvalidURL:       "invalid_url",
	ProxySchemeRefused:    "scheme_refused",
	ProxyLookupFailed:     "lookup_failed",
	ProxyDialFailed:       "dial_failed",
	ProxyTLSFailed:        "tls_failed",
	ProxyTimeout:          "timeout",
	ProxyAuthRequired:     "auth_required",
	ProxyRefused:          "refused",
	ProxyClosed:           "closed",
	ProxyBadResponse:      "bad_response",
	ProxyFixedHostInvalid: "fixed_host_invalid",
	ProxyUnavailable:      "unavailable",
}

// String returns the reason's snake_case name.
func (r ProxyReason) String() string {
	if r >= ProxyFuncFailed && int(r) < len(proxyReasonNames) {
		return proxyReasonNames[r]
	}
	return "ProxyReason(" + strconv.Itoa(int(r)) + ")"
}

// ProxyError is a failure at the proxy. Its text is the reason and, once the
// proxy URL passed the check, the proxy's host and port, never the login. A refusal of the
// server's address is an *[Error], as without a proxy.
type ProxyError struct {
	cause  error
	addr   string
	Reason ProxyReason
}

func (e *ProxyError) Error() string {
	if e.addr == "" {
		return "ssrf proxy: " + e.Reason.String()
	}
	return "ssrf proxy " + e.addr + ": " + e.Reason.String()
}

// Unwrap returns the network or TLS error behind the failure, nil when the
// cause would be the proxy's own words.
func (e *ProxyError) Unwrap() error { return e.cause }

// IsTransient tells a retry loop whether another try may help.
func (e *ProxyError) IsTransient() bool {
	switch e.Reason {
	case ProxyLookupFailed, ProxyDialFailed, ProxyTimeout, ProxyClosed, ProxyUnavailable:
		return true
	}
	return false
}

// LogSafe marks an error whose text holds no password and nothing a stranger
// wrote.
func (*ProxyError) LogSafe() {}

// proxyTarget is a proxy URL that passed the check.
type proxyTarget struct {
	user               *url.Userinfo
	scheme, host, addr string
	port               uint16
}

// CheckProxyURL reports whether [WithProxy] can use u, with no network call: nil,
// or the *[ProxyError] a connection through u would fail with. An app calls it at
// start, to refuse a bad setting there.
func CheckProxyURL(u *url.URL) error {
	if _, err := parseProxyURL(u); err != nil {
		return err
	}
	return nil
}

var proxyPorts = map[string]string{"http": "80", schemeHTTPS: "443", "socks5": "1080"}

func parseProxyURL(u *url.URL) (*proxyTarget, *ProxyError) {
	if u == nil {
		return nil, &ProxyError{Reason: ProxyInvalidURL}
	}
	broken := proxyrule.CheckURL(u)
	port, known := proxyPorts[u.Scheme]
	t := &proxyTarget{scheme: u.Scheme, host: u.Hostname(), user: u.User}
	switch {
	case broken == proxyrule.UnsupportedScheme, broken == 0 && !known:
		return nil, &ProxyError{Reason: ProxySchemeRefused}
	case broken != 0, strings.Contains(t.host, "%"): // a zone names an interface of this host
		return nil, &ProxyError{Reason: ProxyInvalidURL}
	}
	if u.Port() != "" {
		port = u.Port()
	}
	n, _ := strconv.ParseUint(port, 10, 16) // CheckURL read it
	t.port, t.addr = uint16(n), net.JoinHostPort(t.host, port)
	return t, nil
}

// proxyDialer holds the dials of a transport with [WithProxy]. It reads tr's TLS
// fields at each dial, so a change made to them after SafeTransport counts.
type proxyDialer struct {
	*guard
	tr *http.Transport
}

// dialHTTP is the transport's DialContext. Beside a DialTLSContext, net/http
// calls it for http only, so each of the two knows its scheme.
func (p *proxyDialer) dialHTTP(ctx context.Context, network, addr string) (net.Conn, error) {
	return p.route(ctx, "http", network, addr)
}

// dialTLS is the transport's DialTLSContext: the tunnel, then TLS with the
// server inside it.
func (p *proxyDialer) dialTLS(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, err := p.route(ctx, schemeHTTPS, network, addr)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if p.tr.TLSClientConfig != nil {
		cfg = p.tr.TLSClientConfig.Clone()
	}
	if cfg.ServerName == "" {
		cfg.ServerName, _, _ = net.SplitHostPort(addr)
	}
	if p.tr.TLSNextProto["h2"] == nil {
		// net/http speaks HTTP/2 on this connection only when it set that up.
		cfg.NextProtos = slices.DeleteFunc(slices.Clone(cfg.NextProtos), func(s string) bool { return s == "h2" })
	}
	tc, err := handshake(ctx, conn, cfg, p.tr.TLSHandshakeTimeout)
	if err != nil {
		return nil, originTLSError(err)
	}
	return tc, nil
}

// route connects to addr directly or through the proxy the app names.
func (p *proxyDialer) route(ctx context.Context, scheme, network, addr string) (net.Conn, error) {
	host, port, err := p.splitAddr(ctx, "dial", addr)
	if err != nil {
		return nil, err
	}
	asked := &http.Request{Method: http.MethodGet, URL: &url.URL{Scheme: scheme, Host: addr, Path: "/"}, Host: addr, Header: http.Header{}}
	u, err := p.proxy(asked.WithContext(ctx))
	if err != nil {
		return nil, p.failed(ctx, &ProxyError{Reason: ProxyFuncFailed})
	}
	if u == nil {
		return p.dial(ctx, network, addr)
	}
	t, bad := parseProxyURL(u)
	if bad != nil {
		return nil, p.failed(ctx, bad)
	}
	if p.fixedBad {
		return nil, p.failed(ctx, &ProxyError{Reason: ProxyFixedHostInvalid, addr: t.addr})
	}
	if name := p.fixedName(host); name != "" {
		return p.tunnel(ctx, t, []string{name}, port)
	}
	ips, err := p.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	var targets []string
	for _, ip := range p.first(ctx, ips) {
		if network == "tcp" || ip.Is4() == (network == "tcp4") {
			targets = append(targets, ip.String())
		}
	}
	if len(targets) == 0 {
		return nil, &dialError{msg: "dial: no address of the network's family"}
	}
	return p.tunnel(ctx, t, targets, port)
}

// tunnel opens a tunnel to the first of targets the proxy reaches. They share
// the dial's time as the addresses of a direct dial do.
func (p *proxyDialer) tunnel(ctx context.Context, t *proxyTarget, targets []string, port uint16) (net.Conn, error) {
	ips, err := p.proxyIPs(ctx, t.host)
	if err != nil {
		if ctx.Err() != nil {
			return nil, dialEnded(ctx)
		}
		return nil, p.failed(ctx, &ProxyError{Reason: ProxyLookupFailed, addr: t.addr, cause: err})
	}
	deadline := dialDeadline(ctx, &p.dialer)
	var last error
	for i, target := range targets {
		attempt, cancel := shareOf(ctx, deadline, len(targets)-i)
		conn, asked, bad := p.open(attempt, t, ips, net.JoinHostPort(target, strconv.Itoa(int(port))))
		cancel()
		if bad == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, dialEnded(ctx)
		}
		bad.addr = t.addr
		last = p.failed(ctx, bad)
		if !asked {
			break // the proxy failed before it heard of the target
		}
	}
	return nil, last
}

// proxyIPs returns the proxy's addresses.
func (p *proxyDialer) proxyIPs(ctx context.Context, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{ip.Unmap()}, nil
	}
	return p.lookup(ctx, host)
}

// open connects to the proxy and asks it for a tunnel to target. asked reports
// a failure that another target may not meet. The end of ctx closes the
// connection, so no read or write outlasts it, whatever the connection makes of
// a deadline.
func (p *proxyDialer) open(ctx context.Context, t *proxyTarget, ips []netip.Addr, target string) (_ net.Conn, asked bool, _ *ProxyError) {
	d := p.dialer
	d.Control, d.ControlContext = nil, nil // the proxy's address is the app's own choice
	conn, err := dialEach(ctx, &d, "tcp", p.first(ctx, ips), t.port)
	if err != nil {
		return nil, false, &ProxyError{Reason: ProxyDialFailed, cause: err}
	}
	ctx, cancel := context.WithTimeout(ctx, proxyHandshakeTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	talked, asked, bad := p.talk(ctx, conn, t, target)
	if !stop() {
		return nil, asked, &ProxyError{Reason: ProxyTimeout, cause: os.ErrDeadlineExceeded}
	}
	if bad != nil {
		_ = conn.Close()
		return nil, asked && bad.Reason != ProxyAuthRequired && bad.Reason != ProxyBadResponse, bad
	}
	return talked, true, nil
}

// talk asks for the tunnel on conn and returns the connection that leads
// through it. asked reports that the whole request was sent.
func (p *proxyDialer) talk(ctx context.Context, conn net.Conn, t *proxyTarget, target string) (_ net.Conn, asked bool, _ *ProxyError) {
	if t.scheme == "socks5" {
		if bad := socksLogin(conn, t.user); bad != nil {
			return nil, false, bad
		}
		return conn, true, socksConnect(conn, target)
	}
	if t.scheme == schemeHTTPS {
		cfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if p.proxyTLS != nil {
			cfg = p.proxyTLS.Clone()
		}
		if cfg.ServerName == "" {
			cfg.ServerName = t.host
		}
		cfg.NextProtos = nil // CONNECT is spoken in HTTP/1.1
		tc, err := handshake(ctx, conn, cfg, 0)
		if err != nil {
			return nil, false, &ProxyError{Reason: ProxyTLSFailed, cause: err}
		}
		conn = tc
	}
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if t.user != nil {
		pass, _ := t.user.Password()
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(t.user.Username()+":"+pass)) + "\r\n"
	}
	if _, err := io.WriteString(conn, req+"\r\n"); err != nil {
		return nil, false, closed(err)
	}
	return conn, true, connectAnswer(conn)
}

func closed(err error) *ProxyError { return &ProxyError{Reason: ProxyClosed, cause: err} }

// connectAnswer reads the answer to a CONNECT, nil for an open tunnel.
func connectAnswer(conn net.Conn) *ProxyError {
	limited := &io.LimitedReader{R: conn, N: maxConnectResponse}
	br := bufio.NewReader(limited)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect}) //nolint:bodyclose // the body is the tunnel
	if err != nil {
		_, broken := errors.AsType[*net.OpError](err)
		if limited.N > 0 && (broken || errors.Is(err, io.ErrUnexpectedEOF)) {
			return closed(err)
		}
		return &ProxyError{Reason: ProxyBadResponse} // err quotes the answer
	}
	switch {
	case resp.StatusCode == http.StatusProxyAuthRequired:
		return &ProxyError{Reason: ProxyAuthRequired}
	case proxyrule.RetryableStatus(resp.StatusCode):
		return &ProxyError{Reason: ProxyUnavailable}
	case resp.StatusCode/100 != 2:
		return &ProxyError{Reason: ProxyRefused}
	case br.Buffered() > 0:
		// The client speaks first in TLS and in HTTP, so this is not the server's.
		return &ProxyError{Reason: ProxyBadResponse}
	}
	return nil
}

// failed logs a proxy failure and returns it: at Warn when a setting or the
// proxy's rules are to change, at Debug when it may pass by itself.
func (p *proxyDialer) failed(ctx context.Context, e *ProxyError) error {
	level := slog.LevelWarn
	if e.IsTransient() {
		level = slog.LevelDebug
	}
	orDefault(p.logger).Log(ctx, level, "ssrf proxy failed", "reason", e.Reason.String())
	return e
}
