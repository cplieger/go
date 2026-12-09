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
// naming the keys that supplied a value, with build's text in which the
// spellings proxyNeedles lists read "[redacted]", and wraps nothing, so no
// error chain carries a value; build must not echo a value in another
// spelling.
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
	// One "[redacted]" per byte is the most redaction can grow the text, so
	// this cap never cuts.
	reason, _ := textsafe.RedactSingleLineCapped(text, len("[redacted]")*len(text), "...", proxyNeedles(values)...)
	return zero, &proxyError{keys: from, reason: reason}
}

// proxyNeedles is the spellings net/url's and httpproxy's errors carry a
// setting in: its single-line form, which also finds the raw value since
// RedactSingleLineCapped matches against the sanitized text, its %q
// spelling, and its password forms. A username alone is no needle.
func proxyNeedles(values [3]string) []string {
	var needles []string
	for _, v := range values {
		if v == "" {
			continue
		}
		q := strconv.Quote(v)
		needles = append(needles, textsafe.SanitizeSingleLine(v), q[1:len(q)-1])
		needles = append(needles, passwordForms(v)...)
	}
	return needles
}

// passwordForms is v's userinfo and password as written, decoded and
// re-encoded, parsed as written and with "http://" prepended as httpproxy
// retries a value with no scheme, or nothing when v carries no password.
func passwordForms(v string) []string {
	var forms []string
	if raw, ok := rawUserinfo(v); ok {
		if _, pw, ok := strings.Cut(raw, ":"); ok && pw != "" {
			forms = append(forms, raw, pw)
		}
	}
	for _, spelling := range [2]string{v, "http://" + v} {
		u, err := url.Parse(spelling)
		if err != nil || u.User == nil {
			continue
		}
		if pw, ok := u.User.Password(); ok && pw != "" {
			enc := u.User.String()
			_, encPw, _ := strings.Cut(enc, ":")
			forms = append(forms, enc, pw, encPw)
		}
	}
	return forms
}

// rawUserinfo is the userinfo of v as written: the authority, after "://"
// when present, up to its first "@".
func rawUserinfo(v string) (string, bool) {
	if _, rest, ok := strings.Cut(v, "://"); ok {
		v = rest
	}
	if i := strings.IndexAny(v, "/?#"); i >= 0 {
		v = v[:i]
	}
	user, _, ok := strings.Cut(v, "@")
	return user, ok
}

// proxyError is Proxy's refusal: the keys and the redacted reason.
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
