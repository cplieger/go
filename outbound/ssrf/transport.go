package ssrf

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// maxDialIPs is how many addresses of one name a dial tries. All of them are
	// checked; the limit is for a resolver that answers with a long list of
	// addresses where nothing answers.
	maxDialIPs = 8

	// minAddrBudget is the least time one of several addresses gets, as in
	// net.Dialer.
	minAddrBudget = 2 * time.Second

	dnsLookupTimeout = 5 * time.Second

	// An HTTP/2 connection whose server went silent is closed after both ping
	// times. Together they stay below the header timeout, so a request on it
	// fails, and its retry takes a new connection, before that ends.
	responseHeaderTimeout = 15 * time.Second
	h2SendPingTimeout     = 10 * time.Second
	h2PingTimeout         = 3 * time.Second
)

// AddressPolicy says whether a connection to addr is allowed.
type AddressPolicy func(addr netip.Addr) bool

// Resolver looks a name up; *[net.Resolver] is one.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// TransportOption configures [SafeTransport] and [SafeRoundTripper].
type TransportOption func(*guard)

// guard is what a transport checks its connections with.
type guard struct {
	resolver  Resolver
	policy    AddressPolicy
	logger    *slog.Logger
	ports     map[uint16]bool
	urlPolicy *URLPolicy
	proxy     func(*http.Request) (*url.URL, error)
	proxyTLS  *tls.Config
	dialer    net.Dialer
	fixed     []string  // the hosts of WithFixedHosts
	denyKind  ErrorKind // what a refusal by policy reports
	fixedBad  bool      // a host of WithFixedHosts is no host name
}

// WithAddressPolicy replaces the package's own rule, [IsPublicAddr] and no
// address of the network this machine is in, as the judge of every address,
// with refusals of [KindPolicyDenied]. It is asked when a connection is made:
// for a setting that changed, build a new transport and close the old one's
// connections. It gets an IPv4 address in its own form, never
// inside IPv6, and no address with a zone: that one is always refused. A nil
// policy changes nothing.
func WithAddressPolicy(p AddressPolicy) TransportOption {
	return func(g *guard) {
		if p != nil {
			g.policy, g.denyKind = p, KindPolicyDenied
		}
	}
}

// WithDialer sets the dialer, for its timeout and keep-alive. The transport
// works on a copy, with the address check in place of any Control or
// ControlContext hook. A nil dialer changes nothing.
func WithDialer(d *net.Dialer) TransportOption {
	return func(g *guard) {
		if d != nil {
			g.dialer = *d
		}
	}
}

// WithResolver replaces net.DefaultResolver. A nil resolver changes nothing.
func WithResolver(r Resolver) TransportOption {
	return func(g *guard) {
		if r != nil {
			g.resolver = r
		}
	}
}

// WithLogger sets the logger for refusals and failed dials, so a line can name
// the peer. A nil logger changes nothing; without one, slog's default is used.
func WithLogger(l *slog.Logger) TransportOption {
	return func(g *guard) {
		if l != nil {
			g.logger = l
		}
	}
}

// WithAllowedPorts sets the ports a connection may go to, in place of 443
// alone. A call with no port changes nothing. No option allows every port: for a
// peer whose port is known only at run time, build the transport then.
func WithAllowedPorts(ports ...uint16) TransportOption {
	return func(g *guard) {
		if len(ports) == 0 {
			return
		}
		g.ports = make(map[uint16]bool, len(ports))
		for _, p := range ports {
			g.ports[p] = true
		}
	}
}

// WithURLPolicy makes the transport check the URL of every request, each
// redirect and each request on an open connection too, before a proxy is asked
// or anything is dialed. The refusal is an *[Error] of the kind p.Validate
// gives, logged to the transport's logger.
func WithURLPolicy(p URLPolicy) TransportOption {
	return func(g *guard) { g.urlPolicy = &p }
}

