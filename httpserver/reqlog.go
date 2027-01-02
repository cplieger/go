package httpserver

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/slogx"
)

// HeaderRequestID is the canonical request-id header. Logging reads it
// from the inbound request and echoes it on the response.
const HeaderRequestID = "X-Request-ID"

// requestIDMaxLen bounds an accepted inbound request id.
const requestIDMaxLen = 64

// requestIDLetters are what a request id is made of.
const requestIDLetters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-"

// ValidRequestID reports whether s is a well-formed request id: between 1 and
// 64 characters, each an ASCII letter, digit, underscore, or hyphen. Anything
// else (empty, too long, or containing another byte) is rejected, so a client
// cannot smuggle log-forging newlines or header-splitting content through the
// echoed id.
func ValidRequestID(s string) bool {
	return s != "" && len(s) <= requestIDMaxLen && strings.Trim(s, requestIDLetters) == ""
}

// RequestID is the request id that a client has sent, written anew from its letters, and
// false for what [ValidRequestID] refuses. Log and echo this one: a code scan such as
// GitHub's takes the text that was sent for a stranger's, whatever has checked it.
func RequestID(sent string) (id string, ok bool) {
	if !ValidRequestID(sent) {
		return "", false
	}
	out := make([]byte, 0, len(sent))
	for i := range len(sent) {
		if at := strings.IndexByte(requestIDLetters, sent[i]); at >= 0 {
			out = append(out, requestIDLetters[at])
		}
	}
	return string(out), true
}

// NewRequestID returns a fresh request id: 16 cryptographically random bytes,
// hex-encoded to 32 characters. crypto/rand.Read never returns an error (since
// Go 1.24 it crashes the program irrecoverably if the platform random source
// fails), so id generation cannot degrade.
func NewRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails; crashes irrecoverably on entropy failure
	return hex.EncodeToString(b[:])
}

// requestIDKey is the private context key under which the request id is stored.
type requestIDKey struct{}

// WithRequestID returns a copy of ctx carrying the request id.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestIDFromContext returns the request id stored in ctx by WithRequestID,
// or "" if none is present.
func RequestIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// logConfig holds resolved Logging configuration.
type logConfig struct {
	logger          *slog.Logger
	skipPaths       map[string]struct{}
	skipFunc        func(*http.Request) bool
	pathFunc        func(*http.Request) string
	pathValues      map[string]func(value string) bool
	hiddenUnder     []string
	recordRoute     func(RequestMetric)
	logLevel        func(r *http.Request, status int) slog.Level
	clientIPFunc    func(*http.Request) string
	clientIPTrusted []netip.Prefix
	maxLoggedPath   int
	logClientIP     bool
	skipUpgrades    bool
}

// LogOption configures Logging.
type LogOption func(*logConfig)

// WithLogger sets the slog.Logger used for access-log lines. Nil, the
// default, means slog.Default() as it is when each line is logged.
func WithLogger(l *slog.Logger) LogOption {
	return func(c *logConfig) { c.logger = l }
}

// WithSkipPaths marks exact request paths (compared against r.URL.Path) that
// should pass through WITHOUT an access-log line AND without a metric hook. Use
// it for long-lived streams (SSE, WebSocket) whose single open-forever request
// would otherwise emit one misleading high-latency line and a synthetic status
// at close. The request id is still minted, echoed, and threaded into the
// context for skipped paths. Because the match is exact, streaming routes with
// path parameters (e.g. "/ws/{id}") need WithSkipFunc instead.
func WithSkipPaths(paths ...string) LogOption {
	return func(c *logConfig) {
		if c.skipPaths == nil {
			c.skipPaths = make(map[string]struct{}, len(paths))
		}
		for _, p := range paths {
			c.skipPaths[p] = struct{}{}
		}
	}
}

// WithSkipFunc registers a predicate; when it returns true for a request, that
// request is passed through WITHOUT an access-log line or metric (like a
// WithSkipPaths match), while the request id is still minted, echoed, and
// threaded. Use it for streaming routes with path parameters (e.g. "/ws/{id}")
// that an exact WithSkipPaths match cannot cover.
func WithSkipFunc(fn func(*http.Request) bool) LogOption {
	return func(c *logConfig) { c.skipFunc = fn }
}

