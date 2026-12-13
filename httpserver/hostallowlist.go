package httpserver

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/cplieger/go/errcode"
)

// CanonicalHost parses a Host header value or an allowlist entry into the key
// exact matching compares: lowercase, with no port, brackets or trailing dot,
// and an IP literal in net.IP's spelling. It is idempotent, and returns "" for
// anything that is not a well-formed RFC 3986 authority, never repairing one,
// since a repair maps distinct wire values onto an allowed key. The fold is
// ASCII-only: strings.ToLower maps U+212A and U+0130 to "k" and "i". ssrf's
// numeric-IPv4 check refuses dotted hex, which this accepts as a name; the two
// answer different questions and stay separate.
func CanonicalHost(hostport string) string {
	if ip := net.ParseIP(hostport); ip != nil {
		return ip.String() // bare IPv4/IPv6 literal
	}
	if strings.HasPrefix(hostport, "[") {
		return canonicalBracketed(hostport)
	}
	host := hostport
	if i := strings.IndexByte(host, ':'); i >= 0 {
		if !validPort(host[i+1:]) {
			return "" // never repaired by truncating at the colon
		}
		host = host[:i]
	}
	host = strings.TrimSuffix(lowerASCIIString(host), ".") // at most one FQDN dot
	if ip := net.ParseIP(host); ip != nil {
		return ip.String() // IPv4 that carried a port or a trailing dot
	}
	if !validHostname(host) {
		return ""
	}
	return host
}

// canonicalBracketed parses a "[IPv6]" or "[IPv6]:port" authority. Brackets
// are IPv6-only syntax in RFC 3986, so a bracketed hostname or IPv4 literal is
// rejected, as is anything after "]" that is not exactly one valid ":port".
func canonicalBracketed(s string) string {
	inner, ok := bracketedHost(s)
	if !ok {
		return ""
	}
	ip := net.ParseIP(inner)
	if ip == nil || !strings.Contains(inner, ":") {
		return ""
	}
	return ip.String()
}

// bracketedHost returns what sits between the brackets of a "[...]" or
// "[...]:port" authority, false when "]" is missing or anything after it is
// not exactly one valid ":port".
func bracketedHost(s string) (string, bool) {
	end := strings.IndexByte(s, ']')
	if !strings.HasPrefix(s, "[") || end < 0 {
		return "", false
	}
	if rest := s[end+1:]; rest != "" {
		port, ok := strings.CutPrefix(rest, ":")
		if !ok || !validPort(port) {
			return "", false
		}
	}
	return s[1:end], true
}

// ipLiteralHost reports whether hostport, canonicalized as canon, is an IP
// address: canon parses as one, or hostport is a bracketed IPv6 address with a
// zone, which CanonicalHost refuses so that no allowlist entry holds one.
func ipLiteralHost(hostport, canon string) bool {
	if _, err := netip.ParseAddr(canon); err == nil {
		return true
	}
	inner, ok := bracketedHost(hostport)
	if !ok {
		return false
	}
	a, err := netip.ParseAddr(inner)
	return err == nil && a.Is6()
}

// validPort reports whether a port string is all digits and at most 65535.
func validPort(port string) bool {
	if port == "" || len(port) > 5 {
		return false
	}
	n := 0
	for i := range len(port) {
		c := port[i]
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + int(c-'0')
	}
	return n <= 65535
}

// validHostname reports whether a lowercased, port- and dot-stripped candidate
// is an acceptable DNS name: non-empty ASCII labels of letters, digits,
// hyphens, and underscores, each at most 63 bytes. An all-numeric dotted
// candidate is rejected — it reaches here only because net.ParseIP refused it,
// and an IPv4-looking string that Go will not parse (leading zeros, five
// octets) is a configuration error, not a hostname.
func validHostname(host string) bool {
	nonNumeric := false
	for label := range strings.SplitSeq(host, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for i := range len(label) {
			switch c := label[i]; {
			case c >= '0' && c <= '9':
			case c >= 'a' && c <= 'z', c == '-', c == '_':
				nonNumeric = true
			default:
				return false
			}
		}
	}
	return nonNumeric
}

