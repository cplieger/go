package webhook

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/ssrf/v2"
)

// tryTime bounds one send, from the look-up of the name to the answer.
const tryTime = 10 * time.Second

const maxAnswerHeaders = 64 << 10

// Config sets up a [Sender]. The zero value works.
type Config struct {
	// Proxy names the proxy for a request, or nil for none. A proxy never
	// decides which address is reached: the target is checked first.
	Proxy func(*http.Request) (*url.URL, error)
	// RootCAs judge a server's certificate; nil means the system's.
	RootCAs *x509.CertPool
	// UserAgent names the app; "" means "webhook".
	UserAgent string
}

// Sender sends messages. It is safe for many goroutines at once and holds
// nothing open between two sends.
type Sender struct {
	cfg Config
	// tryTime is the constant, but for a test.
	tryTime time.Duration
}

// NewSender returns a sender.
func NewSender(c Config) *Sender {
	c.UserAgent = cmp.Or(c.UserAgent, "webhook")
	return &Sender{cfg: c, tryTime: tryTime}
}

// Send sends m once and says what came of it. It follows no redirect and reads
// nothing of the answer but its status and how long to wait. Which address is
// reached is judged when the connection is made, for the address the name leads
// to: never a link's own addresses, a public one by https alone, one at home as
// r allows, and this machine only when r.Servers names it.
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
	resp, err := s.transport(req.URL, r).RoundTrip(req.WithContext(try))
	if err != nil {
		return failed(ctx, err, host, left.Load())
	}
	_ = resp.Body.Close() // its connection is used for nothing else
	return answered(resp, host)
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
func (s *Sender) transport(u *url.URL, r Reach) *http.Transport {
	opts := []ssrf.TransportOption{
		ssrf.WithAllowedPorts(port(u)),
		ssrf.WithLogger(slog.New(slog.DiscardHandler)),
		ssrf.WithProxy(s.cfg.Proxy),
	}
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
	t := ssrf.SafeTransport(opts...)
	t.DisableKeepAlives = true
	t.MaxResponseHeaderBytes = maxAnswerHeaders
	t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: s.cfg.RootCAs}
	return t
}

func refused(why SendReason, host string) Result {
	return Result{Outcome: Never, Reason: why, Host: host, Err: &Error{Reason: why, Host: host}}
}

// answered judges a status.
func answered(resp *http.Response, host string) Result {
	r := Result{Status: resp.StatusCode, Host: host, Outcome: Never}
	switch code := resp.StatusCode; {
	case code >= 200 && code < 300:
		r.Outcome = Accepted
		return r
	case code >= 300 && code < 400:
		r.Reason = ReasonRedirected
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
	r.Err = &Error{Reason: r.Reason, Host: host, Status: r.Status}
	return r
}

// failed judges a send without an answer. left says that the request had begun
// to leave.
func failed(ctx context.Context, err error, host string, left bool) Result {
	r := Result{Outcome: Again, Unsure: left, Host: host}
	guard, guarded := errors.AsType[*ssrf.Error](err)
	proxy, proxied := errors.AsType[*ssrf.ProxyError](err)
	switch {
	case ctx.Err() != nil:
		r.Reason = ReasonCanceled
	case guarded && guard.Kind != ssrf.KindDNSFailed:
		r.Outcome, r.Reason, r.Unsure = Never, ReasonNotAllowed, false
	case proxied:
		r.Reason = ReasonProxy
		if proxy.Reason == ssrf.ProxyAuthRequired {
			r.Outcome = Never
		}
	case httpclient.CauseOf(err) == httpclient.CauseTLS:
		r.Outcome, r.Reason, r.Unsure = Never, ReasonCertificate, false
	default:
		r.Reason = ReasonUnreachable
	}
	r.Err = &Error{Reason: r.Reason, Host: host}
	return r
}
