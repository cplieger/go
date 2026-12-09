package envx

import (
	"fmt"
	"strings"
)

// proxyKeys are the outbound proxy settings Proxy reads, each with the
// lowercase form it falls back to, in golang.org/x/net/http/httpproxy's
// FromEnvironment order.
var proxyKeys = [3][2]Key{
	{"HTTP_PROXY", "http_proxy"},
	{"HTTPS_PROXY", "https_proxy"},
	{"NO_PROXY", "no_proxy"},
}

// Proxy reads the outbound proxy settings HTTP_PROXY, HTTPS_PROXY and
// NO_PROXY, each falling back to its lowercase form when the uppercase one
// is empty or unset, and passes them to build once, an unset one as "".
// Pass httpclient.ProxyFunc as build. A refusal from build comes back
// wrapped, naming the keys that supplied a value and never a value: when
// build's error text holds one of them, that text is dropped and the error
// still wraps it for errors.Is and errors.As.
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
	return zero, &proxyError{keys: from, reason: proxyReason(err, values), err: err}
}

// proxyReason is err's text, or a fixed sentence when the text holds one of
// the values read, which can carry a proxy password.
func proxyReason(err error, values [3]string) string {
	text := err.Error()
	for _, v := range values {
		if v != "" && strings.Contains(text, v) {
			return "the proxy parser's error held a setting's value, so it is not shown"
		}
	}
	return text
}

// proxyError is Proxy's refusal. Its text is the keys and the reason alone.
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