// WithSkipUpgrades selects whether the access record is suppressed for a
// request whose response switched protocols, and for nothing else: a recorded
// 101, or a hijack taken before any status was recorded. The decision is read
// from the response, so the 400, 403, 405 or 426 a WebSocket route answers keeps
// its record. WithSkipPaths and WithSkipFunc run first and are not undone by it.
// Suppression drops the line and the metric; Recoverer still logs a panic after
// the switch. The default is false, and the last call wins.
func WithSkipUpgrades(skip bool) LogOption {
	return func(c *logConfig) { c.skipUpgrades = skip }
}

// redactedPathFallback is the fail-closed placeholder recorded as the path
// when a WithPathFunc transform fails (panics or returns ""). The raw
// r.URL.Path is deliberately never the fallback: the transform exists because
// the raw path may embed a secret, so a broken transform must not silently
// reopen the leak it was installed to close.
const redactedPathFallback = "(path-redaction-failed)"

// WithPathFunc sets the path the access line records: fn runs once per logged
// request after routing (r.Pattern is set) and its return replaces r.URL.Path,
// cut to the WithMaxLoggedPath bound. It does not change WithRecordRouteMetric's
// label. Skip predicates still test the raw path, and a skipped request never
// calls fn. A panicking fn or an empty return records the
// "(path-redaction-failed)" placeholder, never the raw path. A nil fn is ignored.
func WithPathFunc(fn func(*http.Request) string) LogOption {
	return func(c *logConfig) {
		if fn != nil {
			c.pathFunc, c.hiddenUnder = fn, nil
		}
	}
}

