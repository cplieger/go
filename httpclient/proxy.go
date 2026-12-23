package httpclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"

	"github.com/cplieger/go/proxyrule"
	"golang.org/x/net/http/httpproxy"
)

// TransportOption configures the transport [New], [Transport] and
// [CATransport] build. It is sealed like [DoOption]: only [WithProxy] and
// [WithDialContext] implement it.
type TransportOption interface{ applyTransport(*http.Transport) }

type proxyOption func(*http.Request) (*url.URL, error)

func (o proxyOption) applyTransport(t *http.Transport) { t.Proxy = o }

// WithProxy sets the transport's [http.Transport.Proxy] to proxy, which
// net/http asks before each request: a nil URL dials direct. Without it, or
// with a nil proxy, the transport dials every host direct. [ProxyFunc]
// builds proxy from an app's proxy settings.
func WithProxy(proxy func(*http.Request) (*url.URL, error)) TransportOption {
	return proxyOption(proxy)
}

type dialOption func(ctx context.Context, network, addr string) (net.Conn, error)

func (o dialOption) applyTransport(t *http.Transport) { t.DialContext = o }

// WithDialContext sets the transport's [http.Transport.DialContext] to dial,
// which opens every connection, a proxy's included. The builder wraps dial
// to type a proxy's close or stall before its CONNECT answer, so that typing
// and its 59-second bound still hold. The bound is the connection's deadline,
// set when the CONNECT is sent and cleared at its answer, so a deadline dial
// sets once is replaced; a conn that caps every deadline set on it types the
// stall sooner. A nil dial keeps the default dialer.
func WithDialContext(dial func(ctx context.Context, network, addr string) (net.Conn, error)) TransportOption {
	if dial == nil {
		return nil
	}
	return dialOption(dial)
}

// ProxyFunc builds [WithProxy]'s function from the app's HTTP_PROXY,
// HTTPS_PROXY and NO_PROXY values with golang.org/x/net/http/httpproxy's
// matching, so localhost and loopback are never proxied. An empty value is
// unset; any other is checked with [proxyrule.ParseURL], the one proxy URL
// grammar. A refusal is a *[ProxyError], success a nil error. noProxy is not
// checked: httpproxy skips an entry it cannot use and exposes no check.
func ProxyFunc(httpProxy, httpsProxy, noProxy string) (func(*http.Request) (*url.URL, error), error) {
	if err := checkProxySetting(ProxyHTTP, httpProxy); err != nil {
		return nil, err
	}
	if err := checkProxySetting(ProxyHTTPS, httpsProxy); err != nil {
		return nil, err
	}
	cfg := httpproxy.Config{HTTPProxy: httpProxy, HTTPSProxy: httpsProxy, NoProxy: noProxy}
	forURL := cfg.ProxyFunc()
	return func(req *http.Request) (*url.URL, error) { return forURL(req.URL) }, nil
}

// checkProxySetting returns in's refusal when its non-empty value v breaks
// the grammar, else nil.
func checkProxySetting(in ProxyInput, v string) error {
	if v == "" {
		return nil
	}
	if _, err := proxyrule.ParseURL(v); err != nil {
		return &ProxyError{Input: in, Reason: settingReason(err)}
	}
	return nil
}

// settingReason is the reason of a [proxyrule.ParseURL] refusal: the
// *proxyrule.Error's own, or Unparsable for any other error, a typed nil
// included.
func settingReason(err error) proxyrule.Reason {
	if pe, ok := errors.AsType[*proxyrule.Error](err); ok && pe != nil {
		return pe.Reason
	}
	return proxyrule.Unparsable
}

// ProxyInput names the [ProxyFunc] setting a [ProxyError] refuses.
type ProxyInput int

const (
	// ProxyHTTP is ProxyFunc's httpProxy, the HTTP_PROXY value.
	ProxyHTTP ProxyInput = iota + 1
	// ProxyHTTPS is ProxyFunc's httpsProxy, the HTTPS_PROXY value.
	ProxyHTTPS
)

var proxyInputNames = [...]string{
	ProxyHTTP:  "HTTP_PROXY",
	ProxyHTTPS: "HTTPS_PROXY",
}

// String returns the name of the environment variable the input holds, or
// ProxyInput(n) for a value outside the constants.
func (i ProxyInput) String() string {
	if i >= ProxyHTTP && int(i) < len(proxyInputNames) {
		return proxyInputNames[i]
	}
	return "ProxyInput(" + strconv.Itoa(int(i)) + ")"
}

// ProxyError is [ProxyFunc]'s refusal of one setting. It holds the setting
// and the rule, never the value or a cause, and unwraps to nothing: a proxy
// URL can carry a password, url.Parse's own error quotes the whole value, and
// a caller logs this error at start.
type ProxyError struct {
	Input  ProxyInput
	Reason proxyrule.Reason
}

// Error renders Input and Reason alone; a nil *ProxyError renders
// "httpclient: invalid proxy setting".
func (e *ProxyError) Error() string {
	if e == nil {
		return "httpclient: invalid proxy setting"
	}
	return "invalid " + e.Input.String() + ": " + e.Reason.String()
}

// ProxyReason returns the refusal's reason as a fixed text from a closed
// set, Reason's String without Input, for a caller that names the setting
// itself. It never holds any part of the refused value. A nil *ProxyError
// answers "not a valid proxy setting".
func (e *ProxyError) ProxyReason() string {
	if e == nil {
		return "not a valid proxy setting"
	}
	return e.Reason.String()
}
