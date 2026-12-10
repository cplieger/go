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
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cplieger/go/urlform"
)

// proxyHandshakeTimeout bounds the proxy's TLS and tunnel handshake when the
// dial's context has no earlier deadline, as TLSHandshakeTimeout bounds the
// origin's.
const proxyHandshakeTimeout = 10 * time.Second

// maxConnectResponse caps the bytes read for a CONNECT answer, which is a
// status line and a few headers.
const maxConnectResponse = 16 << 10

// WithProxy sends each connection through the proxy fn names, with the
// address check still on the target: the target is resolved and checked as on
// a direct dial, then reached through a tunnel to a checked IP, so the proxy
// resolves nothing. fn answers a proxy URL (http, https or socks5) or nil for
// a direct dial. It is asked per new connection, not per request, and must
// depend on the URL alone; a changed answer reaches new connections only.
// The README's "Outbound proxy" section has the rules. A nil fn is ignored.
func WithProxy(fn func(*http.Request) (*url.URL, error)) TransportOption {
	return func(c *transportConfig) {
		if fn != nil {
			c.proxy = fn
		}
	}
}

// WithProxyTLS sets the TLS configuration for an https proxy, copied when the
// option is applied. Without it the proxy's certificate is verified against
// the system roots. An empty ServerName takes the proxy URL's host. A nil
// config is ignored.
func WithProxyTLS(cfg *tls.Config) TransportOption {
	return func(c *transportConfig) {
		if cfg != nil {
			c.proxyTLS = cfg.Clone()
		}
	}
}

// WithFixedHosts names the hosts a proxy reaches by name: the tunnel names
// the host, which is not resolved or checked client-side, so a proxy allowing
// by name admits it. Any other host, a redirect off the list included, takes
// the checked-IP tunnel. The set must be fixed in code, never filled from a
// setting, a request or an upstream answer. Entries match ignoring ASCII case
// and one trailing dot; one that is not a host name the address check accepts
// fails every proxied dial with [ProxyFixedHostInvalid]. Later calls replace
// the set.
func WithFixedHosts(hosts ...string) TransportOption {
	return func(c *transportConfig) {
		c.fixedHosts, c.fixedHostsInvalid = canonicalFixedHosts(hosts)
	}
}

// canonicalFixedHosts returns hosts in the form the target check accepts,
// lowercase without the trailing dot, and whether any entry is refused.
func canonicalFixedHosts(hosts []string) ([]string, bool) {
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		name, err := normalizeHostForValidation(h)
		if err != nil || canonicalHostError(name) != nil {
			return nil, true
		}
		out = append(out, strings.ToLower(name))
	}
	return out, false
}

// ProxyReason names why a dial through a proxy failed. Its String is the
// snake_case label the error and the log line carry.
type ProxyReason int

const (
	// ProxyFuncFailed means the WithProxy function returned an error, which
	// is dropped because it can quote the proxy URL.
	ProxyFuncFailed ProxyReason = iota + 1
	// ProxySchemeAmbiguous means the function named different proxies for
	// http and https on a port other than 80 and 443. Name the same proxy
	// for both, or answer nil for that port.
	ProxySchemeAmbiguous
	// ProxyInvalidURL means the proxy URL has an unusable host or port, a
	// path, query or fragment, or userinfo its protocol cannot carry.
	ProxyInvalidURL
	// ProxySchemeRefused means the scheme is not http, https or socks5.
	// socks5h is refused: the proxy would resolve the target unchecked.
	ProxySchemeRefused
	// ProxyLookupFailed means the proxy's host name did not resolve.
	ProxyLookupFailed
	// ProxyDialFailed means no address of the proxy took the connection.
	ProxyDialFailed
	// ProxyTLSFailed means the TLS handshake with an https proxy failed, an
	// untrusted certificate included.
	ProxyTLSFailed
	// ProxyTimeout means the proxy handshake outlived the dial's deadline or
	// 10 seconds.
	ProxyTimeout
	// ProxyAuthRequired means the proxy asked for credentials or refused the
	// ones sent.
	ProxyAuthRequired
	// ProxyRefused means the proxy refused the tunnel.
	ProxyRefused
	// ProxyClosed means the proxy closed the connection before the tunnel
	// opened.
	ProxyClosed
	// ProxyBadResponse means the proxy's answer was malformed, over the size
	// limit, or followed by data before the client spoke.
	ProxyBadResponse
	// ProxyFixedHostInvalid means a WithFixedHosts entry is not a host name
	// the address check accepts, or is too long for the proxy's protocol.
	ProxyFixedHostInvalid
)

