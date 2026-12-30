package webhook

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/core/urlform"
	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/proxyrule"
	"github.com/cplieger/go/ssrf/v2"
)

// SendTimeout bounds one send, from the look-up of the name to the answer.
const SendTimeout = 10 * time.Second

const maxAnswerHeaders = 64 << 10

// Config sets up a [Sender]. The zero value works.
type Config struct {
	// Proxy names the proxy for a request, or nil for none. It sees the scheme
	// and the host of an address and no more. A proxy never decides which address
	// is reached, the target is checked first, but for a name under [Reach.Home]:
	// the proxy gets the name as it is. It has to return when the context of its
	// request ends, or a send takes longer than [SendTimeout].
	Proxy func(*http.Request) (*url.URL, error)
	// RootCAs judge a server's certificate, and that of an https proxy which gets
	// a name as it is; nil means the system's.
	RootCAs *x509.CertPool
	// UserAgent names the app; "" means "webhook".
	UserAgent string
}

// Sender sends messages. It is safe for many goroutines at once and holds
// nothing open between two sends.
type Sender struct {
	cfg Config
	// tryTime is [SendTimeout], but for a test.
	tryTime time.Duration
	// names looks a name up for Check, and is nil but for a test.
	names ssrf.Resolver
}

// NewSender returns a sender.
func NewSender(c Config) *Sender {
	c.UserAgent = cmp.Or(c.UserAgent, "webhook")
	return &Sender{cfg: c, tryTime: SendTimeout}
}

// Check judges v as [Template.Check] does, then looks up where the address leads,
// so that an app finds early what [Sender.Send] would refuse for every message.
// Nothing reaches the server. A name that cannot be looked up now is no fault, nor
// is one that is left to [Config.Proxy], even to a proxy that fails. It takes up to
// [SendTimeout], and its answer holds for the moment of the call: a name may lead
// elsewhere later, so warn with it and do not switch a service off.
func (s *Sender) Check(ctx context.Context, t *Template, v Values, r Reach) error {
	u, err := t.check(v, r)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.tryTime)
	defer cancel()
	if _, byName, failed := s.route(ctx, u, r); byName || failed {
		return nil
	}
	// The dialer's time is over, so the address is judged and nothing is dialed.
	judge := guarded(u, r, nil, ssrf.WithDialer(&net.Dialer{Deadline: time.Unix(1, 0)}), ssrf.WithResolver(s.names))
	_, err = judge.DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), strconv.Itoa(int(port(u)))))
	if notAllowed(err) {
		return t.addressRefused(CodeNotAllowed)
	}
	return nil
}

// Send sends m once and says what came of it. It follows no redirect and reads
// nothing of the answer but its status, how long to wait and the codes of an error.
// Which address is
// reached is judged when the connection is made, for the address the name leads
// to: never a link's own addresses, a public one by https alone, one at home as
// r allows, and this machine only when r.Servers names it. Of a name that
// Config.Proxy gets as it is, the proxy judges the address.
func (s *Sender) Send(ctx context.Context, t *Template, v Values, m Message, r Reach) Result {
	req, ok := t.build(v, &m)
	if !ok {
		return refused(ReasonSetup, "")
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", s.cfg.UserAgent)
	}
	host, home := req.URL.Host, r.atHome(req.URL)
	if req.URL.Scheme == plain && !home {
		return refused(ReasonNotAllowed, host)
	}
	try, cancel := context.WithTimeout(ctx, s.tryTime)
	defer cancel()
	var left atomic.Bool
	try = httptrace.WithClientTrace(try, &httptrace.ClientTrace{WroteHeaders: func() { left.Store(true) }})
	// The transport alone: a client would follow a redirect, or read where it leads.
	transport, byName := s.transport(try, req.URL, r)
	resp, err := transport.RoundTrip(req.WithContext(try))
	if err == io.EOF { //nolint:errorlint // net/http's own value for a server that closed without an answer
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		return failed(ctx, err, host, left.Load(), byName)
	}
	defer func() { _ = resp.Body.Close() }() // its connection is used for nothing else
	return answered(resp, host, func() []string { return secretParts(t, v, req.URL) })
}

// build makes the request. It answers false when a value or the template does
// not fit any more.
func (t *Template) build(v Values, m *Message) (*http.Request, bool) {
	f := &filler{t: t, v: v, m: m}
	p, u, bad := t.ready(f)
	if len(bad) > 0 {
		return nil, false
	}
	p.addQuery(u, f)
	b, _ := p.body(f) // ready has filled it once
	req, err := http.NewRequestWithContext(context.Background(), p.method, u.String(), strings.NewReader(b))
	if err != nil {
		return nil, false
	}
	if p.method != http.MethodGet {
		req.Header.Set("Content-Type", contentTypes[p.format])
	}
	for _, h := range p.headers {
		if s, ok := f.header(h); ok {
			req.Header.Set(h.name, s)
		}
	}
	return req, true
}

// transport reaches one server with one connection, so none is left over from
// an older permission and net/http has nothing to send a request on twice.
func (s *Sender) transport(ctx context.Context, u *url.URL, r Reach) (t *http.Transport, byName bool) {
	choose, byName, _ := s.route(ctx, u, r)
	if byName {
		t = httpclient.Transport(httpclient.WithProxy(choose))
	} else {
		t = guarded(u, r, choose)
	}
	t.DisableKeepAlives = true
	t.MaxResponseHeaderBytes = maxAnswerHeaders
	t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: s.cfg.RootCAs}
	return t, byName
}