// HostAllowlistOption configures a HostPolicy built by ParseHostSetting.
type HostAllowlistOption func(*hostPolicyConfig)

// hostPolicyConfig holds resolved HostPolicy configuration.
type hostPolicyConfig struct {
	logger         *slog.Logger
	responder      ErrorResponder
	source         *hostSource
	loopbackExempt bool
	ipLiteralHosts bool
	localhost      bool
}

// maxLoggedHost bounds the Host a refusal line records. r.Host is
// caller-chosen and has no length bound, and on HTTP/2 or an absolute-form
// request line it skips net/http's Host byte check, so the slog handler quotes
// it.
const maxLoggedHost = 128

// The refusal is the same on every listener of every app, so a probe or an
// alert rule reads one answer.
const (
	hostRefusalCode errcode.Code = "host_not_allowed"
	hostRefusalMsg  string       = "host not allowed"
)

// WithLoopbackExempt selects whether a request from this host's own network
// stack bypasses the allowlist: a socket peer and Host that are both loopback,
// or a peer at the connection's own local address with that address as Host
// (the probe of a service bound to one non-loopback address). It keeps a
// container healthcheck or in-container client working under an allowlist of
// browser hostnames; neither a rebinding request (the attacker's name in Host)
// nor a remote peer can pass. False, the default, is the same as leaving it
// out, and options are last-wins.
func WithLoopbackExempt(exempt bool) HostAllowlistOption {
	return func(c *hostPolicyConfig) { c.loopbackExempt = exempt }
}

// WithIPLiteralHosts selects whether a Host that is an IP address passes
// beside the allowlist: IPv4 or IPv6, bracketed IPv6 optionally with a zone as
// netip.ParseAddr reads one, and a port wherever CanonicalHost takes one. A
// deployment reached by address keeps working with no entry per address. It
// is safe because DNS rebinding needs the attacker's name in Host, and an
// address literal names no one's domain; a name stays under the exact-match
// list. False, the default, is the same as leaving it out, and options are
// last-wins.
func WithIPLiteralHosts(admit bool) HostAllowlistOption {
	return func(c *hostPolicyConfig) { c.ipLiteralHosts = admit }
}

// WithHostResponder sets the ErrorResponder that writes Middleware's refusal,
// in place of WriteError's envelope with the setting's remediation: it
// receives 403, host_not_allowed and "host not allowed", so an application's
// catalog writes the body, its sentence taken from HostRefusalSpecs. A nil fn
// keeps the default.
func WithHostResponder(fn ErrorResponder) HostAllowlistOption {
	return func(c *hostPolicyConfig) {
		if fn != nil {
			c.responder = fn
		}
	}
}

// hostSource is the second place a policy admits hosts from.
type hostSource struct {
	place   string
	entries []string
}

// WithHostSource admits entries from a second place the operator sets beside
// the setting, named by place ("the public URL in Settings"). Use it only when
// the app admits hosts from such a place: the refusal then reads "Add this
// request's host name to <setting> or <place>, or use a host name they list.",
// and ParseHostSetting refuses a bad entry there by place and position.
// HostRefusalSpecs reads only place. Options are last-wins.
func WithHostSource(place string, entries []string) HostAllowlistOption {
	return func(c *hostPolicyConfig) { c.source = &hostSource{place: place, entries: entries} }
}

// WithHostAllowlistLogger sets the slog.Logger that Middleware and LogRefusal
// report each refusal to. Nil, the default, means slog.Default() as it is when
// the refusal is logged. Pass a logger with a discarding handler to silence it.
func WithHostAllowlistLogger(l *slog.Logger) HostAllowlistOption {
	return func(c *hostPolicyConfig) { c.logger = l }
}

// wireAuthority is CanonicalHost for a request's Host, which RFC 3986
// section 3.2.2 and RFC 9110 hold to the authority grammar: a bare IPv6
// address, which an operator may type in a list entry, is malformed on the
// wire and gives "".
func wireAuthority(hostport string) string {
	if ip := net.ParseIP(hostport); ip != nil && strings.Contains(hostport, ":") {
		return ""
	}
	return CanonicalHost(hostport)
}

// localhostName is the name every host on its own loopback answers to.
const localhostName = "localhost"

