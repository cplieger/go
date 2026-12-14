package ssrf

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cplieger/go/urlform"
)

// proxyHandshakeTimeout bounds the proxy's TLS and tunnel handshake when the
// dial has no earlier deadline, as TLSHandshakeTimeout bounds the origin's.
const proxyHandshakeTimeout = 10 * time.Second

// maxConnectResponse caps the bytes read for a CONNECT answer, which is a
// status line and a few headers.
const maxConnectResponse = 16 << 10

// WithProxy sends each new connection through the http, https or socks5 proxy
// fn names, or direct when it answers nil. The target is checked as on a
// direct dial and reached through a tunnel to a checked IP, so the proxy
// resolves no host outside [WithFixedHosts]. fn is asked per new connection
// about scheme://host:port/, must depend on the URL alone, and a changed
// answer reaches new connections only. The origin's TLS runs in the dial, ALPN
// following Protocols, so an HTTP/2 server can fail an Upgrade request. A nil
// fn is ignored; docs/transport.md "Through a proxy" has the rules.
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

// WithFixedHosts names the hosts a proxy reaches by name: the tunnel names the
// requested host, unresolved, so a proxy allowing by name admits it. An entry
// with a leading dot admits each host under it that the address check accepts,
// never the bare name. Any other host, a redirect off the list included, takes
// the checked-IP tunnel. The set must be fixed in code, never from a setting, a
// request or an upstream answer; later calls replace it. Case and one trailing
// dot are ignored. An entry that, its dot aside, is not a host name the address
// check accepts fails every proxied dial with [ProxyFixedHostInvalid].
func WithFixedHosts(hosts ...string) TransportOption {
	return func(c *transportConfig) {
		c.fixedHosts, c.fixedHostsInvalid = canonicalFixedHosts(hosts)
	}
}

// canonicalFixedHosts returns hosts lowercase without the trailing dot, a
// suffix entry keeping its leading dot, and whether any entry is refused.
func canonicalFixedHosts(hosts []string) ([]string, bool) {
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		name, err := normalizeHostForValidation(h)
		if err != nil || canonicalHostError(strings.TrimPrefix(name, ".")) != nil {
			return nil, true
		}
		out = append(out, urlform.FoldHostASCII(name))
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
	// ProxyRefused means the proxy refused the tunnel: a CONNECT answer
	// other than 2xx, 407 or a retryable 5xx, or any other SOCKS5 failure
	// reply. A CONNECT 501, 505, 506, 508, 510 or 511 is refused.
	ProxyRefused
	// ProxyClosed means the proxy closed the connection before the tunnel
	// opened.
	ProxyClosed
	// ProxyBadResponse means the proxy's answer was malformed, over the size
	// limit, or followed by data before the client spoke.
	ProxyBadResponse
	// ProxyFixedHostInvalid means a WithFixedHosts entry, less any leading
	// dot, is not a host name the address check accepts.
	ProxyFixedHostInvalid
	// ProxyUnavailable means the proxy failed on its side, usually because it
	// could not reach the target: a CONNECT answer with a 5xx status other
	// than ProxyRefused's six, or a SOCKS5 general failure, network or host
	// unreachable, connection refused or TTL expired reply.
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

// String returns the reason's snake_case label, or ProxyReason(n) for a value
// outside the constants.
func (r ProxyReason) String() string {
	if r >= ProxyFuncFailed && int(r) < len(proxyReasonNames) {
		return proxyReasonNames[r]
	}
	return "ProxyReason(" + strconv.Itoa(int(r)) + ")"
}

// ProxyError is a failure at the proxy. It holds the proxy's host and port,
// whenever its URL names a valid pair, and the reason, never the URL or its
// userinfo. A refusal of the target is an *Error, as on a direct dial.
type ProxyError struct {
	cause  *causeHolder
	addr   string
	Reason ProxyReason
}

// Error renders "ssrf proxy <host>:<port>: <reason>", or "ssrf proxy:
// <reason>" when no valid host and port is known.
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

// The networks a tunnel carries.
const (
	networkTCP  = "tcp"
	networkTCP4 = "tcp4"
	networkTCP6 = "tcp6"
)

// proxySchemes are the schemes a proxy URL may name, each with its default
// port. socks5h is listed, refused, so its refusal still names the proxy.
var proxySchemes = []struct {
	name    string
	port    uint16
	refused bool
}{{"http", 80, false}, {"https", 443, false}, {schemeSOCKS5, 1080, false}, {"socks5h", 1080, true}}

// CheckProxyURL reports whether u is a proxy URL [WithProxy] can use, with
// no network call: it returns the *[ProxyError] a dial through u would fail
// with before connecting, or nil. Userinfo is optional. A nil u is
// [ProxyInvalidURL].
func CheckProxyURL(u *url.URL) error {
	if u == nil {
		return &ProxyError{Reason: ProxyInvalidURL}
	}
	if pt, reason := parseProxyURL(u); reason != 0 {
		return &ProxyError{Reason: reason, addr: pt.addr}
	}
	return nil
}

// parseProxyURL validates u, returning its target and 0, or the target and
// the reason u is unusable. The target's addr is set whenever u names a valid
// host and port, for the error to carry.
func parseProxyURL(u *url.URL) (*proxyTarget, ProxyReason) {
	pt := &proxyTarget{host: u.Hostname()}
	refused := true
	for _, s := range proxySchemes {
		if urlform.EqualASCIIFold(u.Scheme, s.name) {
			pt.scheme, pt.port, refused = s.name, s.port, s.refused
		}
	}
	pt.addr = proxyAddr(u, pt)
	switch {
	case refused:
		return pt, ProxySchemeRefused
	case pt.addr == "" || !bareProxyURL(u):
		return pt, ProxyInvalidURL
	}
	if u.User != nil {
		pt.auth, pt.user = true, u.User.Username()
		pt.pass, _ = u.User.Password()
		if !carriesUserinfo(pt) {
			return pt, ProxyInvalidURL
		}
	}
	return pt, 0
}

// proxyAddr sets pt.port from u's port, when it has one, and returns host and
// port joined, or "" when either is invalid or the port is unknown.
func proxyAddr(u *url.URL, pt *proxyTarget) string {
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return ""
		}
		pt.port = uint16(n)
	}
	if pt.port == 0 || !validProxyHost(pt.host) {
		return ""
	}
	return net.JoinHostPort(pt.host, strconv.Itoa(int(pt.port)))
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

