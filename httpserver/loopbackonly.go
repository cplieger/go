package httpserver

import (
	"net/http"
	"slices"
	"strings"

	"github.com/cplieger/go/core/errcode"
)

// LoopbackOnly is middleware that admits a request only when LoopbackRequest
// passes and ProxiedRequest finds no forwarding or browser header, and answers
// every other request 403 through WriteError with the code "loopback_only".
// The header check refuses a same-host reverse proxy that sends one, since such
// a proxy rewrites Host to its upstream address and so passes LoopbackRequest.
// It is not authentication: a same-host proxy that sends none passes.
// WithLoopbackError sets the code and message, WithLoopbackResponder the
// renderer.
func LoopbackOnly(opts ...LoopbackOption) Middleware {
	c := &loopbackConfig{
		code:      loopbackRefusalCode,
		msg:       loopbackRefusalMsg,
		responder: WriteError,
	}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !LoopbackRequest(r) || ProxiedRequest(r.Header) {
				c.responder(w, r, http.StatusForbidden, c.code, c.msg)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// LoopbackOption configures LoopbackOnly.
type LoopbackOption func(*loopbackConfig)

// loopbackConfig holds resolved LoopbackOnly configuration.
type loopbackConfig struct {
	responder ErrorResponder
	code      errcode.Code
	msg       string
}

// WithLoopbackError sets the code and message of LoopbackOnly's 403. A code
// outside CodeSpecs carries an empty remediation.
func WithLoopbackError(code errcode.Code, msg string) LoopbackOption {
	return func(c *loopbackConfig) { c.code, c.msg = code, msg }
}

// WithLoopbackResponder sets the ErrorResponder that writes LoopbackOnly's
// 403, in place of WriteError's JSON envelope; it receives the status, code and
// message, so it composes with WithLoopbackError. A responder is also the place
// to log a refusal. A nil fn is ignored, keeping the default.
func WithLoopbackResponder(fn ErrorResponder) LoopbackOption {
	return func(c *loopbackConfig) {
		if fn != nil {
			c.responder = fn
		}
	}
}

// loopbackRefusalCode and loopbackRefusalMsg are the default refusal's
// envelope code and message. The default code is shared across services
// because it is what an operator's log queries and alert rules key on.
const (
	loopbackRefusalCode errcode.Code = "loopback_only"
	loopbackRefusalMsg  string       = "this endpoint is loopback-only; call it from inside the container"
)

// forwardingHeaders are the headers a proxy or a tunnel writes into a request,
// beside every X-Forwarded one.
var forwardingHeaders = []string{
	"Forwarded", "X-Real-Ip", "Via", "Cf-Connecting-Ip", "True-Client-Ip", "X-Client-Ip", "Fastly-Client-Ip",
}

// browserHeaders are what a page's request carries and a command line's does
// not. Some HTTP libraries send an empty Origin, so only a value counts.
var browserHeaders = []string{"Sec-Fetch-Site", "Origin"}

// forwardingSeen reports whether h has a field a proxy writes, an empty one too.
func forwardingSeen(h http.Header) bool {
	for name := range h {
		if strings.HasPrefix(name, "X-Forwarded-") || slices.Contains(forwardingHeaders, name) {
			return true
		}
	}
	return false
}

// ProxiedRequest reports whether h carries any evidence the request was forwarded
// by a proxy, in an empty header too, or issued by a browser.
//
// Exported alongside the middleware because the header SET is the drifting
// knowledge: two consumers had hand-rolled it, and a consumer that cannot adopt
// the middleware wholesale (one with its own admission pipeline) should still be
// able to share the list rather than maintain a third copy. It is a positive
// signal only — never treat a missing header as evidence of anything.
func ProxiedRequest(h http.Header) bool {
	return forwardingSeen(h) || slices.ContainsFunc(browserHeaders, func(name string) bool {
		return slices.ContainsFunc(h[name], func(v string) bool { return v != "" })
	})
}