var proxyReasonNames = [...]string{
	ProxyFuncFailed:       "func_failed",
	ProxySchemeAmbiguous:  "proxy_scheme_ambiguous",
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
}

// String returns the reason's snake_case label, or ProxyReason(n) for a value
// outside the constants.
func (r ProxyReason) String() string {
	if r >= ProxyFuncFailed && int(r) < len(proxyReasonNames) {
		return proxyReasonNames[r]
	}
	return "ProxyReason(" + strconv.Itoa(int(r)) + ")"
}

// ProxyError is a failure at the proxy. It holds the proxy's host and port,
// once its URL passed validation, and the reason, never the URL or its
// userinfo. A refusal of the target is an *Error, as on a direct dial.
type ProxyError struct {
	cause  *causeHolder
	addr   string
	Reason ProxyReason
}

// Error renders "ssrf proxy <host>:<port>: <reason>", or "ssrf proxy:
// <reason>" when the URL was unusable.
func (e *ProxyError) Error() string {
	if e.addr == "" {
		return "ssrf proxy: " + e.Reason.String()
	}
	return "ssrf proxy " + e.addr + ": " + e.Reason.String()
}

// Unwrap returns the network, TLS or lookup error behind the failure, and nil
// where the cause would be text from the proxy function or the proxy's answer.
func (e *ProxyError) Unwrap() error { return e.cause.unwrap() }

// proxyTarget is a validated proxy URL. addr is host and port joined, the
// only part of the URL an error or log line may carry.
type proxyTarget struct {
	scheme, host, addr, user, pass string
	socksAuth                      []byte
	port                           uint16
	auth                           bool
}

const schemeSOCKS5 = "socks5"

// proxySchemes are the schemes a proxy URL may carry, each with its default
// port.
var proxySchemes = []struct {
	name string
	port uint16
}{{"http", 80}, {"https", 443}, {schemeSOCKS5, 1080}}

// parseProxyURL validates u, returning the target, or nil and the reason it
// is unusable.
func parseProxyURL(u *url.URL) (*proxyTarget, ProxyReason) {
	pt := &proxyTarget{}
	for _, s := range proxySchemes {
		if urlform.EqualASCIIFold(u.Scheme, s.name) {
			pt.scheme, pt.port = s.name, s.port
		}
	}
	if pt.scheme == "" {
		return nil, ProxySchemeRefused
	}
	pt.host = u.Hostname()
	if !validProxyHost(pt.host) || !bareProxyURL(u) {
		return nil, ProxyInvalidURL
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return nil, ProxyInvalidURL
		}
		pt.port = uint16(n)
	}
	if u.User != nil {
		pt.auth, pt.user = true, u.User.Username()
		pt.pass, _ = u.User.Password()
		if !carriesUserinfo(pt) {
			return nil, ProxyInvalidURL
		}
	}
	pt.addr = net.JoinHostPort(pt.host, strconv.Itoa(int(pt.port)))
	return pt, 0
}

// carriesUserinfo reports whether pt's protocol can send its username and
// password, building the SOCKS5 request for it. A Basic user-id has no colon
// (RFC 7617 section 2).
func carriesUserinfo(pt *proxyTarget) bool {
	if pt.scheme == schemeSOCKS5 {
		var ok bool
		pt.socksAuth, ok = socks5AuthMessage(pt.user, pt.pass)
		return ok
	}
	return !strings.Contains(pt.user, ":")
}

