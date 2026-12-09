package envx

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/cplieger/go/textsafe"
)

// proxyKeys are the outbound proxy settings Proxy reads, lowercase form
// first, the order golang.org/x/net/http/httpproxy's FromEnvironment reads
// them in from x/net v0.58.0 (golang/go#79656).
var proxyKeys = [3][2]Key{
	{"http_proxy", "HTTP_PROXY"},
	{"https_proxy", "HTTPS_PROXY"},
	{"no_proxy", "NO_PROXY"},
}

// Proxy reads the outbound proxy settings, http_proxy, https_proxy and
// no_proxy, each falling back to its uppercase form when the lowercase one
// is empty or unset, and passes them to build once, an unset one as "".
// Pass httpclient.ProxyFunc as build. A refusal from build comes back
// naming the keys that supplied a value, with build's text in which every
// form of a value, or its userinfo, reads "[redacted]"; it wraps build's
// error only when nothing was redacted, so no rendering reachable from it
// shows a value.
func Proxy[T any](build func(httpProxy, httpsProxy, noProxy string) (T, error)) (T, error) {
	return Source{}.Proxy(build)
}

// Proxy is the package-level [Proxy] over s.
func (s Source) Proxy[T any](build func(httpProxy, httpsProxy, noProxy string) (T, error)) (T, error) {
	var values [3]string
	var from []string
	for i, keys := range proxyKeys {
		for _, k := range keys {
			if v := s.getenv(k); v != "" {
				values[i] = v
				from = append(from, string(k))
				break
			}
		}
	}
	got, err := build(values[0], values[1], values[2])
	if err == nil {
		return got, nil
	}
	var zero T
	text := err.Error()
	reason, _ := textsafe.RedactSingleLineCapped(text, 4*len(text)+64, "...", proxyNeedles(values)...)
	pe := &proxyError{keys: from, reason: reason}
	if reason == textsafe.SanitizeSingleLine(text) {
		pe.err = err
	}
	return zero, pe
}

// proxyNeedles is every form in which a parser's error can carry a
// setting: the value, its %q spelling (net/url's and httpproxy's errors
// quote the URL), and the userinfo and password of one that parses.
func proxyNeedles(values [3]string) []string {
	var needles []string
	for _, v := range values {
		if v == "" {
			continue
		}
		q := strconv.Quote(v)
		needles = append(needles, v, q[1:len(q)-1])
		if u, err := url.Parse(v); err == nil && u.User != nil {
			p, _ := u.User.Password()
			needles = append(needles, u.User.String(), p)
		}
	}
	return needles
}

// proxyError is Proxy's refusal: the keys and the redacted reason.
type proxyError struct {
	err    error
	reason string
	keys   []string
}

func (e *proxyError) Error() string {
	if len(e.keys) == 0 {
		return "outbound proxy settings: " + e.reason
	}
	return fmt.Sprintf("environment variable %s: %s", strings.Join(e.keys, ", "), e.reason)
}

func (e *proxyError) Unwrap() error { return e.err }
