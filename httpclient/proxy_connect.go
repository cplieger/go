package httpclient

import (
	"context"
	"errors"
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

// ProxyConnectError is a failed tunnel through a [WithProxy] proxy: its
// CONNECT answer was not 200, or the proxy could not be reached. Its text is a
// fixed reason, never the proxy's address, login or answer. A failure to reach
// it keeps net/http's *net.OpError, and any *net.DNSError under it, for
// [errors.As], [errors.Is] and Timeout; [errors.Unwrap] returns nil, so no
// chain walk renders them. Built transports type a CONNECT answer; [Do],
// [GetBytes] and the [RetryRoundTripper] type both. [New]'s client is plain
// net/http: [ProxyConnectErrorOf] reads the raw OpError its Do returns.
type ProxyConnectError struct {
	cause  *valueBox[error]
	reason string
}

// Error renders the reason alone.
func (e *ProxyConnectError) Error() string { return "httpclient: proxy connect failed: " + e.reason }

// ProxyConnectReason returns one of proxy_auth_required (a 407 answer),
// proxy_refused (any other answer but a 5xx or 200), proxy_unavailable (a
// 5xx answer), proxy_dial_failed (a stalled TLS handshake included),
// proxy_lookup_failed (the proxy's name did not resolve) and proxy_tls_failed
// (the https proxy refused the TLS handshake: a certificate or an alert).
func (e *ProxyConnectError) ProxyConnectReason() string { return e.reason }

// Timeout reports whether the failure to reach the proxy timed out, which
// [url.Error.Timeout] asks of the error it holds; a CONNECT answer is false.
func (e *ProxyConnectError) Timeout() bool {
	t, ok := unbox(e.cause).(interface{ Timeout() bool })
	return ok && t.Timeout()
}

// Is forwards to the failure behind a dial-side reason.
func (e *ProxyConnectError) Is(target error) bool { return errors.Is(unbox(e.cause), target) }

// As forwards to the failure behind a dial-side reason.
func (e *ProxyConnectError) As(target any) bool {
	cause := unbox(e.cause)
	return cause != nil && errors.As(cause, target)
}

// ProxyConnectErrorOf returns the *ProxyConnectError in err's chain, or one
// built from a *net.OpError with Op "proxyconnect" in it, which keeps that
// *net.OpError reachable through [errors.As]. Any other err answers
// (nil, false).
func ProxyConnectErrorOf(err error) (*ProxyConnectError, bool) {
	if pce, ok := errors.AsType[*ProxyConnectError](err); ok {
		return pce, true
	}
	op, ok := errors.AsType[*net.OpError](err)
	if !ok || op.Op != "proxyconnect" {
		return nil, false
	}
	reason := proxyDialFailed
	switch {
	case isDNSFailure(op.Err):
		reason = proxyLookupFailed
	case isTLSFailure(op.Err):
		reason = proxyTLSFailed
	}
	return &ProxyConnectError{cause: boxValue[error](op), reason: reason}, true
}

// proxyConnectResponse is every built transport's OnProxyConnectResponse.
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

// withProxyConnectError returns err with a proxyconnect *net.OpError at its
// top, or directly under a *url.Error, replaced by its *ProxyConnectError,
// and reports whether it replaced one. A *url.Error is rebuilt, never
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