// bareProxyURL reports whether u has no opaque part, path, query or fragment.
func bareProxyURL(u *url.URL) bool {
	return u.Opaque == "" && (u.Path == "" || u.Path == "/") &&
		u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}

// validProxyHost reports whether h is an IP literal without a zone or a name
// whose labels the host grammar admits; unlike a target, a proxy may have a
// single-label name.
func validProxyHost(h string) bool {
	if a, err := netip.ParseAddr(h); err == nil {
		return a.Zone() == ""
	}
	name := strings.TrimSuffix(h, ".")
	if name == "" || len(name) > maxDNSName {
		return false
	}
	labels := strings.Split(name, ".")
	for _, l := range labels {
		if hostLabelError(name, l) != nil {
			return false
		}
	}
	return !endsInNumber(labels[len(labels)-1])
}

// proxyDialer is SafeTransport's DialContext under WithProxy. direct is the
// guarded direct dial it hands a connection the function routes direct.
type proxyDialer struct {
	fn           func(*http.Request) (*url.URL, error)
	direct       func(ctx context.Context, network, addr string) (net.Conn, error)
	tls          *tls.Config
	dialer       *net.Dialer
	resolver     Resolver
	policy       AddressPolicy
	allowedPorts map[uint16]struct{}
	logger       *slog.Logger
	fixedHosts   []string
	fixedInvalid bool
	denyKind     ErrorKind
}

func (p *proxyDialer) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return p.direct(ctx, network, addr)
	}
	if portErr := checkAllowedPort(p.allowedPorts, p.logger, host, port, "dial"); portErr != nil {
		return nil, portErr
	}
	// checkAllowedPort has parsed the port, so this parse cannot fail.
	portNum, _ := strconv.ParseUint(port, 10, 16)
	u, perr := p.choose(ctx, host, port)
	if perr != nil {
		return nil, perr
	}
	if u == nil {
		return p.direct(ctx, network, addr)
	}
	pt, reason := parseProxyURL(u)
	if reason != 0 {
		return nil, p.fail(ctx, reason, "", nil)
	}
	if p.fixedInvalid {
		return nil, p.fail(ctx, ProxyFixedHostInvalid, pt.addr, nil)
	}
	if name := p.fixedName(host); name != "" {
		return p.tunnel(ctx, pt, name, uint16(portNum))
	}
	safe, err := resolveAndValidate(ctx, p.resolver, p.policy, p.logger, host, p.denyKind)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, ip := range capDialList(p.logger, safe) {
		if ctx.Err() != nil {
			return nil, dialAborted(ctx, p.logger)
		}
		conn, tunnelErr := p.tunnel(ctx, pt, ip.String(), uint16(portNum))
		if tunnelErr == nil {
			return conn, nil
		}
		lastErr = tunnelErr
	}
	return nil, lastErr
}

// fixedName returns the WithFixedHosts entry host names, or "" when it names
// none.
func (p *proxyDialer) fixedName(host string) string {
	name, err := normalizeHostForValidation(host)
	if err != nil {
		return ""
	}
	for _, f := range p.fixedHosts {
		if urlform.EqualASCIIFold(name, f) {
			return f
		}
	}
	return ""
}

// choose asks fn about both schemes because a dial never learns its request's
// scheme. The answer depends on host and port alone, and net/http pools idle
// connections by scheme, host and port, so every pooled connection under one
// key was opened under the same answer.
func (p *proxyDialer) choose(ctx context.Context, host, port string) (*url.URL, *ProxyError) {
	authority := net.JoinHostPort(host, port)
	viaHTTP, errHTTP := p.fn(probeRequest(ctx, "http", authority))
	viaHTTPS, errHTTPS := p.fn(probeRequest(ctx, "https", authority))
	switch {
	case errHTTP != nil || errHTTPS != nil:
		return nil, p.fail(ctx, ProxyFuncFailed, "", nil)
	case sameProxy(viaHTTP, viaHTTPS), port == "80":
		return viaHTTP, nil
	case port == "443":
		return viaHTTPS, nil
	}
	return nil, p.fail(ctx, ProxySchemeAmbiguous, "", nil)
}