// WithTemplatePathsUnder declares URL prefixes whose concrete paths carry a
// CREDENTIAL, so the access log records the route template from r.Pattern
// instead ("/api/sessions/{id}", ServeMux's method prefix stripped). A path under
// a declared prefix that matched no route logs as the prefix plus "(unmatched)",
// never the raw path; a path outside every prefix logs as without this option.
// WithPathValue has no say under a prefix. Pass the prefix
// the route-owning package exports (e.g. the terminal engine's
// SessionsSubtreePath). An empty prefix is ignored. This option and WithPathFunc
// replace each other: there is one recorded path, so the last applied wins.
func WithTemplatePathsUnder(prefixes ...string) LogOption {
	kept := make([]string, 0, len(prefixes))
	for _, p := range prefixes {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return func(c *logConfig) {
		if len(kept) > 0 {
			c.pathFunc, c.hiddenUnder = nil, kept
		}
	}
}

// unmatchedTemplateMarker is appended to a declared prefix when a request under
// it matched no route. It is NOT redactedPathFallback: that placeholder means
// "the path policy itself failed", and conflating a routine 404 with a broken
// policy would hide the latter. This one says "routed nowhere, and the path is
// withheld because it is under a credential-bearing prefix".
const unmatchedTemplateMarker = "(unmatched)"

// templatePath is the WithTemplatePathsUnder policy, "" for a path outside every prefix.
func templatePath(r *http.Request, prefixes []string) string {
	p := r.URL.Path
	under := ""
	for _, prefix := range prefixes {
		// Longest matching prefix wins, so nested declarations behave the way a
		// reader expects rather than depending on argument order.
		if strings.HasPrefix(p, prefix) && len(prefix) > len(under) {
			under = prefix
		}
	}
	if under == "" {
		return ""
	}
	// ServeMux's pattern is "[METHOD ][HOST]/path"; take everything from the
	// first "/" so the recorded value is a bare path template. A pattern with no
	// "/" at all cannot be a path and is treated as no match.
	pattern := routeOf(r)
	if i := strings.Index(pattern, "/"); i >= 0 {
		return pattern[i:]
	}
	return under + unmatchedTemplateMarker
}

// defaultMaxLoggedPath caps the recorded path when WithMaxLoggedPath does not.
// The path is attacker-chosen and net/http lets the request line reach about
// 1 MiB, so an unbounded line could flood the log store. 512 bytes is over ten
// times the longest route any consumer serves, so no real path is cut. It bounds
// the log only, never what is served.
const defaultMaxLoggedPath = 512

// truncatedPathMarker is appended to a recorded path the cap cut. Visible on
// purpose: a silently shortened path reads as a genuine request for a route
// that does not exist, sending an operator to hunt for a missing handler
// instead of a client sending a megabyte URL. It shares the shape of this
// package's other markers ("(unmatched)", "(path-redaction-failed)"). Unlike
// the method's marker it is not unforgeable — a client may send this text as a
// path — but only a cut value ends in it, and the length tells them apart.
const truncatedPathMarker = "...(truncated)"

// WithMaxLoggedPath sets the byte cap on the recorded path, replacing the
// 512-byte default. An over-cap value keeps at most n bytes, cut on a rune
// boundary, then the 14-byte truncation marker; the cap applies to every path
// policy's output, placeholders included. A non-positive n is ignored, so the
// bound cannot be switched off.
func WithMaxLoggedPath(n int) LogOption {
	return func(c *logConfig) {
		if n > 0 {
			c.maxLoggedPath = n
		}
	}
}

// boundLoggedPath applies the recorded-path cap, cutting on a UTF-8 rune
// boundary rather than at the byte. A split rune is not merely ugly: every
// encoder between here and the log store rewrites the orphaned bytes as U+FFFD,
// so the tail of the value is corrupt for the reader, and on a path of
// multi-byte characters two distinct paths can land on the same rendered text.
// Backing off to the last rune start costs at most three bytes of the kept
// prefix.
func boundLoggedPath(p string, maxLen int) string {
	if len(p) <= maxLen {
		return p
	}
	cut := maxLen
	for cut > 0 && !utf8.RuneStart(p[cut]) {
		cut--
	}
	return p[:cut] + truncatedPathMarker
}

// maxLoggedMethod bounds the recorded method: net/http checks a method's
// characters but not its length, and http.ServeMux hands any method to a
// method-agnostic pattern. The longest registered method, UPDATEREDIRECTREF
// (RFC 4437 §7), is 17 bytes; the rest is headroom for vendor methods.
const maxLoggedMethod = 24

// overlongMethodMarker replaces a method too long to be one. A fixed
// placeholder rather than a truncated token, because a truncated method LIES:
// "UPDATEREDIRECTR" reads as a method somebody tried, and an operator grepping
// the upstream for it finds nothing. The placeholder is also unforgeable —
// parentheses are delimiters, not token characters (RFC 9110 §5.6.2), and a
// request line spelling this value is answered 400 without reaching a handler
// (measured) — which a truncated prefix of a real method never is.
const overlongMethodMarker = "(overlong)"

// boundLoggedMethod applies the method cap. It runs at every place this package
// records a method VERBATIM — the access line and the hook-failure
// diagnostics. It is a LENGTH bound, so it is not the metric-label bound:
// routeMetricLabels maps the method onto a closed ten-value set instead.
// Routing, the status, and any Allow header are untouched: this changes what
// is RECORDED, never what is served.
func boundLoggedMethod(m string) string {
	if len(m) <= maxLoggedMethod {
		return m
	}
	return overlongMethodMarker
}

// RequestMetric is one completed request as a metric hook observes it: the
// labels, the latency and any recorded refusal. Its fields are named because
// Method and Path are adjacent strings a positional hook could swap unnoticed.
type RequestMetric struct {
	// Method is one of the nine standard methods, or "other" for any other.
	Method string
	// Path is the matched route template, or the fixed "unmatched" marker
	// when nothing matched.
	Path string
	// Refusal is the code a gate or CanonicalPaths refused the request with,
	// and empty otherwise: auth_https_required, host_not_allowed,
	// cross_origin_refused, forwarded_proto_required or non_canonical_path,
	// whatever the status, since a protocol surface's refusal is answered 200.
	Refusal errcode.Code
	// Status is the response status actually written.
	Status int
	// Latency is how long the handler took.
	Latency time.Duration
}

// WithRecordRouteMetric registers fn, called once per logged request with a
// RequestMetric this package derives, so its labels are bounded by the route
// table: Method is one of the nine standard methods or "other", and Path is the
// matched pattern without its method, or "unmatched". It fires from the deferred
// access line (a panicking handler is still recorded), not on a skipped path,
// and a panicking fn skips that metric. A nil fn is ignored. Middleware between
// Logging and the mux that replaces the request leaves r.Pattern empty here, so
// every request then reads as "unmatched".
func WithRecordRouteMetric(fn func(RequestMetric)) LogOption {
	return func(c *logConfig) {
		if fn == nil {
			return
		}
		c.recordRoute = fn
	}
}

// metricLabelUnmatched is the PATH label recorded for a request that matched no
// route. Every unrouted request collapses onto this one value deliberately: it
// has no route to name and its real path is caller-chosen, so a single series
// absorbs every scanner probe instead of minting one per probe. The METHOD label
// is not collapsed with it — routeMetricMethod bounds the method with no help
// from the route table, so there is nothing left for the collapse to protect.
const metricLabelUnmatched = "unmatched"

// metricLabelOther is the single bucket every non-standard method collapses
// into. A fixed bucket rather than the token itself because r.Method is
// caller-chosen text: http.ServeMux hands ANY method to a method-agnostic
// pattern — that is how such a pattern answers 405 — and measured over a real
// socket, a request line naming "M!#$%&'*+-.^_`|~" reaches a handler, as does
// one naming 300 bytes of "M". Recording that verbatim would let one
// unauthenticated caller mint series without bound. The metric says only that
// a non-standard method arrived; the access line still carries which.
const metricLabelOther = "other"

// routeMetricMethod maps a method onto ten labels: itself when it is one of
// RFC 9110 §9.3's eight methods or PATCH (RFC 5789), otherwise metricLabelOther.
// Methods are case-sensitive (RFC 9110 §9.1), so "get" buckets as other rather
// than minting a second spelling of GET.
func routeMetricMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodDelete, http.MethodConnect, http.MethodOptions,
		http.MethodTrace, http.MethodPatch:
		return m
	}
	return metricLabelOther
}