// SafeTransport returns a transport that connects to checked addresses only.
// Change its other fields as you like, but leave DialContext alone, and
// DialTLS, DialTLSContext, Proxy and the registered protocols too, which carry the checks
// of [WithProxy] and [WithURLPolicy]. Do not Clone it, since a clone loses the
// URL check; call SafeTransport again. When you lower ResponseHeaderTimeout,
// lower the two HTTP2 ping times below it.
func SafeTransport(opts ...TransportOption) *http.Transport {
	tr, judge := build(opts)
	if judge != nil {
		// net/http asks a registered protocol before it looks for an open HTTP/2
		// connection, so a request on one is checked. Proxy covers the requests
		// that never ask it, such as an Upgrade over https.
		tr.RegisterProtocol("https", judge)
		tr.RegisterProtocol("http", judge)
		tr.Proxy = func(req *http.Request) (*url.URL, error) { return nil, judge.refuse(req) }
	}
	return tr
}

// SafeRoundTripper is [SafeTransport] with the [WithURLPolicy] check in front,
// where nothing can reach around it: it also refuses a scheme that net/http does
// not know. Without WithURLPolicy it is SafeTransport.
func SafeRoundTripper(opts ...TransportOption) http.RoundTripper {
	tr, judge := build(opts)
	if judge == nil {
		return tr
	}
	return guarded{tr: tr, judge: judge}
}

type guarded struct {
	tr    *http.Transport
	judge *urlJudge
}

func (g guarded) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := g.judge.refuse(req); err != nil {
		return nil, err
	}
	return g.tr.RoundTrip(req)
}

// CloseIdleConnections lets http.Client.CloseIdleConnections through.
func (g guarded) CloseIdleConnections() { g.tr.CloseIdleConnections() }

// urlJudge checks requests; as a protocol of a transport it hands a good one
// back to it.
type urlJudge struct {
	logger *slog.Logger
	policy URLPolicy
}

func (j *urlJudge) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := j.refuse(req); err != nil {
		return nil, err
	}
	return nil, http.ErrSkipAltProtocol
}

func (j *urlJudge) refuse(req *http.Request) error {
	err := j.policy.judge(req, j.logger, "request")
	if err != nil && req.Body != nil {
		_ = req.Body.Close() // a RoundTripper's duty
	}
	return err
}

func build(opts []TransportOption) (*http.Transport, *urlJudge) {
	g := &guard{
		policy:   func(addr netip.Addr) bool { return IsPublicAddr(addr) && !ownNetwork(addr) },
		denyKind: KindNonPublicIP,
		resolver: net.DefaultResolver,
		ports:    map[uint16]bool{443: true},
		dialer:   net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second},
	}
	for _, o := range opts {
		if o != nil {
			o(g)
		}
	}
	tr := &http.Transport{
		DialContext:           g.dial,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
		ExpectContinueTimeout: 1 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   4,
		ForceAttemptHTTP2:     true,
		HTTP2:                 &http.HTTP2Config{SendPingTimeout: h2SendPingTimeout, PingTimeout: h2PingTimeout},
	}
	if g.proxy != nil {
		p := &proxyDialer{guard: g, tr: tr}
		tr.DialContext, tr.DialTLSContext = p.dialHTTP, p.dialTLS
	}
	tr.DialContext = refusePlain(tr, g, tr.DialContext)
	if tr.DialTLSContext != nil {
		tr.DialTLSContext = refusePlain(tr, g, tr.DialTLSContext)
	}
	if g.urlPolicy == nil {
		return tr, nil
	}
	return tr, &urlJudge{policy: *g.urlPolicy, logger: g.logger}
}

type dialFunc = func(ctx context.Context, network, addr string) (net.Conn, error)

// refusePlain dials nothing while tr speaks HTTP/2 without encryption and no
// HTTP/1: net/http then knows connections by host and port alone and would send
// a request for https on one that was opened for http.
func refusePlain(tr *http.Transport, g *guard, dial dialFunc) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if p := tr.Protocols; p != nil && p.UnencryptedHTTP2() && !p.HTTP1() {
			return nil, refuse(ctx, g.logger, "dial", NewError(KindBadScheme, "SSRF dial: HTTP/2 without encryption is only possible beside HTTP/1", nil))
		}
		return dial(ctx, network, addr)
	}
}

