package envx

import (
	"errors"
	"fmt"
	"strings"
)

// proxyKeys are the outbound proxy settings Proxy reads, lowercase form
// first, the order golang.org/x/net/http/httpproxy's FromEnvironment reads
// them in from x/net v0.58.0 (golang/go#79656).
var proxyKeys = [3][2]Key{
	{"http_proxy", "HTTP_PROXY"},
	{"https_proxy", "HTTPS_PROXY"},
	{"no_proxy", "NO_PROXY"},
}

// proxyReasoner is the error a parser returns to give Proxy a reason to
// show. Proxy copies ProxyReason's answer into the refusal unchanged, so
// its implementer must answer a fixed text that holds no setting, as
// httpclient.ProxyError's does.
type proxyReasoner interface {
	error
	ProxyReason() string
}

// noProxyReason is the reason Proxy shows when the parser's error declares
// none, since its free text may hold a value.
const noProxyReason = "not a valid proxy setting"

// Proxy reads the outbound proxy settings, http_proxy, https_proxy and
// no_proxy, each falling back to its uppercase form when the lowercase one
// is empty or unset, and passes them to build once, an unset one as "".
// Pass httpclient.ProxyFunc as build. A refusal from build comes back
// naming the keys that supplied a value, with the reason build's error
// declares through a ProxyReason method copied unchanged, or "not a valid
// proxy setting" when it declares none or an empty one. It never shows
// build's error text, wraps nothing, and returns the zero T.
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
	reason := noProxyReason
	if r, ok := errors.AsType[proxyReasoner](err); ok && r.ProxyReason() != "" {
		reason = r.ProxyReason()
	}
	var zero T
	return zero, &proxyError{keys: from, reason: reason}
}

// proxyError is Proxy's refusal: the keys and the fixed reason.
type proxyError struct {
	reason string
	keys   []string
}

func (e *proxyError) Error() string {
	if len(e.keys) == 0 {
		return "outbound proxy settings: " + e.reason
	}
	return fmt.Sprintf("environment variable %s: %s", strings.Join(e.keys, ", "), e.reason)
}
