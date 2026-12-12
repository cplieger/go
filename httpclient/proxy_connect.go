package httpclient

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
)

// The reasons [ProxyConnectError.ProxyConnectReason] returns. Each is ssrf's
// ProxyReason label behind "proxy_", pinned by testdata/ssrf_proxy_table.json,
// which ssrf's suite reads too.
const (
	proxyAuthRequired = "proxy_auth_required"
	proxyRefused      = "proxy_refused"
	proxyUnavailable  = "proxy_unavailable"
	proxyDialFailed   = "proxy_dial_failed"
	proxyLookupFailed = "proxy_lookup_failed"
	proxyTLSFailed    = "proxy_tls_failed"
)

// ProxyConnectError is a failed tunnel through a [WithProxy] proxy: a CONNECT
// answer other than 200, a failed SOCKS5 handshake, or a proxy not reached or
// gone before its answer. Its text is a fixed reason, never the proxy's address, login or answer. It keeps
// net/http's *net.OpError, and any *net.DNSError under it, for [errors.As],
// [errors.Is] and Timeout; [errors.Unwrap] returns nil, so no chain walk
// renders them. Built transports type a CONNECT answer, and [Do], [GetBytes]
// and the [RetryRoundTripper] every failure; [ProxyConnectErrorOf] reads the
// raw OpError [New]'s client returns.
type ProxyConnectError struct {
	cause  *valueBox[error]
	reason string
}

// Error renders the reason alone.
func (e *ProxyConnectError) Error() string { return "httpclient: proxy connect failed: " + e.reason }

// ProxyConnectReason returns one of proxy_auth_required (a 407 answer or a
// refused SOCKS5 login), proxy_refused (any other answer but a 5xx or 200, a
// SOCKS5 reply 02, 07 or 08, or a SOCKS5 failure of unknown text),
// proxy_unavailable (a 5xx answer or a SOCKS5 reply 01 or 03 to 06),
// proxy_dial_failed (the proxy not reached, or closing or stalling before the
// tunnel was up), proxy_lookup_failed (the proxy's name did not resolve) and
// proxy_tls_failed (the https proxy refused the TLS handshake).
func (e *ProxyConnectError) ProxyConnectReason() string { return e.reason }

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

// ProxyConnectErrorOf returns the *ProxyConnectError in err's chain, or one
// built from its first *net.OpError when that has Op "proxyconnect" (the proxy
// was not reached, or on a built transport failed before its CONNECT answer)
// or "socks connect" (a SOCKS5 handshake failed), keeping that *net.OpError
// reachable through [errors.As]. An unknown SOCKS5 failure text reads
// proxy_refused. Any other err answers (nil, false), such as an https proxy's
// TLS close_notify before its answer (io.ErrUnexpectedEOF, CauseReset) and a
// malformed CONNECT answer (net/http's parse error).
func ProxyConnectErrorOf(err error) (*ProxyConnectError, bool) {
	if pce, ok := errors.AsType[*ProxyConnectError](err); ok {
		return pce, true
	}
	op, ok := errors.AsType[*net.OpError](err)
	if !ok {
		return nil, false
	}
	var reason string
	switch op.Op {
	case "proxyconnect":
		reason = proxyDialFailed
		switch {
		case isDNSFailure(op.Err):
			reason = proxyLookupFailed
		case isTLSFailure(op.Err):
			reason = proxyTLSFailed
		}
	case "socks connect":
		reason = socksReason(op.Err)
	default:
		return nil, false
	}
	return &ProxyConnectError{cause: boxValue[error](op), reason: reason}, true
}

// socksReasons are the texts net/http gives a SOCKS5 login or CONNECT refusal
// (net/http/socks_bundle.go). Replies 01 and 03 to 06 are the proxy failing
// on its side (RFC 1928 section 6), as ssrf splits them.
var socksReasons = map[string]string{
	"no acceptable authentication methods":            proxyAuthRequired,
	"username/password authentication failed":         proxyAuthRequired,
	"invalid username/password":                       proxyAuthRequired,
	"invalid username/password version":               proxyAuthRequired,
	"unknown error general SOCKS server failure":      proxyUnavailable,
	"unknown error connection not allowed by ruleset": proxyRefused,
	"unknown error network unreachable":               proxyUnavailable,
	"unknown error host unreachable":                  proxyUnavailable,
	"unknown error connection refused":                proxyUnavailable,
	"unknown error TTL expired":                       proxyUnavailable,
	"unknown error command not supported":             proxyRefused,
	"unknown error address type not supported":        proxyRefused,
}

// socksReason reads a SOCKS5 handshake failure: a close or a connection fault
// CauseOf names is proxy_dial_failed, a known refusal text its reason, and
// anything else proxy_refused, so a text a Go release changes never reads
// transient.
func socksReason(cause error) string {
	if errors.Is(cause, io.EOF) || CauseOf(cause) != CauseUnknown {
		return proxyDialFailed
	}
	if cause != nil {
		if reason, ok := socksReasons[cause.Error()]; ok {
			return reason
		}
	}
	return proxyRefused
}

// proxyConnectResponse answers every built transport's OnProxyConnectResponse.
// net/http opens a tunnel on 200 alone (transport.go, dialConn), so any other
// 2xx is refused here too rather than leave net/http's error, which renders
// the proxy's reason phrase.
func proxyConnectResponse(_ context.Context, _ *url.URL, _ *http.Request, resp *http.Response) error {
	switch {
	case resp.StatusCode == http.StatusOK:
		return nil
	case resp.StatusCode == http.StatusProxyAuthRequired:
		return &ProxyConnectError{reason: proxyAuthRequired}
	case resp.StatusCode/100 == 5:
		return &ProxyConnectError{reason: proxyUnavailable}
	}
	return &ProxyConnectError{reason: proxyRefused}
}

// withProxyConnectError returns err with a *net.OpError [ProxyConnectErrorOf]
// types at its top, or directly under a *url.Error, replaced by its
// *ProxyConnectError, and reports whether it replaced one. A *url.Error is rebuilt, never
// changed, since err is the caller's.
func withProxyConnectError(err error) (bool, error) {
	switch e := err.(type) {
	case *net.OpError:
		if pce, ok := ProxyConnectErrorOf(e); ok {
			return true, pce
		}
	case *url.Error:
		if changed, inner := withProxyConnectError(e.Err); changed {
			return true, &url.Error{Op: e.Op, URL: e.URL, Err: inner}
		}
	}
	return false, err
}