// routeMetricPath returns the path label: the template of the pattern
// http.ServeMux matched, with the method prefix ServeMux includes stripped
// (the method is its own label), or metricLabelUnmatched when nothing matched.
func routeMetricPath(r *http.Request) string {
	pattern := routeOf(r)
	if pattern == "" {
		return metricLabelUnmatched
	}
	if _, template, ok := strings.Cut(pattern, " "); ok {
		return template
	}
	return pattern
}

// routeMetricLabels derives the bounded (method, path) label pair
// WithRecordRouteMetric documents.
func routeMetricLabels(r *http.Request) (method, path string) {
	return routeMetricMethod(r.Method), routeMetricPath(r)
}

// WithLogLevel sets the access line's level: fn gets the request and the
// final status, and the line is emitted at the level it returns (Info
// without this option). WithProbeLogLevel is the preset for probe paths; a
// split by status (2xx and 3xx at Debug, 4xx at Warn, 5xx at Error) suits
// routes a person requests, where each 4xx or 5xx is one event. A skipped
// request never calls fn, a panicking fn is logged and the line falls back
// to Info, and a nil fn is ignored.
func WithLogLevel(fn func(r *http.Request, status int) slog.Level) LogOption {
	return func(c *logConfig) {
		if fn != nil {
			c.logLevel = fn
		}
	}
}

// WithProbeLogLevel is the access-log level policy for machine-probe endpoints
// (health checks, readiness probes, metrics scrapes). A request whose
// r.URL.Path exactly matches one of paths logs at Debug whatever its status,
// since a probe repeats one standing state; every other request stays at Info.
// It is a WithLogLevel policy, so the last of the two applied wins. A skipped
// path never consults it, a panicking policy falls back to Info, and with no
// paths every request logs at Info.
func WithProbeLogLevel(paths ...string) LogOption {
	probe := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		probe[p] = struct{}{}
	}
	return WithLogLevel(func(r *http.Request, _ int) slog.Level {
		if _, ok := probe[r.URL.Path]; !ok {
			return slog.LevelInfo
		}
		return slog.LevelDebug
	})
}

// WithClientIP adds a "client_ip" attribute set to ClientIP(r, trusted...),
// for a set that never changes; WithClientIPFunc reads a TrustedProxies. The
// attribute is omitted unless this option is supplied. It is resolved once per request inside the deferred
// access log, so skipped paths pay nothing.
func WithClientIP(trusted ...netip.Prefix) LogOption {
	return func(c *logConfig) {
		c.logClientIP = true
		c.clientIPTrusted = slices.Clone(trusted)
		c.clientIPFunc = nil
	}
}