// HostPolicy is an immutable, canonicalized exact-match Host allowlist. Build
// one with ParseHostSetting and apply it with Middleware; the same policy
// answers the per-request decision through Allows. Every policy
// ParseHostSetting returns is active; a nil pointer is inactive (permissive).
type HostPolicy struct {
	allowed        map[string]struct{}
	logger         *slog.Logger
	responder      ErrorResponder
	remediation    string // "" keeps CodeSpecs' sentence
	loopbackExempt bool
	ipLiteralHosts bool
	localhost      bool
	active         bool
}

// ParseHostSetting parses the host allowlist an operator wrote in setting
// ("ALLOWED_HOSTS"), each entry edge-trimmed as ListenAddr trims an address
// and canonicalized by CanonicalHost, into a HostPolicy whose refusal names
// setting: "Add this request's host name to <setting>, or use a host name it
// lists." A blank entry is skipped but keeps its position. An entry no Host
// can match fails it, with fixed text naming setting and the entry's 1-based
// position, never its value; so does a blank setting. The policy is active
// whatever the entries: an empty list admits only what the options admit.
func ParseHostSetting(setting string, entries []string, opts ...HostAllowlistOption) (*HostPolicy, error) {
	return parseHostSetting(setting, setting, entries, opts...)
}

// parseHostSetting is ParseHostSetting with label naming the list in errors,
// for ListenOps, whose blank HostsSetting is a field name and words no refusal.
func parseHostSetting(setting, label string, entries []string, opts ...HostAllowlistOption) (*HostPolicy, error) {
	c := hostOptions(opts)
	if blankName(label) || c.source != nil && blankName(c.source.place) {
		return nil, errors.New("httpserver: ParseHostSetting needs the setting's name, and WithHostSource the place's name, for its refusal")
	}
	p := newHostPolicy(c)
	p.remediation = hostRemediation(setting, c)
	err := hostEntriesError(label, p.admit(entries))
	if c.source != nil {
		err = errors.Join(err, hostEntriesError(c.source.place, p.admit(c.source.entries)))
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

// SplitHostSetting splits an environment variable's comma-separated host list
// into ParseHostSetting's entries, each edge-trimmed as ListenAddr trims an
// address. Every comma ends an entry, blank ones included, so a position
// ParseHostSetting names counts the operator's own commas. A caller holding a
// list passes its entries to ParseHostSetting directly.
func SplitHostSetting(value string) []string {
	entries := strings.Split(value, ",")
	for i, e := range entries {
		entries[i] = strings.TrimFunc(e, edgeRune)
	}
	return entries
}

// HostRefusalSpecs returns host_not_allowed's errcode.Spec, in CodeSpecs'
// shape, with the remediation a policy ParseHostSetting builds over setting
// and opts answers, for an application catalog that writes the refusal
// (WithHostResponder, OpsConfig.Errors). A blank setting keeps CodeSpecs'
// sentence.
func HostRefusalSpecs(setting string, opts ...HostAllowlistOption) map[errcode.Code]errcode.Spec {
	spec := codeSpecs[hostRefusalCode]
	spec.Remediation = cmp.Or(hostRemediation(setting, hostOptions(opts)), spec.Remediation)
	return map[errcode.Code]errcode.Spec{hostRefusalCode: spec}
}

// hostRemediation is the refusal's sentence for setting and c's source, ""
// for a blank setting.
func hostRemediation(setting string, c *hostPolicyConfig) string {
	switch {
	case blankName(setting):
		return ""
	case c.source == nil || blankName(c.source.place):
		return "Add this request's host name to " + setting + ", or use a host name it lists."
	}
	return "Add this request's host name to " + setting + " or " + c.source.place + ", or use a host name they list."
}

// blankName reports a setting or place name a refusal cannot be worded from.
func blankName(name string) bool { return strings.TrimFunc(name, edgeRune) == "" }

// hostEntriesError is the start-up error for the entries of the list label
// names that no Host can match, nil when there are none.
func hostEntriesError(label string, invalidIndexes []int) error {
	if len(invalidIndexes) == 0 {
		return nil
	}
	return fmt.Errorf("httpserver: %s: no Host can match %s %s: give a bare host name or IP address, with no scheme, path or CIDR prefix", label, entryNoun(invalidIndexes), entryPositions(invalidIndexes))
}

// hostOptions resolves opts, skipping a nil one.
func hostOptions(opts []HostAllowlistOption) *hostPolicyConfig {
	c := &hostPolicyConfig{}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	return c
}

// newHostPolicy is the active policy c configures, listing no host yet.
func newHostPolicy(c *hostPolicyConfig) *HostPolicy {
	return &HostPolicy{
		allowed:        make(map[string]struct{}),
		logger:         c.logger,
		responder:      c.responder,
		loopbackExempt: c.loopbackExempt,
		ipLiteralHosts: c.ipLiteralHosts,
		localhost:      c.localhost,
		active:         true,
	}
}

// admit adds each entry CanonicalHost accepts to p's allowlist, before p is
// shared, and returns the zero-based indexes of the refused ones; a blank
// entry is skipped.
func (p *HostPolicy) admit(entries []string) (invalidIndexes []int) {
	for i, e := range entries {
		s := strings.TrimFunc(e, edgeRune)
		if s == "" {
			continue
		}
		key := CanonicalHost(s)
		if key == "" {
			invalidIndexes = append(invalidIndexes, i)
			continue
		}
		p.allowed[key] = struct{}{}
	}
	return invalidIndexes
}

// Active reports whether the gate is engaged: true for every policy
// ParseHostSetting returns, false for a nil one.
func (p *HostPolicy) Active() bool {
	return p != nil && p.active
}

// Size reports the number of distinct canonicalized hosts in the allowlist. A
// nil policy has size zero.
func (p *HostPolicy) Size() int {
	if p == nil {
		return 0
	}
	return len(p.allowed)
}

// Allows reports whether the request is admitted. A nil policy admits every
// request. Any other admits a request only when its Host is in the allowlist,
// when WithIPLiteralHosts was set and the Host is an IP address, or, when
// WithLoopbackExempt was set, when the request is local by LoopbackRequest's
// rule. r.Host is the only host value consulted; X-Forwarded-Host is
// client-controlled and ignored. A malformed Host, a bare IPv6 address
// included, never matches.
func (p *HostPolicy) Allows(r *http.Request) bool {
	if p == nil || !p.active {
		return true
	}
	return p.admits(r)
}

// admits applies p's rule to r whether or not p is active.
func (p *HostPolicy) admits(r *http.Request) bool {
	host := wireAuthority(r.Host)
	return p.listsHost(r.Host, host) || p.loopbackExempt && localRequest(r, host)
}

// listsHost reports whether p names hostport, canonicalized as canon, by its
// allowlist, with WithIPLiteralHosts as an IP address, or, for Authorities'
// policy, as localhost. It leaves out WithLoopbackExempt, which admits by the
// socket peer rather than a name.
func (p *HostPolicy) listsHost(hostport, canon string) bool {
	_, ok := p.allowed[canon]
	return ok || p.ipLiteralHosts && ipLiteralHost(hostport, canon) || p.localhost && canon == localhostName
}

// Middleware returns the allowlist as httpserver middleware. A nil policy
// returns the next handler unwrapped, the "off" contract RateLimiter and
// RouteTimeout share. Any other answers a disallowed Host with 403
// host_not_allowed through its responder (WithHostResponder), else WriteError's
// envelope with the policy's remediation, and logs LogRefusal's line. Put it
// outermost among request-authorization middleware: a DNS-rebinding request
// makes Origin and Host agree, so only the exact-Host check breaks it
// (CWE-346).
func (p *HostPolicy) Middleware() Middleware {
	if p == nil || !p.active {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if p.Allows(r) {
				next.ServeHTTP(w, r)
				return
			}
			p.LogRefusal(r)
			p.refuse(w, r, p.responder)
		})
	}
}