// dial connects to addr, or to the checked addresses its name resolves to.
func (g *guard) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := g.splitAddr(ctx, "dial", addr)
	if err != nil {
		return nil, err
	}
	ips, err := g.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	d := g.dialer
	d.Control, d.ControlContext = nil, g.checkSocket
	conn, err := dialEach(ctx, &d, network, g.first(ctx, ips), port)
	if err != nil {
		g.debug(ctx, "ssrf dial failed", "no_connection")
		return nil, err
	}
	return conn, nil
}

// splitAddr splits addr and refuses a port that is not allowed.
func (g *guard) splitAddr(ctx context.Context, stage, addr string) (host string, port uint16, err error) {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		return "", 0, refuse(ctx, g.logger, stage, NewError(KindInvalidURL, "SSRF "+stage+": invalid address", err))
	}
	n, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || !g.ports[uint16(n)] {
		return "", 0, refuse(ctx, g.logger, stage, NewError(KindBadPort, "SSRF "+stage+": port is not allowed", nil))
	}
	return host, uint16(n), nil
}

// resolve looks host up and checks every address of the answer, the ones past
// maxDialIPs too: one refused address refuses the name, or a list of public
// addresses could hide a private one.
func (g *guard) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	ips, err := g.lookup(ctx, host)
	if err != nil {
		g.debug(ctx, "ssrf dial failed", KindDNSFailed.String())
		return nil, NewError(KindDNSFailed, "dial: DNS lookup failed", err)
	}
	for _, ip := range ips {
		if err := g.checkAddr(ctx, "dial", ip); err != nil {
			return nil, err
		}
	}
	return ips, nil
}

// lookup returns host's addresses, IPv4 ones in their own form, and never an
// empty list without an error.
func (g *guard) lookup(ctx context.Context, host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, dnsLookupTimeout)
	defer cancel()
	answer, err := g.resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	if len(answer) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	ips := make([]netip.Addr, len(answer))
	for i, ip := range answer {
		ips[i] = ip.Unmap()
	}
	return ips, nil
}

func (g *guard) checkAddr(ctx context.Context, stage string, ip netip.Addr) error {
	switch {
	case !ip.IsValid(), ip.Zone() != "":
		// A zone would drop out of every range check.
		return refuse(ctx, g.logger, stage, NewError(KindNonPublicIP, "SSRF "+stage+": IP is zoned or invalid", nil))
	case !g.policy(ip.Unmap()):
		return refuse(ctx, g.logger, stage, NewError(g.denyKind, "SSRF "+stage+": IP is not public", nil))
	}
	return nil
}

// checkSocket is the dialer's hook: it sees the address the socket is about to
// connect to.
func (g *guard) checkSocket(ctx context.Context, network, address string, _ syscall.RawConn) error {
	if network != "tcp4" && network != "tcp6" {
		return refuse(ctx, g.logger, "control", NewError(KindNonPublicIP, "SSRF control: disallowed network", nil))
	}
	host, _, err := g.splitAddr(ctx, "control", address)
	if err != nil {
		return err
	}
	ip, _ := netip.ParseAddr(host) // no address gives the zero one, which is refused
	return g.checkAddr(ctx, "control", ip)
}