// WithClientIPFunc is like WithClientIP but resolves "client_ip" with fn, for a
// trusted set that is reloaded at runtime or a resolution that is app-specific.
// fn runs once per logged request, never on a skipped path, and its result is
// logged verbatim. WithClientIP and WithClientIPFunc replace each other, the last
// applied winning. A nil fn is ignored and clears nothing.
func WithClientIPFunc(fn func(*http.Request) string) LogOption {
	return func(c *logConfig) {
		if fn == nil {
			return
		}
		c.logClientIP = true
		c.clientIPFunc = fn
		c.clientIPTrusted = nil
	}
}

// resolveClientIP returns the value logged as "client_ip": the caller's resolver
// when WithClientIPFunc was supplied, otherwise the spoof-proof ClientIP over the
// fixed trusted-proxy set.
func (c *logConfig) resolveClientIP(r *http.Request) string {
	if c.clientIPFunc != nil {
		return c.clientIPFunc(r)
	}
	return ClientIP(r, c.clientIPTrusted...)
}

// emitAccessLog writes the single access-log line and fires the metric hook.
// Logging defers it, so a panicking handler is still logged with its recorded
// status. It runs outside Recoverer, so every caller-supplied callback goes
// through its own recover guard: a panic here would escape to net/http and reset
// the connection of a request that completed.
func (c *logConfig) emitAccessLog(rec *StatusRecorder, r *http.Request, asked askedPath, id string, start time.Time, added *logAttrs) {
	// The suppression test comes first, so a suppressed record costs no
	// path transform, no client-ip resolution, no level policy, and no metric
	// hook. The fact it reads was latched when the handler wrote 101 (or
	// hijacked), not now: this defer only runs when the handler returns, which
	// for a live WebSocket is when the socket closes.
	if c.skipUpgrades && rec.switchedProtocol() {
		return
	}
	d := time.Since(start)
	status := rec.Status()
	path := c.safeLoggedPath(r, asked, id)
	// Bounded here rather than inside each policy, so the raw default, a
	// template, a caller's transform, and the fail-closed placeholders all pass
	// through the same cap — and a policy added later cannot forget it.
	// So is a line break: slog's own handlers quote it, and an app's handler need not.
	path = boundLoggedPath(strings.ReplaceAll(strings.ReplaceAll(path, "\n", `\n`), "\r", `\r`), c.maxLoggedPath)
	args := []any{
		"method", boundLoggedMethod(r.Method),
		"path", path,
		"status", status,
		"duration_ms", d.Milliseconds(),
		"request_id", id,
	}
	if c.logClientIP {
		if ip, ok := c.safeClientIP(r, id, path); ok {
			args = append(args, "client_ip", ip)
		}
	}
	refusal := added.refused()
	if refusal != "" {
		args = append(args, "refusal", string(refusal))
	}
	args = append(args, added.take()...)
	lvl := slog.LevelInfo
	if c.logLevel != nil {
		lvl = c.safeLogLevel(r, status, id, path)
	}
	orDefault(c.logger).Log(context.Background(), lvl, "httpserver.request.answered", args...)
	if c.recordRoute != nil {
		c.safeRecordMetric(r, path, status, d, id, refusal)
	}
}

// safeLoggedPath runs the path policy under a recover guard. A panic of the app's function
// or an empty return records redactedPathFallback, never the raw path the
// transform exists to redact, and the panic's diagnostic carries its type, a
// stack without argument words and the request id, never the panic value, which
// can hold that path.
func (c *logConfig) safeLoggedPath(r *http.Request, asked askedPath, id string) (path string) {
	defer func() {
		if v := recover(); v != nil {
			orDefault(c.logger).LogAttrs(context.Background(), slog.LevelError, "httpserver.path_transform.panicked",
				append(slogx.PanicAttrs(v), slog.String("request_id", id))...)
			path = redactedPathFallback
		}
	}()
	return c.resolvePathValue(r, asked)
}

// resolvePathValue runs the app's transform, whose empty return is the fail-closed
// placeholder, or else the policy of this package.
func (c *logConfig) resolvePathValue(r *http.Request, asked askedPath) string {
	if c.pathFunc != nil {
		return cmp.Or(c.pathFunc(r), redactedPathFallback)
	}
	return cmp.Or(templatePath(r, c.hiddenUnder), c.routePath(r, asked))
}