// refuse answers a refused Host through errs, or, when errs is nil, with
// WriteError's envelope carrying p's remediation.
func (p *HostPolicy) refuse(w http.ResponseWriter, r *http.Request, errs ErrorResponder) {
	if errs != nil {
		errs(w, r, http.StatusForbidden, hostRefusalCode, hostRefusalMsg)
		return
	}
	body := NewErrorResponse(r, hostRefusalCode, hostRefusalMsg)
	body.Remediation = cmp.Or(p.remediation, body.Remediation)
	WriteErrorBody(w, http.StatusForbidden, body)
}

// LoopbackRequest reports whether r came from this host's own network stack:
// its socket peer is loopback and its Host names the local host, or its peer is
// the connection's own local address and its Host is that address. Both legs
// must hold, and each fails closed on a malformed value. It reads r.RemoteAddr,
// r.Host and the local address http.Server records, never a forwarded header.
// It decides admission only, for a loopback-only route. Unlike HostPolicy,
// whose allowlist admits a remote caller sending an allowed Host such as
// localhost, nothing outside this host can satisfy it.
func LoopbackRequest(r *http.Request) bool {
	return localRequest(r, wireAuthority(r.Host))
}

// localRequest reports whether r came from this host's own network stack and
// names the address it reached: a loopback peer whose Host is the local host,
// or a peer at the connection's own local address whose Host is that address
// (the probe of a service bound to one non-loopback address). No remote peer
// can hold the server's own address: the handshake's reply to it never leaves
// the host. canon is wireAuthority(r.Host).
func localRequest(r *http.Request, canon string) bool {
	peer, ok := peerAddr(r.RemoteAddr)
	if !ok {
		return false
	}
	if peer.IsLoopback() {
		return isLoopbackHost(canon)
	}
	if peer != listenerAddr(r) {
		return false
	}
	host, err := netip.ParseAddr(canon)
	return err == nil && host == peer
}

