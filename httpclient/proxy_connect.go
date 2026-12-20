package httpclient

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
)

// ProxyConnectReason names how a tunnel through a [WithProxy] proxy failed.
// The zero value names no reason.
type ProxyConnectReason int

// The reasons [ProxyConnectError.ProxyConnectReason] returns.
const (
	// ProxyAuthRequired means a 407 answer, a refused SOCKS5 login or no
	// SOCKS5 method the client offered.
	ProxyAuthRequired ProxyConnectReason = iota + 1
	// ProxyRefused means a CONNECT answer other than 200, 407 or a 5xx
	// [IsRetryableStatus] accepts, a SOCKS5 reply 02, 07 or 08, or a SOCKS5
	// failure of unknown text.
	ProxyRefused
	// ProxyUnavailable means a 5xx answer [IsRetryableStatus] accepts, or a
	// SOCKS5 reply 01 or 03 to 06.
	ProxyUnavailable
	// ProxyDialFailed means the proxy was not reached, or closed the
	// connection or stalled before the tunnel was up.
	ProxyDialFailed
	// ProxyLookupFailed means the proxy's name did not resolve.
	ProxyLookupFailed
	// ProxyTLSFailed means the https proxy refused the TLS handshake.
	ProxyTLSFailed
)

// proxyConnectReasonNames are ssrf's ProxyReason labels behind "proxy_",
// pinned by testdata/ssrf_proxy_table.json, which ssrf's suite reads too.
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
// gone before its answer. Its text is a fixed reason, never the proxy's
// address, login or answer. [errors.As] and [errors.Is] reach a bounded,
// reduced copy of its cause: the *net.OpError with its Op and Net and no
// address, and a *net.DNSError or another cause under it within the
// reduction's cutoff; Timeout is the answer recorded when the failure was
// read. [errors.Unwrap] returns nil, so no chain walk renders them. Built
// transports type a CONNECT answer, and [Do], [GetBytes] and the
// [RetryRoundTripper] every failure; [ProxyConnectErrorOf] reads the raw
// OpError [New]'s client returns.
type ProxyConnectError struct {
	cause  *valueBox[error]
	reason ProxyConnectReason
	// fromOp marks one this package built from a tunnel operation's record:
	// a read replays that operation's place in its stead.
	fromOp bool
}

// Error renders the reason alone.
func (e *ProxyConnectError) Error() string {
	return "httpclient: proxy connect failed: " + e.reason.String()
}

// ProxyConnectReason returns how the tunnel failed, one of the six constants.
func (e *ProxyConnectError) ProxyConnectReason() ProxyConnectReason { return e.reason }

// Timeout reports whether the failure behind a dial-side reason timed out,
// which [url.Error.Timeout] asks of the error it holds; a CONNECT answer is
// false.
func (e *ProxyConnectError) Timeout() bool { return isTimeout(unbox(e.cause)) }

// Is forwards to the failure behind a dial-side reason.
func (e *ProxyConnectError) Is(target error) bool { return errors.Is(unbox(e.cause), target) }

// As forwards to the failure behind a dial-side reason.
func (e *ProxyConnectError) As(target any) bool {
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
// reason. A reduced reply is read from the value its view stands for. Any
// other cause, a nil one included, has none.
func socksText(cause error) string {
	if d, ok := cause.(*diagError); ok && d != nil {
		cause = unbox(d.own)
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
	case resp.StatusCode/100 == 5 && IsRetryableStatus(resp.StatusCode):
		return &ProxyConnectError{reason: ProxyUnavailable}
	}
	return &ProxyConnectError{reason: ProxyRefused}
}