// dialEach tries ips in turn until one connects. They share the dial's time as
// in net.Dialer, so an address where nothing answers leaves time for the next.
func dialEach(ctx context.Context, d *net.Dialer, network string, ips []netip.Addr, port uint16) (net.Conn, error) {
	deadline := dialDeadline(ctx, d)
	var last error
	for i, ip := range ips {
		if ctx.Err() != nil {
			return nil, dialEnded(ctx)
		}
		addrCtx, cancel := shareOf(ctx, deadline, len(ips)-i)
		conn, err := d.DialContext(addrCtx, network, netip.AddrPortFrom(ip, port).String())
		cancel()
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, &dialError{msg: fmt.Sprintf("dial: all %d addresses failed", len(ips)), cause: last}
}

// first is the part of ips a dial tries.
func (g *guard) first(ctx context.Context, ips []netip.Addr) []netip.Addr {
	if len(ips) > maxDialIPs {
		orDefault(g.logger).WarnContext(ctx, "ssrf dial capped", "resolved", len(ips), "dialing", maxDialIPs)
		return ips[:maxDialIPs]
	}
	return ips
}

func (g *guard) debug(ctx context.Context, msg, reason string) {
	orDefault(g.logger).DebugContext(ctx, msg, "reason", reason)
}

// dialEnded is the error of a dial whose context ended first.
func dialEnded(ctx context.Context) error {
	return &dialError{msg: "dial: context done before a connection", cause: ctx.Err()}
}

// dialDeadline is when a dial with d ends: the earliest of its Timeout, its
// Deadline and ctx's, zero for never.
func dialDeadline(ctx context.Context, d *net.Dialer) time.Time {
	end := d.Deadline
	if d.Timeout > 0 {
		end = earlier(end, time.Now().Add(d.Timeout))
	}
	if t, ok := ctx.Deadline(); ok {
		end = earlier(end, t)
	}
	return end
}

// earlier is the earlier of a and b, where a zero a is none.
func earlier(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

// shareOf gives the first of left addresses its share of the time to deadline.
func shareOf(ctx context.Context, deadline time.Time, left int) (context.Context, context.CancelFunc) {
	if deadline.IsZero() {
		return ctx, func() {}
	}
	remaining := time.Until(deadline)
	return context.WithTimeout(ctx, min(remaining, max(remaining/time.Duration(left), minAddrBudget)))
}

// dialError is a connection that failed after every check passed. Its text is
// fixed, since the cause's names the address or the names in a certificate.
type dialError struct {
	cause error
	msg   string
}

func (e *dialError) Error() string { return e.msg }
func (e *dialError) Unwrap() error { return e.cause }

// Timeout is for *url.Error, which asks only the error it holds.
func (e *dialError) Timeout() bool {
	ne, ok := errors.AsType[net.Error](e.cause)
	return ok && ne.Timeout()
}

// handshake runs the TLS client's side on conn within limit and closes conn when
// it fails. A handshake out of time gives os.ErrDeadlineExceeded: the bound is
// the dial's, and context.DeadlineExceeded would read as the caller's.
func handshake(ctx context.Context, conn net.Conn, cfg *tls.Config, limit time.Duration) (*tls.Conn, error) {
	bounded := ctx
	if limit > 0 {
		var cancel context.CancelFunc
		bounded, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	tc := tls.Client(conn, cfg)
	err := tc.HandshakeContext(bounded)
	if err == nil {
		return tc, nil
	}
	_ = conn.Close()
	if bounded.Err() != nil && ctx.Err() == nil {
		return nil, os.ErrDeadlineExceeded
	}
	return nil, solid(err)
}

// solid replaces an error that is a nil pointer. An app's own certificate check
// can return one by mistake; crypto/tls then refuses the connection, rightly,
// but the first look inside that error would crash the program.
func solid(err error) error {
	if v := reflect.ValueOf(err); v.Kind() == reflect.Pointer && v.IsNil() {
		return errors.New("a certificate check returned a nil pointer as its error")
	}
	return err
}

// originTLSError names a failed handshake with the server. net/http tells an
// answer in plain HTTP only from its own dial, so it is told here.
func originTLSError(err error) error {
	msg := "dial: origin TLS handshake failed"
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		msg = "dial: origin TLS certificate verification failed"
	}
	if rh, ok := errors.AsType[tls.RecordHeaderError](err); ok && strings.HasPrefix(string(rh.RecordHeader[:]), "HTTP/") {
		err = fmt.Errorf("%w: %w", http.ErrSchemeMismatch, err)
	}
	return &dialError{msg: msg, cause: err}
}
