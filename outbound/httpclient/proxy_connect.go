package httpclient

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strconv"

	"github.com/cplieger/go/outbound/internal/proxyrule"
)

// ProxyConnectReason names how a tunnel through a [WithProxy] proxy failed.
// The zero value names no reason.
type ProxyConnectReason int

// The reasons [ProxyConnectError.ProxyConnectReason] returns.
const (
	// ProxyAuthRequired means a 407 answer, a refused SOCKS5 login or no
	// SOCKS5 method the client offered.
	ProxyAuthRequired ProxyConnectReason = iota + 1
	// ProxyRefused means a CONNECT answer other than 200, 407 or a status
	// [proxyrule.RetryableConnectStatus] accepts, a SOCKS5 reply 02, 07 or 08,
	// or a SOCKS5 failure of unknown text.
	ProxyRefused
	// ProxyUnavailable means a CONNECT answer
	// [proxyrule.RetryableConnectStatus] accepts, or a SOCKS5 reply 01 or 03
	// to 06.
	ProxyUnavailable
	// ProxyDialFailed means the proxy was not reached, or closed the
	// connection or stalled before the tunnel was up.
	ProxyDialFailed
	// ProxyLookupFailed means the proxy's name did not resolve.
	ProxyLookupFailed
	// ProxyTLSFailed means the https proxy refused the TLS handshake.
	ProxyTLSFailed
)

var proxyConnectReasonNames = [...]string{
	ProxyAuthRequired: "proxy_auth_required",
	ProxyRefused:      "proxy_refused",
	ProxyUnavailable:  "proxy_unavailable",
	ProxyDialFailed:   "proxy_dial_failed",
	ProxyLookupFailed: "proxy_lookup_failed",
	ProxyTLSFailed:    "proxy_tls_failed",
}

// String returns the reason's snake_case label, or ProxyConnectReason(n) for a
// value outside the constants.
func (r ProxyConnectReason) String() string {
	if r >= ProxyAuthRequired && int(r) < len(proxyConnectReasonNames) {
		return proxyConnectReasonNames[r]
	}
	return "ProxyConnectReason(" + strconv.Itoa(int(r)) + ")"
}

// ProxyConnectError is a failed tunnel through a [WithProxy] proxy: a CONNECT
// answer other than 200, a failed SOCKS5 handshake, or a proxy not reached or
// gone before its answer. Its text is the reason's label, never the proxy's
// address, login or answer. Where it has a cause, [errors.As] hands out a
// fresh reduced copy of it (the *net.OpError with its Op and Net and no
// address) and [errors.Is] matches what that bounded cause admits;
// [errors.Unwrap] returns nil, and Timeout is the answer recorded when the
// failure was read. Find one with [ProxyConnectErrorOf].
type ProxyConnectError struct {
	cause  *valueBox[error]
	src    *source // the place a view built it for
	reason ProxyConnectReason
}

// Error renders the reason alone, and a nil receiver
// "httpclient: proxy connect failed".
func (e *ProxyConnectError) Error() string {
	if e == nil {
		return "httpclient: proxy connect failed"
	}
	return "httpclient: proxy connect failed: " + e.reason.String()
}

func (e *ProxyConnectError) placeOf() *source {
	if e == nil {
		return nil
	}
	return e.src
}

// ProxyConnectReason returns how the tunnel failed: one of the six constants
// on an error httpclient returns, 0 on a nil or zero-value one.
func (e *ProxyConnectError) ProxyConnectReason() ProxyConnectReason {
	if e == nil {
		return 0
	}
	return e.reason
}

// Timeout reports whether the failure behind a dial-side reason timed out,
// which [url.Error.Timeout] asks of the error it holds; a CONNECT answer is
// false.
func (e *ProxyConnectError) Timeout() bool { return e != nil && isTimeout(unbox(e.cause)) }

// Is forwards to the failure behind a dial-side reason.
func (e *ProxyConnectError) Is(target error) bool {
	return e != nil && errors.Is(unbox(e.cause), target)
}

