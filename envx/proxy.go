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
// is empty or unset, and passes them to build, an unset one as "".
// Pass httpclient.ProxyFunc as build, which must have no side effects: after
// a refusal Proxy calls it again with one value at a time and names the first
// key whose value alone is refused, or every key that supplied a value when
// none is. The refusal carries the reason build's error declares through a
// ProxyReason method copied unchanged, or "not a valid proxy setting" when it
// declares none or an empty one. It never shows build's error text, wraps
// nothing, and returns the zero T.
func Proxy[T any](build func(httpProxy, httpsProxy, noProxy string) (T, error)) (T, error) {
	return Source{}.Proxy(build)
}

// Proxy is the package-level [Proxy] over s.
func (s Source) Proxy[T any](build func(httpProxy, httpsProxy, noProxy string) (T, error)) (T, error) {
	var values [3]string
	var keys [3]Key
	for i, pair := range proxyKeys {
		for _, k := range pair {
			if v := s.getenv(k); v != "" {
				values[i], keys[i] = v, k
				break
			}
		}
	}
	got, err := build(values[0], values[1], values[2])
	if err == nil {
		return got, nil
	}
	var zero T
	for i, v := range values {
		if v == "" {
			continue
		}
		var alone [3]string
		alone[i] = v
		if _, aloneErr := build(alone[0], alone[1], alone[2]); aloneErr != nil {
			return zero, &proxyError{keys: []string{string(keys[i])}, reason: proxyReason(aloneErr)}
		}
	}
	var from []string
	for _, k := range keys {
		if k != "" {
			from = append(from, string(k))
		}
	}
	return zero, &proxyError{keys: from, reason: proxyReason(err)}
}

// proxyReason is the reason err declares, or noProxyReason.
func proxyReason(err error) string {
	if r, ok := errors.AsType[proxyReasoner](err); ok && r.ProxyReason() != "" {
		return r.ProxyReason()
	}
	return noProxyReason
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