// probeRequest is the GET request for scheme://authority/ the proxy function
// is asked about.
func probeRequest(ctx context.Context, scheme, authority string) *http.Request {
	req := &http.Request{
		Method:     http.MethodGet,
		URL:        &url.URL{Scheme: scheme, Host: authority, Path: "/"},
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     make(http.Header),
		Host:       authority,
	}
	return req.WithContext(ctx)
}

// sameProxy reports whether a and b name the same proxy, or are both nil.
func sameProxy(a, b *url.URL) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.String() == b.String()
}

// tunnel opens one tunnel through the proxy to host, a checked IP or a fixed
// host name, and port.
func (p *proxyDialer) tunnel(ctx context.Context, pt *proxyTarget, host string, port uint16) (net.Conn, error) {
	conn, reason, cause := p.open(ctx, pt, host, port)
	if reason == 0 {
		return conn, nil
	}
	if ctx.Err() != nil {
		return nil, dialAborted(ctx, p.logger)
	}
	return nil, p.fail(ctx, reason, pt.addr, cause)
}

// open dials the proxy and runs its handshake under one deadline, closing the
// connection on failure.
func (p *proxyDialer) open(ctx context.Context, pt *proxyTarget, host string, port uint16) (net.Conn, ProxyReason, error) {
	raw, reason, cause := p.dialProxy(ctx, pt)
	if reason != 0 {
		return nil, reason, cause
	}
	deadline := time.Now().Add(proxyHandshakeTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = raw.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = raw.SetDeadline(time.Unix(1, 0)) })
	conn, reason, cause := p.handshake(ctx, raw, pt, host, port)
	if !stop() && reason == 0 {
		reason = ProxyTimeout
	}
	if reason != 0 {
		_ = raw.Close()
		return nil, reason, cause
	}
	_ = raw.SetDeadline(time.Time{})
	return conn, 0, nil
}

// dialProxy connects to the proxy. Its socket hook admits the proxy's address
// alone, which is the only address the target policy does not judge.
func (p *proxyDialer) dialProxy(ctx context.Context, pt *proxyTarget) (net.Conn, ProxyReason, error) {
	ips, err := p.proxyIPs(ctx, pt.host)
	if err != nil {
		return nil, ProxyLookupFailed, err
	}
	var lastErr error
	for _, ip := range capDialList(p.logger, ips) {
		want := netip.AddrPortFrom(ip, pt.port)
		d := *p.dialer
		d.ControlContext = nil
		d.Control = onlyProxyAddr(want)
		conn, dialErr := d.DialContext(ctx, "tcp", want.String())
		if dialErr == nil {
			return conn, 0, nil
		}
		lastErr = dialErr
	}
	return nil, ProxyDialFailed, lastErr
}

// proxyIPs returns the proxy host's addresses, resolved with the transport's
// resolver under the target lookup's 5-second budget.
func (p *proxyDialer) proxyIPs(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a.Unmap()}, nil
	}
	dnsCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	ips, err := p.resolver.LookupNetIP(dnsCtx, "ip", host)
	cancel()
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	out := make([]netip.Addr, len(ips))
	for i, ip := range ips {
		out[i] = ip.Unmap()
	}
	return out, nil
}

var errNotProxyAddr = errors.New("ssrf proxy: socket address is not the proxy's")

// onlyProxyAddr is the proxy dial's Control hook, admitting a TCP socket to
// want and nothing else.
func onlyProxyAddr(want netip.AddrPort) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, _ syscall.RawConn) error {
		got, err := netip.ParseAddrPort(address)
		if err != nil || (network != "tcp4" && network != "tcp6") ||
			netip.AddrPortFrom(got.Addr().Unmap(), got.Port()) != want {
			return errNotProxyAddr
		}
		return nil
	}
}