// proxyDialer holds SafeTransport's dials under WithProxy. direct is the
// guarded direct dial it hands a connection fn routes direct; tr is the
// transport it dials for, read at each TLS dial.
type proxyDialer struct {
	fn           func(*http.Request) (*url.URL, error)
	direct       func(ctx context.Context, network, addr string) (net.Conn, error)
	tls          *tls.Config
	dialer       net.Dialer
	resolver     Resolver
	policy       AddressPolicy
	allowedPorts map[uint16]struct{}
	logger       *slog.Logger
	tr           *http.Transport
	fixedHosts   []string
	fixedInvalid bool
	denyKind     ErrorKind
}

// dialHTTP is the transport's DialContext. With DialTLSContext set, net/http
// calls it for http only, and dialTLS for https, so fn learns each
// connection's scheme. Idle connections are pooled by scheme, host and port,
// so a pooled connection carries the answer each of its requests would get.
func (p *proxyDialer) dialHTTP(ctx context.Context, network, addr string) (net.Conn, error) {
	return p.dial(ctx, "http", network, addr)
}

// dialTLS is the transport's DialTLSContext: the routed dial, then the
// origin's TLS handshake under TLSHandshakeTimeout, returning the *tls.Conn
// net/http reads the negotiated protocol from.
func (p *proxyDialer) dialTLS(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, err := p.dial(ctx, "https", network, addr)
	if err != nil {
		return nil, err
	}
	// A conn deadline, not a derived ctx: its expiry is an i/o timeout, while
	// context.DeadlineExceeded reads as the caller's own deadline.
	if d := p.tr.TLSHandshakeTimeout; d > 0 {
		_ = conn.SetDeadline(time.Now().Add(d))
	}
	tc := tls.Client(conn, p.originTLSConfig(addr))
	if err := tc.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, originHandshakeError(err)
	}
	_ = conn.SetDeadline(time.Time{})
	return tc, nil
}

// originHandshakeError renders a failed origin handshake as fixed text, since
// crypto/tls's own text names the certificate's hosts. A plain-HTTP answer
// also wraps http.ErrSchemeMismatch, which net/http's client derives only
// from a bare tls.RecordHeaderError (net/http/client.go, golang.org/issue/11111).
func originHandshakeError(err error) error {
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return &dialError{msg: "dial: origin TLS certificate verification failed", cause: holdCause(err)}
	}
	if rh, ok := errors.AsType[tls.RecordHeaderError](err); ok && string(rh.RecordHeader[:]) == "HTTP/" {
		err = fmt.Errorf("%w: %w", http.ErrSchemeMismatch, err)
	}
	return &dialError{msg: "dial: origin TLS handshake failed", cause: holdCause(err)}
}

