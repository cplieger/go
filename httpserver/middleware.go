package httpserver

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/core/slogx"
)

// Middleware is the standard net/http decorator shape: it wraps an http.Handler
// and returns a new one. It is a type alias, so any plain
// func(http.Handler) http.Handler value is a Middleware without conversion.
type Middleware = func(http.Handler) http.Handler

// Chain wraps h with mw, the first listed outermost: Chain(h, A, B, C) is
// A(B(C(h))), so a request flows A, B, C, h and the response unwinds back. A
// nil middleware is skipped, so an entry can be conditional.
func Chain(h http.Handler, mw ...Middleware) http.Handler {
	// Apply in reverse so the first-listed middleware ends up outermost.
	for _, m := range slices.Backward(mw) {
		if m != nil {
			h = m(h)
		}
	}
	return h
}

// recoverConfig holds resolved Recoverer configuration.
type recoverConfig struct {
	logger    *slog.Logger
	hook      func(v any, stack []byte)
	responder ErrorResponder
}

// RecoverOption configures Recoverer.
type RecoverOption func(*recoverConfig)

// WithRecoverLogger sets the slog.Logger used to report a recovered panic.
// Nil, the default, means slog.Default() as it is when the panic is logged.
func WithRecoverLogger(l *slog.Logger) RecoverOption {
	return func(c *recoverConfig) { c.logger = l }
}

// WithPanicHook registers a callback invoked with the recovered value and the
// captured stack when a panic is caught. Use it to increment a metric or notify
// an error tracker. It runs after the panic is logged and before the 500
// response is written; a nil hook is ignored.
func WithPanicHook(fn func(v any, stack []byte)) RecoverOption {
	return func(c *recoverConfig) {
		if fn != nil {
			c.hook = fn
		}
	}
}

// WithRecoverResponder sets the ErrorResponder that writes the 500 body after a
// recovered panic (only when the response is not already committed). It defaults
// to WriteError - the JSON envelope; supply one to render the 500 on a different
// content type, for example an XML endpoint returning its own error document.
// The responder owns writing the status and headers. A nil responder is ignored,
// keeping the default.
func WithRecoverResponder(fn ErrorResponder) RecoverOption {
	return func(c *recoverConfig) {
		if fn != nil {
			c.responder = fn
		}
	}
}

// Recoverer recovers a downstream panic, logs it at Error with its stack and
// request id, fires any WithPanicHook, and answers 500 internal_error through
// its ErrorResponder (WriteError unless WithRecoverResponder). It re-panics
// http.ErrAbortHandler, as net/http requires, and writes nothing when the
// handler had already committed the response. Put it inside Logging
// (Chain(mux, Logging(), Recoverer())) so the access line records the 500;
// outside it, Logging's deferred line records 200.
func Recoverer(opts ...RecoverOption) Middleware {
	c := &recoverConfig{}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	if c.responder == nil {
		c.responder = WriteError
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The 500 must not be written onto a response the handler already
			// committed, so the recovery body needs to know whether the response
			// was written. If w already reports that (e.g. Logging's
			// StatusRecorder when Recoverer sits inside Logging), use it as-is;
			// otherwise wrap it in a StatusRecorder that both observes commitment
			// and stays transparent to streaming.
			committed, ok := w.(committedResponse)
			if !ok {
				sr := NewStatusRecorder(w)
				w, committed = sr, sr
			}
			defer c.recoverPanic(w, committed, r)
			next.ServeHTTP(w, r)
		})
	}
}

// committedResponse reports whether a response has already been committed
// (status or body written). Recoverer uses it to skip the 500 body when a
// panicking handler had already started the response.
type committedResponse interface {
	Wrote() bool
}

// recoverPanic is the deferred recovery body for the Recoverer middleware. It
// re-panics http.ErrAbortHandler untouched (the net/http silent-abort contract)
// and otherwise logs the panic with its stack and request id, fires any hook,
// and writes the 500 error via the configured responder unless the response was
// already committed.
func (c *recoverConfig) recoverPanic(w http.ResponseWriter, committed committedResponse, r *http.Request) {
	v := recover()
	if v == nil {
		return
	}
	if v == http.ErrAbortHandler {
		panic(v)
	}
	requestID := RequestIDFromContext(r.Context())
	orDefault(c.logger).LogAttrs(context.Background(), slog.LevelError, "httpserver: recovered from panic",
		append(slogx.PanicAttrs(v), slog.String("request_id", requestID))...)
	if c.hook != nil {
		c.fireHook(v, debug.Stack(), requestID)
	}
	// Only write the 500 when the response has not been committed. Writing onto
	// an already-started response corrupts the body and, under an outer Logging,
	// would mislog the status as the handler's first (e.g. 200) rather than 500.
	if !committed.Wrote() {
		c.writeRecoverResponse(w, r, committed, requestID)
	}
}