// isLoopbackHost reports whether a CanonicalHost-normalized value names the
// local host: the literal "localhost" or any loopback IP (127.0.0.0/8, ::1).
func isLoopbackHost(canon string) bool {
	if canon == localhostName {
		return true
	}
	ip := net.ParseIP(canon)
	return ip != nil && ip.IsLoopback()
}

// peerAddr parses an http.Request.RemoteAddr, which the server sets from the
// accepted connection ("host:port"), so it cannot be spoofed at this layer.
// Anything that does not split as host:port, or carries a zone, fails closed:
// a zone marks a link-local peer, which no Host names (CanonicalHost refuses a
// zoned literal), and a lenient fallback would let a hand-built RemoteAddr
// widen the carve-out. It stays unexported: a peer-only gate admits a
// DNS-rebound page on this host (CWE-346).
func peerAddr(remoteAddr string) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	a, err := netip.ParseAddr(host)
	if err != nil || a.Zone() != "" {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}

// listenerAddr is the local address http.Server records under
// LocalAddrContextKey, or the zero Addr when there is no TCP one or it is
// unspecified, which no peer matches.
func listenerAddr(r *http.Request) netip.Addr {
	ta, _ := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	a := ta.AddrPort().Addr().Unmap()
	if a.IsUnspecified() {
		return netip.Addr{}
	}
	return a
}

// LogRefusal writes the Warn line Middleware writes for a refused Host, for a
// caller that admits by its own rule and writes its own refusal. It logs
// through the policy's logger (WithHostAllowlistLogger), or slog.Default as it
// is at that moment when the policy has none or is nil. The line carries no
// path, which can hold a token; the access line with the same request_id has
// it. The Host is empty when the request named none: HTTP/1.0 or HTTP/2
// without one, or an empty Host header.
func (p *HostPolicy) LogRefusal(r *http.Request) {
	var logger *slog.Logger
	if p != nil {
		logger = p.logger
	}
	reason := "host not in allowlist"
	switch {
	case r.Host == "":
		reason = "missing host"
	case wireAuthority(r.Host) == "":
		reason = "malformed host"
	}
	attrs := []slog.Attr{
		slog.String("reason", reason),
		slog.String("host", boundLoggedPath(r.Host, maxLoggedHost)),
		slog.String("remote", r.RemoteAddr),
	}
	if id := RequestIDFromContext(r.Context()); id != "" {
		attrs = append(attrs, slog.String("request_id", id))
	}
	orDefault(logger).LogAttrs(r.Context(), slog.LevelWarn, "httpserver: host not allowed", attrs...)
}
