package envx

import "strings"

// proxyKeys are the outbound proxy settings Proxy reads, lowercase form
// first, the order golang.org/x/net/http/httpproxy's FromEnvironment reads
// them in from x/net v0.58.0 (golang/go#79656).
var proxyKeys = [3][2]Key{
	{K("http_proxy"), K("HTTP_PROXY")},
	{K("https_proxy"), K("HTTPS_PROXY")},
	{K("no_proxy"), K("NO_PROXY")},
}

// proxyReason is every refusal's reason. build's error is never read, since
// its text or a reason it declares can hold a setting, and a setting can
// carry credentials, as in http://user:pass@proxy:3128.
const proxyReason = "not a valid proxy setting"

// Proxy reads http_proxy, https_proxy and no_proxy, each falling back to its
// uppercase form when empty or unset, and passes them to build, an unset one
// as ""; pass httpclient.HomeProxyFunc, or ProxyFunc where a network at home is
// reached through the proxy alone. On a refusal Proxy calls build again with
// one value at a time, so build must have no side effects, and names the first
// key refused alone, or every set key when none is, with the fixed reason "not
// a valid proxy setting". It never reads build's error, wraps nothing, and
// returns the zero T. A panic in build is raised again as "envx: Proxy's build
// panicked", as [Source] does for its callbacks.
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
	got, ok := tryProxy(build, values)
	if ok {
		return got, nil
	}
	var zero T
	for i, v := range values {
		if v == "" {
			continue
		}
		var alone [3]string
		alone[i] = v
		if _, ok := tryProxy(build, alone); !ok {
			return zero, &proxyError{keys: []string{keys[i].name}}
		}
	}
	var from []string
	for _, k := range keys {
		if k.name != "" {
			from = append(from, k.name)
		}
	}
	return zero, &proxyError{keys: from}
}

// tryProxy calls build on values under guard and reports whether it
// accepted them.
func tryProxy[T any](build func(httpProxy, httpsProxy, noProxy string) (T, error), values [3]string) (got T, ok bool) {
	var err error
	guard("Proxy's build", func() { got, err = build(values[0], values[1], values[2]) })
	return got, err == nil
}

// proxyError is Proxy's refusal: the keys and the fixed reason.
type proxyError struct {
	keys []string
}

func (e *proxyError) Error() string {
	if len(e.keys) == 0 {
		return "outbound proxy settings: " + proxyReason
	}
	return "environment variable " + strings.Join(e.keys, ", ") + ": " + proxyReason
}