// fireHook runs the caller-supplied panic hook in isolation: a panic inside it
// is logged as a secondary failure (carrying the original request id) and
// swallowed, so it cannot abort recovery before the 500 is written.
//
// v and stack reach the hook unredacted, so a hook that logs them puts the
// panic value and the stack's argument words wherever it writes.
func (c *recoverConfig) fireHook(v any, stack []byte, requestID string) {
	defer func() {
		if hv := recover(); hv != nil {
			orDefault(c.logger).LogAttrs(context.Background(), slog.LevelError, "httpserver: panic hook failed",
				append(slogx.PanicAttrs(hv), slog.String("request_id", requestID))...)
		}
	}()
	c.hook(v, stack)
}

// writeRecoverResponse writes the 500 via the configured responder in isolation:
// a pre-commit responder panic falls back to the default JSON 500 (re-guarded by
// !Wrote() so it never double-writes), while a post-commit responder panic can
// only be logged.
func (c *recoverConfig) writeRecoverResponse(w http.ResponseWriter, r *http.Request, committed committedResponse, requestID string) {
	defer func() {
		if rv := recover(); rv != nil {
			orDefault(c.logger).LogAttrs(context.Background(), slog.LevelError, "httpserver: recover responder failed",
				append(slogx.PanicAttrs(rv), slog.String("request_id", requestID))...)
			if !committed.Wrote() {
				WriteError(w, r, http.StatusInternalServerError, "internal_error", internalErrorMsg)
			}
		}
	}()
	c.responder(w, r, http.StatusInternalServerError, "internal_error", internalErrorMsg)
}

// internalErrorMsg is the one message every internal_error answer carries.
const internalErrorMsg = "internal error"

// securityConfig holds resolved SecurityHeaders configuration. An empty field
// means the corresponding header is not sent.
type securityConfig struct {
	frameOptions      string
	referrerPolicy    string
	csp               string
	permissionsPolicy string
	coop              string
	coep              string
	corp              string
	cspReportOnly     string
}

// SecurityOption configures SecurityHeaders.
type SecurityOption func(*securityConfig)

// WithCSP sets the Content-Security-Policy header. The library never builds a
// policy for you: a CSP is application-specific (it must match the app's script
// and style sources, nonces, or hashes), so pass the exact policy string the
// app needs. Unset by default.
func WithCSP(policy string) SecurityOption {
	return func(c *securityConfig) { c.csp = policy }
}

// WithCSPReportOnly sets the Content-Security-Policy-Report-Only header, a
// policy a browser only reports on, in its console and where the policy says.
// Use it beside WithCSP to try a stricter policy before it blocks anything.
// Unset by default.
func WithCSPReportOnly(policy string) SecurityOption {
	return func(c *securityConfig) { c.cspReportOnly = policy }
}

// WithFrameOptions overrides the X-Frame-Options header (default "DENY"). Pass
// an empty string to omit the header, for example when a Content-Security-Policy
// frame-ancestors directive supersedes it.
func WithFrameOptions(v string) SecurityOption {
	return func(c *securityConfig) { c.frameOptions = v }
}

// WithReferrerPolicy overrides the Referrer-Policy header (default
// "strict-origin-when-cross-origin"). Pass an empty string to omit it.
func WithReferrerPolicy(v string) SecurityOption {
	return func(c *securityConfig) { c.referrerPolicy = v }
}

// WithPermissionsPolicy sets the Permissions-Policy header (browser feature
// gating, e.g. "geolocation=(), camera=()"). Unset by default.
func WithPermissionsPolicy(v string) SecurityOption {
	return func(c *securityConfig) { c.permissionsPolicy = v }
}

// WithCOOP sets the Cross-Origin-Opener-Policy header (e.g. "same-origin").
// Unset by default.
func WithCOOP(v string) SecurityOption {
	return func(c *securityConfig) { c.coop = v }
}

// WithCOEP sets the Cross-Origin-Embedder-Policy header (e.g. "require-corp").
// With WithCOOP("same-origin") it isolates the page, which a browser asks for
// before it hands out SharedArrayBuffer and precise timers. A page then loads
// only resources that allow it, such as those sent with WithCORP. Unset by
// default.
func WithCOEP(v string) SecurityOption {
	return func(c *securityConfig) { c.coep = v }
}