// As forwards to the failure behind a dial-side reason.
func (e *ProxyConnectError) As(target any) bool {
	if e == nil {
		return false
	}
	cause := unbox(e.cause)
	return cause != nil && errors.As(cause, target)
}

// opProxyConnect and opSocksConnect are the Op of net/http's *net.OpError
// for a failure to reach a proxy and for a SOCKS5 handshake failure.
const (
	opProxyConnect = "proxyconnect"
	opSocksConnect = "socks connect"
)

// tunnelReason names a failed tunnel's reason from a *net.OpError's Op and
// its cause's facts, and reports false for an Op no tunnel uses. words is a
// SOCKS5 reply's text (socksText).
func tunnelReason(op string, cause facts, words string) (ProxyConnectReason, bool) {
	switch op {
	case opProxyConnect:
		switch {
		case cause.found&foundDNS != 0:
			return ProxyLookupFailed, true
		case cause.found&foundTLS != 0, cause.has(tlsBits):
			return ProxyTLSFailed, true
		}
		return ProxyDialFailed, true
	case opSocksConnect:
		return socksReason(cause, words), true
	}
	return 0, false
}

// socksReasons are the texts net/http gives a SOCKS5 login or CONNECT refusal
// (net/http/socks_bundle.go). Replies 01 and 03 to 06 are the proxy failing
// on its side (RFC 1928 section 6), as ssrf splits them.
var socksReasons = map[string]ProxyConnectReason{
	"no acceptable authentication methods":            ProxyAuthRequired,
	"username/password authentication failed":         ProxyAuthRequired,
	"invalid username/password":                       ProxyAuthRequired,
	"invalid username/password version":               ProxyAuthRequired,
	"unknown error general SOCKS server failure":      ProxyUnavailable,
	"unknown error connection not allowed by ruleset": ProxyRefused,
	"unknown error network unreachable":               ProxyUnavailable,
	"unknown error host unreachable":                  ProxyUnavailable,
	"unknown error connection refused":                ProxyUnavailable,
	"unknown error TTL expired":                       ProxyUnavailable,
	"unknown error command not supported":             ProxyRefused,
	"unknown error address type not supported":        ProxyRefused,
}

// socksReason reads a SOCKS5 handshake failure: a close or a connection fault
// CauseOf names is ProxyDialFailed, a known reply text its reason, and
// anything else ProxyRefused, so a text a Go release changes never reads
// transient.
func socksReason(cause facts, text string) ProxyConnectReason {
	if cause.has(eofBit) || cause.cause() != CauseUnknown {
		return ProxyDialFailed
	}
	if reason, ok := socksReasons[text]; ok {
		return reason
	}
	return ProxyRefused
}

// socksText is a SOCKS5 reply's words, which net/http's client writes with
// errors.New: the one foreign rendering this package reads, and only into a
// reason. A reduced cause is read from the value of the place it stands for.
// Any other cause, a nil one included, has none.
func socksText(cause error) string {
	if src := sourceOf(cause); src != nil {
		cause = src.rec.valueAt(src.at)
	}
	if reflect.TypeOf(cause) == errorStringType && !reflect.ValueOf(cause).IsNil() {
		return cause.Error()
	}
	return ""
}

var errorStringType = reflect.TypeOf(errors.New(""))

// proxyConnectResponse answers every built transport's OnProxyConnectResponse.
// net/http opens a tunnel on 200 alone (transport.go, dialConn), so any other
// 2xx is refused here too rather than leave net/http's error, which renders
// the proxy's reason phrase.
func proxyConnectResponse(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
	switch {
	case resp.StatusCode == http.StatusOK:
		return nil
	case resp.StatusCode == http.StatusProxyAuthRequired:
		return &ProxyConnectError{reason: ProxyAuthRequired}
	case proxyrule.RetryableConnectStatus(resp.StatusCode):
		return &ProxyConnectError{reason: ProxyUnavailable}
	}
	return &ProxyConnectError{reason: ProxyRefused}
}
