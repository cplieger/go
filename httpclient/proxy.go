package httpclient

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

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
// unset. A proxy must be an http, https, socks5 or socks5h URL with a valid
// host, an optional port, no path other than /, no query, no fragment and a
// login its scheme can carry; each [ProxyReason] states its rule. A refusal
// is a *[ProxyError], success a nil error. noProxy is not checked: httpproxy
// skips an entry it cannot use and exposes no check.
func ProxyFunc(httpProxy, httpsProxy, noProxy string) (func(*http.Request) (*url.URL, error), error) {
	if r := checkProxyURL(httpProxy); r != 0 {
		return nil, &ProxyError{Input: ProxyHTTP, Reason: r}
	}
	if r := checkProxyURL(httpsProxy); r != 0 {
		return nil, &ProxyError{Input: ProxyHTTPS, Reason: r}
	}
	cfg := httpproxy.Config{HTTPProxy: httpProxy, HTTPSProxy: httpsProxy, NoProxy: noProxy}
	forURL := cfg.ProxyFunc()
	return func(req *http.Request) (*url.URL, error) { return forURL(req.URL) }, nil
}

// checkProxyURL returns the first rule a non-empty proxy value v breaks, or
// zero when it has none. url.Parse's error is dropped because it quotes v.
func checkProxyURL(v string) ProxyReason {
	if v == "" {
		return 0
	}
	if !strings.Contains(v, "://") {
		return ProxyNoScheme
	}
	u, err := url.Parse(v)
	switch {
	case err != nil:
		return ProxyUnparsable
	case !dialableScheme(u.Scheme):
		return ProxyUnsupportedScheme
	case u.Hostname() == "":
		return ProxyNoHost
	case !validProxyHost(u.Hostname()):
		return ProxyBadHost
	case !validPort(u.Port()):
		return ProxyBadPort
	case u.Path != "" && u.Path != "/":
		return ProxyHasPath
	case u.RawQuery != "" || u.ForceQuery:
		return ProxyHasQuery
	case u.Fragment != "":
		return ProxyHasFragment
	case !carriesLogin(u):
		return ProxyBadUserinfo
	}
	return 0
}

// validProxyHost reports whether h is an IP literal or a name in ProxyFunc's
// DNS host grammar. A zone is accepted: net/http dials a zoned link-local
// proxy, and only a check that judges addresses has a reason to refuse it.
func validProxyHost(h string) bool {
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	name := strings.TrimSuffix(h, ".")
	if name == "" || len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	for _, l := range labels {
		if !validLabel(l) {
			return false
		}
	}
	return !endsInNumber(labels[len(labels)-1])
}

func validLabel(l string) bool {
	if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	return strings.Trim(l, labelBytes) == ""
}

const labelBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"

// endsInNumber is WHATWG URL's ends-in-a-number checker: a last label of
// decimal digits, or 0x followed by zero or more hex digits, makes the host
// an IPv4 address (https://url.spec.whatwg.org/#ends-in-a-number-checker).
func endsInNumber(l string) bool {
	digits, ok := strings.CutPrefix(strings.ToLower(l), "0x")
	if !ok {
		return l != "" && strings.Trim(l, "0123456789") == ""
	}
	return strings.Trim(digits, "0123456789abcdef") == ""
}

// carriesLogin reports whether u's scheme can send its userinfo: net/http's
// SOCKS5 client refuses what RFC 1929 cannot encode whenever the proxy asks
// for a login.
func carriesLogin(u *url.URL) bool {
	if u.User == nil {
		return true
	}
	user := u.User.Username()
	if u.Scheme == "socks5" || u.Scheme == "socks5h" {
		pass, _ := u.User.Password()
		return user != "" && len(user) <= 255 && len(pass) <= 255
	}
	return !strings.Contains(user, ":")
}

// dialableScheme reports whether s is a proxy scheme net/http's Transport
// dials (https://pkg.go.dev/net/http#Transport.Proxy, and dialConn in
// go1.27.5's src/net/http/transport.go).
func dialableScheme(s string) bool {
	switch s {
	case "http", "https", "socks5", "socks5h":
		return true
	}
	return false
}

// validPort reports whether p is empty or a port in 1-65535; url.Parse has
// already refused a port that is not all digits.
func validPort(p string) bool {
	if p == "" {
		return true
	}
	n, err := strconv.ParseUint(p, 10, 16)
	return err == nil && n != 0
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

// ProxyReason names the rule a refused [ProxyFunc] value breaks.
type ProxyReason int

const (
	// ProxyNoScheme means the value has no scheme:// prefix, such as a bare
	// host:port.
	ProxyNoScheme ProxyReason = iota + 1
	// ProxyUnparsable means url.Parse refuses the value.
	ProxyUnparsable
	// ProxyUnsupportedScheme means the scheme is not http, https, socks5 or
	// socks5h.
	ProxyUnsupportedScheme
	// ProxyNoHost means the URL has no host.
	ProxyNoHost
	// ProxyBadPort means the port is outside 1-65535.
	ProxyBadPort
	// ProxyHasPath means the URL has a path other than "/".
	ProxyHasPath
	// ProxyHasQuery means the URL has a query, an empty one included.
	ProxyHasQuery
	// ProxyHasFragment means the URL has a non-empty fragment.
	ProxyHasFragment
	// ProxyBadHost means the host is neither an IP literal, a zoned one
	// included, nor a name of 1 to 63 byte labels of letters, digits, hyphens
	// and underscores, none hyphen-bounded, at most 253 bytes after one
	// trailing dot, whose last label is not a number (WHATWG URL's "ends in a
	// number").
	ProxyBadHost
	// ProxyBadUserinfo means the scheme's login cannot carry the userinfo: an
	// http or https username holds a colon (RFC 7617 section 2), or a socks5
	// or socks5h username is empty or over 255 bytes, or its password is over
	// 255 (RFC 1929).
	ProxyBadUserinfo
)

var proxyReasonNames = [...]string{
	ProxyNoScheme:          "no_scheme",
	ProxyUnparsable:        "unparsable",
	ProxyUnsupportedScheme: "unsupported_scheme",
	ProxyNoHost:            "no_host",
	ProxyBadPort:           "bad_port",
	ProxyHasPath:           "has_path",
	ProxyHasQuery:          "has_query",
	ProxyHasFragment:       "has_fragment",
	ProxyBadHost:           "bad_host",
	ProxyBadUserinfo:       "bad_userinfo",
}

// String returns the reason's snake_case name, or ProxyReason(n) for a value
// outside the constants.
func (r ProxyReason) String() string {
	if r >= ProxyNoScheme && int(r) < len(proxyReasonNames) {
		return proxyReasonNames[r]
	}
	return "ProxyReason(" + strconv.Itoa(int(r)) + ")"
}

// ProxyError is [ProxyFunc]'s refusal of one setting. It holds the setting
// and the rule, never the value or a cause, and unwraps to nothing: a proxy
// URL can carry a password, url.Parse's own error quotes the whole value, and
// a caller logs this error at start.
type ProxyError struct {
	Input  ProxyInput
	Reason ProxyReason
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