// WithCORP sets the Cross-Origin-Resource-Policy header (e.g. "same-origin"),
// which says whose pages may load the answer as an image, a script or the like.
// Unset by default.
func WithCORP(v string) SecurityOption {
	return func(c *securityConfig) { c.corp = v }
}

// The two relational rules an HSTS value carries, both of them preload
// submission criteria the browser preload list enforces (hstspreload.org):
// preload is meaningless without includeSubDomains, and a preload submission
// needs a max-age of at least one year. Both are policed, and for the same
// reason: a policy asking for preload while failing a submission criterion is
// a policy that will never be preloaded, which is silently not what the caller
// asked for. Without Preload set, MaxAge is unconstrained — a short max-age is
// a valid working policy, it just cannot be preloaded.
var (
	ErrHSTSPreloadWithoutSubdomains = errors.New("httpserver: HSTS preload requires IncludeSubdomains")
	ErrHSTSPreloadMaxAgeTooShort    = errors.New("httpserver: HSTS preload requires MaxAge of at least one year")
)

// hstsPreloadMinMaxAge is the preload list's minimum max-age (one year), the
// value hstspreload.org states as a submission requirement.
const hstsPreloadMinMaxAge = 365 * 24 * time.Hour

// HSTS is the Strict-Transport-Security policy a product-port gate sends, given
// as GateConfig.HSTS. Its zero value is not off: it renders "max-age=0", which
// tells a browser to forget a policy it holds. A negative MaxAge renders as zero,
// and MaxAge is truncated to whole seconds.
type HSTS struct {
	// MaxAge is how long a browser should keep enforcing HTTPS for the host.
	MaxAge time.Duration
	// IncludeSubdomains extends the policy to every subdomain
	// (includeSubDomains). Set it only when every subdomain is served over
	// HTTPS; a browser that has seen it will refuse a plain-HTTP subdomain for
	// the whole MaxAge window.
	IncludeSubdomains bool
	// Preload asks for inclusion in the browsers' built-in preload list, so the
	// very first request to the host is upgraded. It REQUIRES IncludeSubdomains
	// (see HSTS.Validate) and, for an actual submission, a MaxAge of at least a
	// year. Preloading is effectively permanent from an operations point of
	// view: removal takes months to reach users.
	Preload bool
}

// Validate reports ErrHSTSPreloadWithoutSubdomains for Preload without
// IncludeSubdomains, ErrHSTSPreloadMaxAgeTooShort for Preload with a MaxAge under
// one year (31536000 in a Duration is nanoseconds, so it lands here), and nil
// otherwise. The rendered header drops the preload directive of a policy
// Validate refuses; call it to refuse such a policy at startup instead.
func (h HSTS) Validate() error {
	if !h.Preload {
		return nil
	}
	if !h.IncludeSubdomains {
		return ErrHSTSPreloadWithoutSubdomains
	}
	if h.MaxAge < hstsPreloadMinMaxAge {
		return ErrHSTSPreloadMaxAgeTooShort
	}
	return nil
}

// header renders the Strict-Transport-Security value for h. It emits the
// preload directive only for a policy that Validate accepts, so the refusal has
// exactly one definition and takes effect here.
func (h HSTS) header() string {
	secs := max(int64(h.MaxAge.Seconds()), 0)
	v := "max-age=" + strconv.FormatInt(secs, 10)
	if h.IncludeSubdomains {
		v += "; includeSubDomains"
	}
	if h.Preload && h.Validate() == nil {
		v += "; preload"
	}
	return v
}

// SecurityHeaders returns middleware that sets a baseline of response security
// headers before calling next: X-Content-Type-Options: nosniff always, and by
// default X-Frame-Options: DENY and Referrer-Policy:
// strict-origin-when-cross-origin, which an option overrides or, given "",
// omits. Every other header is sent only when its option is given. It never
// sends Strict-Transport-Security, which the product-port gates own. A handler
// can still override or delete any of these headers on its response.
func SecurityHeaders(opts ...SecurityOption) Middleware {
	c := &securityConfig{
		frameOptions:   "DENY",
		referrerPolicy: "strict-origin-when-cross-origin",
	}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			setIfNonEmpty(h, "X-Frame-Options", c.frameOptions)
			setIfNonEmpty(h, "Referrer-Policy", c.referrerPolicy)
			setIfNonEmpty(h, "Content-Security-Policy", c.csp)
			setIfNonEmpty(h, "Permissions-Policy", c.permissionsPolicy)
			setIfNonEmpty(h, "Content-Security-Policy-Report-Only", c.cspReportOnly)
			setIfNonEmpty(h, "Cross-Origin-Opener-Policy", c.coop)
			setIfNonEmpty(h, "Cross-Origin-Embedder-Policy", c.coep)
			setIfNonEmpty(h, "Cross-Origin-Resource-Policy", c.corp)
			next.ServeHTTP(w, r)
		})
	}
}

