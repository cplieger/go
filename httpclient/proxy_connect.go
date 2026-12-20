package httpclient

import (
	"context"
	"errors"
	"net"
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
// address, login or answer. It keeps net/http's *net.OpError, and any
// *net.DNSError under it, for [errors.As], [errors.Is] and Timeout;
// [errors.Unwrap] returns nil, so no chain walk renders them. Built transports
// type a CONNECT answer, and [Do], [GetBytes] and the [RetryRoundTripper]
// every failure; [ProxyConnectErrorOf] reads the raw OpError [New]'s client
// returns.
type ProxyConnectError struct {
	cause  *valueBox[error]
	reason ProxyConnectReason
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

// ProxyConnectErrorOf returns the first non-nil *ProxyConnectError in err's
// tree, in errors.As's order, else one built from the first *net.OpError with
// Op "proxyconnect" (the proxy not reached, or a built transport failing before
// its CONNECT answer) or "socks connect" (a failed SOCKS5 handshake), which
// stays reachable through [errors.As]; an unknown SOCKS5 failure text reads
// [ProxyRefused]. Anything else answers (nil, false): an https proxy's TLS
// close_notify before its answer, a malformed CONNECT answer, and one past the
// 128 slots, nil ones included, that each of its two searches reads itself.
func ProxyConnectErrorOf(err error) (*ProxyConnectError, bool) {
	if pce, ok := firstOf(err, func(e *ProxyConnectError) bool { return e != nil }); ok {
		return pce, true
	}
	op, ok := firstOf(err, func(e *net.OpError) bool { return e != nil && (e.Op == opProxyConnect || e.Op == opSocksConnect) })
	if !ok {
		return nil, false
	}
	return tunnelError(op)
}

// firstOf returns the first T in err's tree that keep accepts, a value of
// type T or one its As hands out, in errors.As's pre-order, reading at most
// scanBudget slots itself; a match keep rejects, such as a nil pointer or a
// *net.OpError of no tunnel, is passed over.
func firstOf[T error](err error, keep func(T) bool) (T, bool) {
	f := finder[T]{keep: keep, left: scanBudget}
	return f.find(err)
}

type finder[T error] struct {
	keep func(T) bool
	left int
}

// find charges every slot it reads, a nil one included, as the walker does.
func (f *finder[T]) find(e error) (T, bool) {
	var zero T
	if f.left == 0 {
		return zero, false
	}
	f.left--
	if e == nil {
		return zero, false
	}
	if t, ok := f.match(e); ok || f.left == 0 {
		return t, ok
	}
	many, one := unwrapped(e)
	if one != nil {
		many = []error{one}
	}
	for _, k := range many {
		if f.left == 0 {
			break
		}
		if t, ok := f.find(k); ok {
			return t, true
		}
	}
	return zero, false
}

func (f *finder[T]) match(e error) (T, bool) {
	if t, ok := e.(T); ok && f.keep(t) {
		return t, true
	}
	if a, ok := e.(asser); ok {
		if t, ok := aliasValue[T](a); ok && f.keep(t) {
			return t, true
		}
	}
	var zero T
	return zero, false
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
// reason. Any other cause, a nil one included, has none.
func socksText(cause error) string {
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

// withProxyConnectError returns err with a tunnel's *net.OpError at its top,
// or directly under a *url.Error, replaced by its *ProxyConnectError. A
// *url.Error is rebuilt, never changed, since err is the caller's.
func withProxyConnectError(err error) error {
	switch e := err.(type) {
	case *net.OpError:
		if pce, ok := tunnelError(e); ok {
			return pce
		}
	case *url.Error:
		if e == nil {
			break
		}
		if op, ok := e.Err.(*net.OpError); ok {
			if pce, ok := tunnelError(op); ok {
				return &url.Error{Op: e.Op, URL: e.URL, Err: pce}
			}
		}
	}
	return err
}

// tunnelError is op's *ProxyConnectError when op is a tunnel's.
func tunnelError(op *net.OpError) (*ProxyConnectError, bool) {
	if op == nil || op.Op != opProxyConnect && op.Op != opSocksConnect {
		return nil, false
	}
	s := walker{left: scanBudget}
	reason, _ := s.op(op)
	if !reason.ok {
		return nil, false
	}
	return &ProxyConnectError{cause: boxValue[error](op), reason: reason.v}, true
}