// safeClientIP resolves the "client_ip" value in isolation. A panic in the
// caller-supplied WithClientIPFunc resolver (or in ClientIP) is logged as a hook
// failure and reported as ok=false, so emitAccessLog omits ONLY the client_ip
// attribute and the access line still emits, rather than letting the panic
// escape the outer Logging defer and close the connection.
func (c *logConfig) safeClientIP(r *http.Request, id, path string) (ip string, ok bool) {
	defer func() {
		if v := recover(); v != nil {
			orDefault(c.logger).LogAttrs(context.Background(), slog.LevelError, "httpserver.client_ip.panicked",
				append(slogx.PanicAttrs(v),
					slog.String("request_id", id),
					slog.String("method", boundLoggedMethod(r.Method)),
					slog.String("path", path),
				)...)
			ip, ok = "", false
		}
	}()
	return c.resolveClientIP(r), true
}

// safeLogLevel resolves the access-line level via the caller-supplied
// WithLogLevel policy in isolation. A panic in the policy is logged as a hook
// failure and the line falls back to Info — the access line itself must
// always emit, so a buggy level policy degrades to the default level rather
// than escaping the outer Logging defer (which runs outside Recoverer) and
// closing the connection.
func (c *logConfig) safeLogLevel(r *http.Request, status int, id, path string) (lvl slog.Level) {
	defer func() {
		if v := recover(); v != nil {
			orDefault(c.logger).LogAttrs(context.Background(), slog.LevelError, "httpserver.log_level.panicked",
				append(slogx.PanicAttrs(v),
					slog.String("request_id", id),
					slog.String("method", boundLoggedMethod(r.Method)),
					slog.String("path", path),
					slog.Int("status", status),
				)...)
			lvl = slog.LevelInfo
		}
	}()
	return c.logLevel(r, status)
}

// safeRecordMetric fires the caller-supplied WithRecordRouteMetric hook in
// isolation. A panic in the hook is logged as a hook failure and
// swallowed — the metric for this request is skipped — so it cannot escape the
// outer Logging defer (which runs outside Recoverer) and turn a completed
// request into a net/http connection-closing panic.
func (c *logConfig) safeRecordMetric(r *http.Request, path string, status int, d time.Duration, id string, refusal errcode.Code) {
	defer func() {
		if v := recover(); v != nil {
			orDefault(c.logger).LogAttrs(context.Background(), slog.LevelError, "httpserver.metric_hook.panicked",
				append(slogx.PanicAttrs(v),
					slog.String("request_id", id),
					slog.String("method", boundLoggedMethod(r.Method)),
					slog.String("path", path),
					slog.Int("status", status),
					slog.Int64("duration_ms", d.Milliseconds()),
				)...)
		}
	}()
	// The labels are derived HERE rather than by the app, which is the point
	// of the option: the bound is a property of the wiring.
	method, route := routeMetricLabels(r)
	c.recordRoute(RequestMetric{Method: method, Path: route, Status: status, Latency: d, Refusal: refusal})
}

// orDefault is l, or slog.Default() as it is now when l is nil: resolving it
// at construction would miss a default the app installs after wiring.
func orDefault(l *slog.Logger) *slog.Logger {
	if l != nil {
		return l
	}
	return slog.Default()
}

// requestLogger is Logging's handler; Logging documents its behavior.
func requestLogger(next http.Handler, opts ...LogOption) http.Handler {
	c := &logConfig{}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	if c.maxLoggedPath <= 0 {
		c.maxLoggedPath = defaultMaxLoggedPath
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		id, ok := RequestID(r.Header.Get(HeaderRequestID))
		if !ok {
			id = NewRequestID()
		}
		w.Header().Set(HeaderRequestID, id)
		r = r.WithContext(WithRequestID(r.Context(), id))

		path := r.URL.Path

		_, skipPath := c.skipPaths[path]
		if skipPath || (c.skipFunc != nil && c.skipFunc(r)) {
			next.ServeHTTP(w, r)
			return
		}

		added := &logAttrs{}
		r = r.WithContext(context.WithValue(r.Context(), logAttrsKey{}, added))
		rec := NewStatusRecorder(w)
		defer c.emitAccessLog(rec, r, askedPath{plain: path, escaped: r.URL.EscapedPath()}, id, start, added)
		next.ServeHTTP(rec, r)
	})
}