// setIfNonEmpty sets header key to val only when val is non-empty, so a cleared
// option leaves the header unsent.
func setIfNonEmpty(h http.Header, key, val string) {
	if val != "" {
		h.Set(key, val)
	}
}

// Logging returns middleware that gives each request an id (an inbound
// HeaderRequestID that passes ValidRequestID, else NewRequestID), echoes it on
// the response and in the context, and logs one "http" line at Info after next
// returns: method, path, status, duration_ms and request_id, then client_ip
// (WithClientIP), a gate's refusal and AddLogAttrs' attributes. The path is cut
// to 512 bytes and the method to 24. A skipped request gets its id but no line
// and no metric. The line is written from a deferred call, so a panicking
// handler is still logged.
func Logging(opts ...LogOption) Middleware {
	return func(next http.Handler) http.Handler {
		return requestLogger(next, opts...)
	}
}

// NoStore returns middleware that sets Cache-Control: no-store on every
// response before next runs. The value is fixed and not locked: a handler that
// needs its own value sets Cache-Control and wins, so place it innermost in
// the Chain, on the subtree that needs it. Per-asset policy is
// WithStaticCacheControl's.
func NoStore() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			next.ServeHTTP(w, r)
		})
	}
}

// RouteDeadline gives h's request context a deadline d and runs h on the
// request's own goroutine. It writes no status of its own, so h must write the
// one its outcome calls for (net/http answers 200 if h writes nothing): the
// choice over RouteTimeout for a handler that changes state. A call that
// watches the context returns at the deadline; nothing else ends at d, so the
// client can wait past it, and h must check the context before committing. A
// non-positive d returns h unwrapped. docs/middleware.md has the full contract.
func RouteDeadline(h http.Handler, d time.Duration) http.Handler {
	if d <= 0 {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), d)
		defer cancel()
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

// jsonTimeoutWriter labels a 503 response that carries no Content-Type as JSON,
// so the timeout envelope written by http.TimeoutHandler is served as
// application/json (with nosniff) instead of being content-sniffed as
// text/plain. It only acts on a 503 with no Content-Type already set, so a
// downstream handler that finishes in time and sets its own headers is
// untouched.
type jsonTimeoutWriter struct {
	http.ResponseWriter
	requestID string
}

// WriteHeader applies the JSON content headers, and the request id the
// pre-rendered body carries, to an unlabeled 503 before forwarding the status.
func (w *jsonTimeoutWriter) WriteHeader(code int) {
	if code == http.StatusServiceUnavailable && w.Header().Get("Content-Type") == "" {
		JSONHeaders(w)
		if w.Header().Get(HeaderRequestID) == "" {
			w.Header().Set(HeaderRequestID, w.requestID)
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

// RouteTimeout answers 503 with a JSON ErrorResponse (code "timeout", msg or
// "request timed out") once h has
// run longer than d; a non-positive d returns h unwrapped. It does not stop h:
// h keeps running with its request context cancelled and can still commit
// after the 503, so never wrap a handler that changes state; use RouteDeadline
// for that one. It buffers the whole response, so it cannot wrap a
// streaming or hijacking handler, and it labels any 503 without a Content-Type
// as JSON. docs/middleware.md in the module has the full contract.
func RouteTimeout(h http.Handler, d time.Duration, msg string) http.Handler {
	if d <= 0 {
		// http.TimeoutHandler with a non-positive d would answer 503 at once.
		return h
	}
	if msg == "" {
		msg = "request timed out"
	}
	// http.TimeoutHandler takes its body at construction, so it is built per
	// request to carry that request's id; an id minted here reaches h too, so
	// h's own answers and the 503 name the same request.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := RequestIDFromContext(r.Context())
		if id == "" {
			id = rand.Text()
			r = r.WithContext(WithRequestID(r.Context(), id))
		}
		th := http.TimeoutHandler(h, d, errorBodyJSON(r, "timeout", msg))
		th.ServeHTTP(&jsonTimeoutWriter{ResponseWriter: w, requestID: id}, r)
	})
}