// originTLSConfig is the transport's TLSClientConfig as it stands at this
// dial, with ServerName defaulting to addr's host as net/http's own TLS dial
// does. h2 is offered only when the transport registered an HTTP/2 client
// (TLSNextProto["h2"]): net/http runs h2 on a connection only then, so an
// HTTP/1-only transport would fail on an origin that picked h2.
func (p *proxyDialer) originTLSConfig(addr string) *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if p.tr.TLSClientConfig != nil {
		cfg = p.tr.TLSClientConfig.Clone()
	}
	if cfg.ServerName == "" {
		cfg.ServerName, _, _ = net.SplitHostPort(addr)
	}
	if p.tr.TLSNextProto["h2"] == nil {
		cfg.NextProtos = slices.DeleteFunc(slices.Clone(cfg.NextProtos), func(s string) bool { return s == "h2" })
	}
	return cfg
}

// dial routes one connection for scheme: direct with the guard when fn
// answers nil, else through the proxy to what targets returns.
func (p *proxyDialer) dial(ctx context.Context, scheme, network, addr string) (net.Conn, error) {
	if err := refuseProtocols(ctx, p.tr, p.logger); err != nil {
		return nil, err
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return p.direct(ctx, network, addr)
	}
	if portErr := checkAllowedPort(ctx, p.allowedPorts, p.logger, host, port, "dial"); portErr != nil {
		return nil, portErr
	}
	u, fnErr := p.fn(routeRequest(ctx, scheme, net.JoinHostPort(host, port)))
	switch {
	case fnErr != nil:
		return nil, p.fail(ctx, ProxyFuncFailed, "", nil)
	case u == nil:
		return p.direct(ctx, network, addr)
	case network != networkTCP && network != networkTCP4 && network != networkTCP6:
		orDefault(p.logger).Log(ctx, slog.LevelWarn, "ssrf dial blocked", "reason", "disallowed_network")
		return nil, ssrfErr(KindNonPublicIP, "", "SSRF dial: disallowed network", nil).withValue(network)
	}
	pt, reason := parseProxyURL(u)
	if reason != 0 {
		return nil, p.fail(ctx, reason, pt.addr, nil)
	}
	if p.fixedInvalid {
		return nil, p.fail(ctx, ProxyFixedHostInvalid, pt.addr, nil)
	}
	targets, err := p.targets(ctx, network, host)
	if err != nil {
		return nil, err
	}
	// checkAllowedPort has parsed the port, so this parse cannot fail.
	portNum, _ := strconv.ParseUint(port, 10, 16)
	return p.tunnel(ctx, pt, targets, uint16(portNum))
}

// targets returns what the tunnel names for host: its name when a
// WithFixedHosts entry admits it, or the first maxDialIPs checked addresses,
// kept to network's family as a direct dial is. A name has no family, so tcp4
// and tcp6 refuse it.
func (p *proxyDialer) targets(ctx context.Context, network, host string) ([]tunnelTarget, error) {
	var out []tunnelTarget
	if name := p.fixedName(host); name != "" {
		if network == networkTCP {
			out = append(out, tunnelTarget{name: name})
		}
	} else {
		safe, err := resolveAndValidate(ctx, p.resolver, p.policy, p.logger, host, p.denyKind)
		if err != nil {
			return nil, err
		}
		for _, ip := range capDialList(ctx, p.logger, safe) {
			if network == networkTCP || (network == networkTCP4) == ip.Is4() {
				out = append(out, tunnelTarget{ip: ip})
			}
		}
	}
	if len(out) == 0 {
		orDefault(p.logger).Log(ctx, slog.LevelDebug, "ssrf dial failed", "reason", "no_suitable_address")
		return nil, &dialError{msg: "dial: no address of the network's family"}
	}
	return out, nil
}

// tunnelTarget is what a tunnel names: a host a WithFixedHosts entry admits,
// sent as a name, or else a checked address, sent as a number.
type tunnelTarget struct {
	ip   netip.Addr
	name string
}

func (t tunnelTarget) String() string {
	if t.name != "" {
		return t.name
	}
	return t.ip.String()
}

