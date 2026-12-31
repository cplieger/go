package httpclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/go/core/urlform"
	"github.com/cplieger/go/proxyrule"
	"golang.org/x/net/http/httpproxy"
	"golang.org/x/net/idna"
)

// TransportOption configures the transport [New], [Transport] and
// [CATransport] build. It is sealed like [DoOption]: only [WithProxy] and
// [WithDialContext] implement it.
type TransportOption interface{ applyTransport(*http.Transport) }

type proxyOption func(*http.Request) (*url.URL, error)

func (o proxyOption) applyTransport(t *http.Transport) { t.Proxy = o }

// WithProxy sets the transport's [http.Transport.Proxy] to proxy, which
// net/http asks before each request: a nil URL dials direct. proxy sees the
// request's method, its context and the scheme and host it goes to, and
// neither the rest of the address nor a header, since a key can stand there.
// Without it, or with a nil proxy, the transport dials every host direct.
// [HomeProxyFunc] and [ProxyFunc] build proxy from an app's proxy settings. A URL whose scheme is not
// lowercase http, https, socks5 or socks5h fails the request with a
// *[proxyrule.Error] before anything is dialed: net/http would talk to that
// proxy without TLS, its password included.
func WithProxy(proxy func(*http.Request) (*url.URL, error)) TransportOption {
	if proxy == nil {
		return proxyOption(nil)
	}
	return proxyOption(func(r *http.Request) (*url.URL, error) {
		u, err := proxy(proxyView(r))
		if err != nil || u == nil {
			return u, err
		}
		if refused, ok := errors.AsType[*proxyrule.Error](proxyrule.CheckURL(u)); ok && refused.Reason == proxyrule.UnsupportedScheme {
			return nil, refused
		}
		return u, nil
	})
}

type dialOption func(ctx context.Context, network, addr string) (net.Conn, error)

func (o dialOption) applyTransport(t *http.Transport) { t.DialContext = o }

// proxyView is what a proxy function gets to see of r.
func proxyView(r *http.Request) *http.Request {
	view := &http.Request{Method: r.Method, URL: &url.URL{Scheme: r.URL.Scheme, Host: r.URL.Host}, Host: r.URL.Host, Header: http.Header{}}
	return view.WithContext(r.Context())
}

// WithDialContext sets the transport's [http.Transport.DialContext] to dial,
// which opens every connection, a proxy's included. The builder wraps dial
// so a proxy's close or stall before its CONNECT answer stays typed, with its
// 59-second bound, when the dial's context has a Done channel of its own. The
// bound is the connection's deadline, set when the CONNECT is sent and cleared
// at its answer, so a deadline dial sets once is replaced; a conn that caps
// every deadline types the stall sooner, and one whose SetDeadline fails is
// closed as proxy_dial_failed. A nil dial keeps the default dialer.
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

// HomeProxyFunc is [ProxyFunc] for an app that calls machines of its own network beside the
// internet, such as one that asks a media server at home. An address at home is dialed
// direct in every case, since a proxy that leads to the internet mostly cannot reach it: a
// private, shared, link-local or loopback address, a name without a dot, and one that ends
// as the names of home networks do, such as nas.lan or nas.fritz.box (the README has the
// list). A name is not looked up. noProxy adds to these.
func HomeProxyFunc(httpProxy, httpsProxy, noProxy string) (func(*http.Request) (*url.URL, error), error) {
	proxy, err := ProxyFunc(httpProxy, httpsProxy, noProxy)
	if err != nil {
		return nil, err
	}
	return func(req *http.Request) (*url.URL, error) {
		if atHome(req.URL.Hostname()) {
			return nil, nil //nolint:nilnil // http.Transport.Proxy's word for "no proxy"
		}
		return proxy(req)
	}, nil
}

// sharedAddrs is what a provider or a private network such as Tailscale gives out, and
// nobody on the internet has (RFC 6598).
var sharedAddrs = netip.MustParsePrefix("100.64.0.0/10")

// homeNames end the names of machines at home. Nobody can register one of the first six on
// the internet (RFC 6762, RFC 8375, RFC 6761, and what ICANN has set aside), routers give
// out .lan, .home and .localdomain, and AVM's give out .fritz.box, its own name.
var homeNames = []string{".local", ".home.arpa", ".localhost", ".internal", ".home", ".localdomain", ".lan", ".fritz.box"}

func atHome(host string) bool {
	if !urlform.IsASCIIHost(host) { // net/http dials what this makes of it, with other dots
		if ascii, err := idna.Lookup.ToASCII(host); err == nil {
			host = ascii
		}
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || sharedAddrs.Contains(ip)
	}
	host = "." + strings.ToLower(strings.TrimSuffix(host, "."))
	return strings.LastIndexByte(host, '.') == 0 || slices.ContainsFunc(homeNames, func(end string) bool { return strings.HasSuffix(host, end) })
}

func checkProxySetting(in ProxyInput, v string) error {
	if v == "" {
		return nil
	}
	if _, err := proxyrule.ParseURL(v); err != nil {
		return &ProxyError{Input: in, Reason: settingReason(err)}
	}
	return nil
}

func settingReason(err error) proxyrule.Reason {
	if pe, ok := errors.AsType[*proxyrule.Error](err); ok && pe != nil {
		return pe.Reason
	}
	return proxyrule.Unparsable
}

// ProxyInput names the setting of [ProxyFunc] or [HomeProxyFunc] a [ProxyError] refuses.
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

// ProxyError is the refusal of one setting by [ProxyFunc] or [HomeProxyFunc]. It holds the setting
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

// ProxyReason returns Reason's String without Input, for a caller that names
// the setting itself. It never holds any part of the refused value. A nil *ProxyError
// answers "not a valid proxy setting".
func (e *ProxyError) ProxyReason() string {
	if e == nil {
		return "not a valid proxy setting"
	}
	return e.Reason.String()
}