// route is the proxy function for u. byName says that its proxy gets the name of u as
// it is, failed that it would, if the function or its proxy were any good. Under Home the address is the operator's own, so there is nobody to guard
// against, and in some networks the proxy alone can look a name up. An address and this
// machine's own name are judged here all the same.
func (s *Sender) route(ctx context.Context, u *url.URL, r Reach) (choose func(*http.Request) (*url.URL, error), byName, failed bool) {
	choose = s.cfg.Proxy
	if choose != nil && r.Home && isName(u.Hostname()) {
		ask := &http.Request{Method: http.MethodGet, URL: &url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"}, Host: u.Host, Header: http.Header{}}
		proxy, err := choose(ask.WithContext(ctx))
		choose = func(*http.Request) (*url.URL, error) { return proxy, err }
		// The guarded way has the words for a proxy that cannot be used.
		byName = err == nil && proxy != nil && proxyrule.CheckURL(proxy) == nil
		failed = !byName && (err != nil || proxy != nil)
	}
	return choose, byName, failed
}

// isName reports a name other than this machine's own.
func isName(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return urlform.CheckHostname(host) == "" && host != "localhost" && !strings.HasSuffix(host, ".localhost")
}

// guarded judges each address that the name of u leads to when it connects.
func guarded(u *url.URL, r Reach, proxy func(*http.Request) (*url.URL, error), more ...ssrf.TransportOption) *http.Transport {
	opts := append([]ssrf.TransportOption{
		ssrf.WithAllowedPorts(port(u)),
		ssrf.WithLogger(slog.New(slog.DiscardHandler)),
		ssrf.WithProxy(proxy),
	}, more...)
	if r.atHome(u) {
		encrypted, named := u.Scheme == secure, r.names(u)
		opts = append(opts, ssrf.WithAddressPolicy(func(a netip.Addr) bool {
			if isOwn(a) {
				return named && !givesKeys(a) && (encrypted || !ssrf.IsPublicAddr(a))
			}
			return isHome(a) || encrypted && ssrf.IsPublicAddr(a)
		}))
	} else {
		opts = append(opts, ssrf.WithURLPolicy(ssrf.NewURLPolicy()))
	}
	return ssrf.SafeTransport(opts...)
}

// notAllowed reports whether err is the guard's refusal of an address.
func notAllowed(err error) bool {
	guard, ok := errors.AsType[*ssrf.Error](err)
	return ok && guard.Kind != ssrf.KindDNSFailed
}

func refused(why SendReason, host string) Result {
	return Result{Outcome: Never, Reason: why, Host: host, Err: &Error{Reason: why, Host: host}}
}

// answered judges a status, and reads what an error says. secrets are the words that may
// not show.
func answered(resp *http.Response, host string, secrets func() []string) Result {
	r := Result{Status: resp.StatusCode, Host: host, Outcome: Never}
	switch code := resp.StatusCode; {
	case code >= 200 && code < 300:
		r.Outcome = Accepted
		return r
	case code >= 300 && code < 400:
		r.Reason = ReasonRedirected
	case code == http.StatusProxyAuthRequired:
		r.Reason = ReasonProxy
	case code == http.StatusUnauthorized, code == http.StatusForbidden:
		r.Reason = ReasonForbidden
	case code == http.StatusNotFound, code == http.StatusGone:
		r.Reason = ReasonNotFound
	case code == http.StatusRequestTimeout, code == http.StatusTooEarly, code == http.StatusTooManyRequests, code >= 500:
		r.Outcome, r.Reason, r.Unsure = Again, ReasonBusy, code >= 500
		r.After = httpclient.ParseRetryAfterResponse(resp)
	default:
		r.Reason = ReasonRejected
	}
	r.Cause = causeOf(resp, secrets())
	r.Err = &Error{Reason: r.Reason, Host: host, Status: r.Status, Cause: r.Cause}
	return r
}

// failed judges a send without an answer. left says that the request had begun
// to leave, byName that a proxy was to connect it.
func failed(ctx context.Context, err error, host string, left, byName bool) Result {
	r := Result{Outcome: Again, Unsure: left, Host: host}
	proxy, proxied := errors.AsType[*ssrf.ProxyError](err)
	tunnel, _ := httpclient.ProxyConnectErrorOf(err)
	switch {
	case ctx.Err() != nil:
		r.Reason = ReasonCanceled
	case notAllowed(err):
		r.Outcome, r.Reason, r.Unsure = Never, ReasonNotAllowed, false
	case proxied:
		r.Reason = ReasonProxy
		if proxy.Reason == ssrf.ProxyAuthRequired {
			r.Outcome = Never
		}
	case httpclient.CauseOf(err) == httpclient.CauseTLS && tunnel == nil:
		r.Outcome, r.Reason, r.Unsure = Never, ReasonCertificate, false
	case byName && !left:
		r.Reason = ReasonProxy
		if tunnel.ProxyConnectReason() == httpclient.ProxyAuthRequired {
			r.Outcome = Never
		}
	default:
		r.Reason = ReasonUnreachable
	}
	if r.Reason != ReasonCanceled {
		r.Cause = httpclient.Describe(err)
	}
	r.Err = &Error{Reason: r.Reason, Host: host, Cause: r.Cause, why: httpclient.LogSafeError(err)}
	return r
}