// fixedName returns host's canonical name when a WithFixedHosts entry admits
// it, or "" when none does. A suffix match also requires host to pass the
// address check, because the tunnel request carries host's own name.
func (p *proxyDialer) fixedName(host string) string {
	name, err := normalizeHostForValidation(host)
	if err != nil {
		return ""
	}
	for _, f := range p.fixedHosts {
		if !strings.HasPrefix(f, ".") {
			if urlform.EqualASCIIFold(name, f) {
				return f
			}
		} else if len(name) > len(f) && urlform.EqualASCIIFold(name[len(name)-len(f):], f) &&
			canonicalHostError(name) == nil {
			return urlform.FoldHostASCII(name)
		}
	}
	return ""
}

// routeRequest is the GET request for scheme://authority/ fn is asked about.
func routeRequest(ctx context.Context, scheme, authority string) *http.Request {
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

// tunnel resolves the proxy once and opens a tunnel to each target in turn,
// sharing the dial's deadline between them as a direct dial shares its
// addresses', so a dialer Timeout bounds the tunnels under net/http's
// deadline-free dial context.
// Only a refusal, unavailable answer, close or timeout after the proxy has
// the whole tunnel request moves on to the next target; any other failure is
// the proxy's own and would repeat.
func (p *proxyDialer) tunnel(ctx context.Context, pt *proxyTarget, targets []tunnelTarget, port uint16) (net.Conn, error) {
	proxyIPs, err := p.proxyIPs(ctx, pt.host)
	if err != nil {
		if ctx.Err() != nil {
			return nil, dialAborted(ctx, p.logger)
		}
		return nil, p.fail(ctx, ProxyLookupFailed, pt.addr, err)
	}
	deadline := dialDeadline(ctx, &p.dialer)
	var lastErr error
	for i, target := range targets {
		if ctx.Err() != nil {
			return nil, dialAborted(ctx, p.logger)
		}
		attemptCtx, cancel := addrContext(ctx, deadline, len(targets)-i)
		conn, reason, sent, cause := p.open(attemptCtx, pt, proxyIPs, target, port)
		cancel()
		if reason == 0 {
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, dialAborted(ctx, p.logger)
		}
		lastErr = p.fail(ctx, reason, pt.addr, cause)
		if !sent || (reason != ProxyRefused && reason != ProxyUnavailable && reason != ProxyClosed && reason != ProxyTimeout) {
			break
		}
	}
	return nil, lastErr
}

// open dials the proxy and opens a tunnel to target and port, closing the
// connection on failure and reporting whether the tunnel request was written
// in full.
// The dial is bounded by the dialer's timeout and ctx, the handshake by ctx's
// deadline or proxyHandshakeTimeout, if earlier.
func (p *proxyDialer) open(ctx context.Context, pt *proxyTarget, proxyIPs []netip.Addr, target tunnelTarget, port uint16) (net.Conn, ProxyReason, bool, error) {
	raw, reason, cause := p.dialProxy(ctx, pt, proxyIPs)
	if reason != 0 {
		return nil, reason, false, cause
	}
	deadline := time.Now().Add(proxyHandshakeTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = raw.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = raw.SetDeadline(time.Unix(1, 0)) })
	conn, reason, sent, cause := p.handshake(ctx, raw, pt, target, port)
	if !stop() && reason == 0 {
		reason = ProxyTimeout
	}
	if reason != 0 {
		_ = raw.Close()
		return nil, reason, sent, cause
	}
	_ = raw.SetDeadline(time.Time{})
	return conn, 0, true, nil
}

// dialProxy connects to one of the proxy's addresses, each an IP literal. The
// dialer runs no socket hook, the target's or the caller's: the proxy is the
// one address the target policy does not judge.
func (p *proxyDialer) dialProxy(ctx context.Context, pt *proxyTarget, ips []netip.Addr) (net.Conn, ProxyReason, error) {
	d := p.dialer
	d.Control, d.ControlContext = nil, nil
	dialList := capDialList(ctx, p.logger, ips)
	deadline := dialDeadline(ctx, &d)
	var lastErr error
	for i, ip := range dialList {
		addrCtx, cancel := addrContext(ctx, deadline, len(dialList)-i)
		conn, dialErr := d.DialContext(addrCtx, networkTCP, netip.AddrPortFrom(ip, pt.port).String())
		cancel()
		if dialErr == nil {
			return conn, 0, nil
		}
		lastErr = dialErr
	}
	return nil, ProxyDialFailed, lastErr
}

// proxyIPs returns the proxy host's addresses, resolved with the transport's
// resolver under the target lookup's budget.
func (p *proxyDialer) proxyIPs(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{a.Unmap()}, nil
	}
	dnsCtx, cancel := context.WithTimeout(ctx, dnsLookupTimeout)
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