// handshake opens the tunnel to host and port on conn, returning the
// connection the transport speaks to the origin over.
func (p *proxyDialer) handshake(ctx context.Context, conn net.Conn, pt *proxyTarget, host string, port uint16) (net.Conn, ProxyReason, error) {
	if pt.scheme == schemeSOCKS5 {
		reason, cause := socks5Connect(conn, pt, host, port)
		return conn, reason, cause
	}
	if pt.scheme == "https" {
		tc := tls.Client(conn, p.proxyTLSConfig(pt.host))
		if err := tc.HandshakeContext(ctx); err != nil {
			if ioReason(err) == ProxyTimeout {
				return nil, ProxyTimeout, err
			}
			return nil, ProxyTLSFailed, err
		}
		conn = tc
	}
	reason, cause := httpConnect(conn, pt, net.JoinHostPort(host, strconv.Itoa(int(port))))
	return conn, reason, cause
}

// proxyTLSConfig is the https proxy's TLS configuration for host. NextProtos
// is cleared because CONNECT is spoken over HTTP/1.1.
func (p *proxyDialer) proxyTLSConfig(host string) *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if p.tls != nil {
		cfg = p.tls.Clone()
	}
	if cfg.ServerName == "" {
		cfg.ServerName = host
	}
	cfg.NextProtos = nil
	return cfg
}

// httpConnect sends CONNECT target and reads the answer through a bounded
// reader. Any status but 2xx is a refusal (RFC 9110 section 9.3.6).
func httpConnect(conn net.Conn, pt *proxyTarget, target string) (ProxyReason, error) {
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if pt.auth {
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(pt.user+":"+pt.pass)) + "\r\n"
	}
	if _, err := io.WriteString(conn, req+"\r\n"); err != nil {
		return ioReason(err), err
	}
	lr := &io.LimitedReader{R: conn, N: maxConnectResponse}
	br := bufio.NewReader(lr)
	tp := textproto.NewReader(br)
	line, err := tp.ReadLine()
	if err == nil {
		_, err = tp.ReadMIMEHeader()
	}
	if err != nil {
		return readReason(lr, err)
	}
	proto, rest, _ := strings.Cut(line, " ")
	code, _, _ := strings.Cut(rest, " ")
	status, convErr := strconv.Atoi(code)
	switch {
	case !strings.HasPrefix(proto, "HTTP/1.") || len(code) != 3 || convErr != nil:
		return ProxyBadResponse, nil
	case status == http.StatusProxyAuthRequired:
		return ProxyAuthRequired, nil
	case status/100 != 2:
		return ProxyRefused, nil
	case br.Buffered() > 0:
		// Neither TLS nor HTTP/1.1 has the server speak first, so a byte
		// already buffered is not the origin's.
		return ProxyBadResponse, nil
	}
	return 0, nil
}

// readReason classifies a failed read of the proxy's answer. A parse error is
// dropped because its text quotes the proxy's answer.
func readReason(lr *io.LimitedReader, err error) (ProxyReason, error) {
	var ne net.Error
	switch {
	case lr.N == 0:
		return ProxyBadResponse, nil
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.As(err, &ne):
		return ioReason(err), err
	}
	return ProxyBadResponse, nil
}

// ioReason classifies an I/O error on the proxy connection.
func ioReason(err error) ProxyReason {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return ProxyTimeout
	}
	return ProxyClosed
}

// fail logs the failure's reason and returns its error. A network fault logs
// at Debug, as a direct dial failure does; the rest are refusals at Warn.
func (p *proxyDialer) fail(ctx context.Context, r ProxyReason, addr string, cause error) *ProxyError {
	level := slog.LevelWarn
	switch r {
	case ProxyLookupFailed, ProxyDialFailed, ProxyTimeout, ProxyClosed:
		level = slog.LevelDebug
	}
	orDefault(p.logger).Log(ctx, level, "ssrf proxy failed", "reason", r.String())
	return &ProxyError{Reason: r, addr: addr, cause: holdCause(cause)}
}