// handshake opens the tunnel to target and port on conn, returning the
// connection the transport speaks to the origin over and whether the tunnel
// request was written in full. A failed write, empty or partial, is the proxy
// connection's fault, so it reports false like a failure in the https proxy's
// TLS or the SOCKS5 login.
func (p *proxyDialer) handshake(ctx context.Context, conn net.Conn, pt *proxyTarget, target tunnelTarget, port uint16) (net.Conn, ProxyReason, bool, error) {
	var req []byte
	reply := httpConnectReply
	switch pt.scheme {
	case schemeSOCKS5:
		if reason, cause := socks5Auth(conn, pt); reason != 0 {
			return nil, reason, false, cause
		}
		req, reply = socks5Request(target, port), socks5Reply
	case "https":
		tc := tls.Client(conn, p.proxyTLSConfig(pt.host))
		if err := tc.HandshakeContext(ctx); err != nil {
			if ioReason(err) == ProxyTimeout {
				return nil, ProxyTimeout, false, err
			}
			return nil, ProxyTLSFailed, false, err
		}
		conn = tc
		fallthrough
	default:
		req = httpConnectRequest(pt, target, port)
	}
	if _, err := conn.Write(req); err != nil {
		return nil, ioReason(err), false, err
	}
	reason, cause := reply(conn)
	return conn, reason, true, cause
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

// httpConnectRequest is the CONNECT request for target and port, with the
// proxy's Basic credentials when it has them.
func httpConnectRequest(pt *proxyTarget, target tunnelTarget, port uint16) []byte {
	authority := net.JoinHostPort(target.String(), strconv.Itoa(int(port)))
	req := "CONNECT " + authority + " HTTP/1.1\r\nHost: " + authority + "\r\n"
	if pt.auth {
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(pt.user+":"+pt.pass)) + "\r\n"
	}
	return []byte(req + "\r\n")
}

// httpConnectReply reads the proxy's answer to a CONNECT through a bounded
// reader. Any status but 2xx is a failure (RFC 9110 section 9.3.6), and a 5xx
// is a failure on the proxy's side unless retrying cannot change it.
func httpConnectReply(conn net.Conn) (ProxyReason, error) {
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
	case (proto != "HTTP/1.1" && proto != "HTTP/1.0") || len(code) != 3 || convErr != nil:
		return ProxyBadResponse, nil
	case status == http.StatusProxyAuthRequired:
		return ProxyAuthRequired, nil
	case status/100 == 5 && !unretryable5xx(status):
		return ProxyUnavailable, nil
	case status/100 != 2:
		return ProxyRefused, nil
	case br.Buffered() > 0:
		// Neither TLS nor HTTP/1.1 has the server speak first, so a byte
		// already buffered is not the origin's.
		return ProxyBadResponse, nil
	}
	return 0, nil
}

// unretryable5xx reports a 5xx whose definition settles it: RFC 9110
// sections 15.6.2 and 15.6.6, RFC 2295 section 8.1, RFC 5842 section 7.2,
// RFC 2774 section 7, RFC 6585 section 6. httpclient's testdata
// ssrf_proxy_table.json pins it to httpclient.IsRetryableStatus.
func unretryable5xx(status int) bool {
	switch status {
	case http.StatusNotImplemented, http.StatusHTTPVersionNotSupported,
		http.StatusVariantAlsoNegotiates, http.StatusLoopDetected,
		http.StatusNotExtended, http.StatusNetworkAuthenticationRequired:
		return true
	}
	return false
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

// fail logs the failure's reason and returns its error. A network fault or a
// proxy that failed on its side logs at Debug, as a direct dial failure does;
// the rest are refusals at Warn.
func (p *proxyDialer) fail(ctx context.Context, r ProxyReason, addr string, cause error) *ProxyError {
	level := slog.LevelWarn
	switch r {
	case ProxyLookupFailed, ProxyDialFailed, ProxyTimeout, ProxyClosed, ProxyUnavailable:
		level = slog.LevelDebug
	case ProxyFuncFailed, ProxyInvalidURL, ProxySchemeRefused, ProxyTLSFailed,
		ProxyAuthRequired, ProxyRefused, ProxyBadResponse, ProxyFixedHostInvalid:
	}
	orDefault(p.logger).Log(ctx, level, "ssrf proxy failed", "reason", r.String())
	return &ProxyError{Reason: r, addr: addr, cause: holdCause(cause)}
}
