// Package ssrf provides URL validation and a hardened HTTP transport to prevent
// server-side request forgery (SSRF). Use this package to vet any URL before
// making an outbound HTTP request.
//
// Trust model: DNS resolution is delegated to net.DefaultResolver (or a custom
// resolver via [WithResolver]). The transport resolves a hostname once and
// dials only the resolved literal IPs. Additionally, a [net.Dialer]
// ControlContext hook validates the actually-connected IP at socket creation
// time, providing defense-in-depth against DNS rebinding/TOCTOU attacks even
// if the resolve-once layer is somehow bypassed.
//
// # Unsupported by design
//
// The following features are intentionally NOT implemented (docs/non-goals.md
// has the reasons):
//   - Custom allow/deny IP lists: WithAddressPolicy(func(netip.Addr) bool) already provides this.
//   - Hostname allowlist/denylist: Application-layer policy, not core SSRF defense.
//   - Happy Eyeballs (RFC 8305): Security library prioritizes correctness over speed.
//   - Response body size limit: Use io.LimitReader at the application layer.
//   - Blanket 2001::/23 block: Overly broad; we block specific non-routable sub-ranges.
//   - ISATAP embedded IPv4: Uses fe80::/64 (already blocked) or routable prefixes.
//   - DNS-over-HTTPS/TLS resolver: WithResolver enables plugging in any implementation.
package ssrf

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/cplieger/go/textsafe"
	"github.com/cplieger/go/urlform"
)

const schemeHTTPS = "https"

// DNS presentation-form limits, RFC 1035. maxDNSName is the 255-octet wire limit
// minus the root label's length byte and terminating zero, which is the familiar
// 253 characters a name occupies when written down without its trailing dot.
// A host at either bound is accepted, so no resolvable name is ever refused for
// length; only a value that could not be a name is.
const (
	maxDNSName  = 253
	maxDNSLabel = 63
)

// maxRedirects is the maximum number of redirect hops a SafeRedirectPolicy
// will follow before refusing further redirects.
const maxRedirects = 10

// maxDialIPs caps how many already-validated resolved IPs the dialer will
// attempt, bounding total dial time against an attacker-controlled resolver
// returning many policy-passing IPs that all blackhole. Every resolved IP is
// still validated before dialing (fail-closed); this only limits dial attempts
// among the validated set. Defense-in-depth, matching smokescreen/safeurl.
const maxDialIPs = 8

// dnsLookupTimeout bounds each lookup a dial makes, the target's and a
// proxy's.
const dnsLookupTimeout = 5 * time.Second

// The HTTP/2 health check closes a connection that read no frame for
// h2SendPingTimeout and then left its PING unanswered for h2PingTimeout.
// Invariant: their sum stays below responseHeaderTimeout, so a request on a
// silent connection ends "client connection lost" before its header timeout
// and its retry dials a new connection. A caller deadline at or under the sum
// does not get that fast close.
const (
	responseHeaderTimeout = 15 * time.Second
	h2SendPingTimeout     = 10 * time.Second
	h2PingTimeout         = 3 * time.Second
)

// ErrorKind classifies SSRF validation failures. Consumers can use
// errors.As(*Error) and switch on Kind for programmatic handling.
type ErrorKind int

const (
	// KindInvalidURL indicates the URL could not be parsed.
	KindInvalidURL ErrorKind = iota + 1
	// KindBadScheme indicates the URL scheme is not allowed.
	KindBadScheme
	// KindEmptyHost indicates the URL has no host component.
	KindEmptyHost
	// KindLocalhost indicates the URL points to localhost.
	KindLocalhost
	// KindBareHostname indicates a hostname without dots (e.g. "internal").
	KindBareHostname
	// KindNonPublicIP indicates the resolved IP is not globally routable.
	KindNonPublicIP
	// KindDNSFailed indicates DNS resolution failed.
	KindDNSFailed
	// KindPolicyDenied indicates the custom policy rejected the IP.
	KindPolicyDenied
	// KindBadPort indicates the port is not in the allowed set.
	KindBadPort
	// KindTooManyRedirects indicates a redirect chain exceeded the hop limit.
	KindTooManyRedirects
	// KindInvalidHost indicates the host is not a canonical host at all: it
	// carries a byte no DNS label may hold, or an IP literal carries a zone
	// identifier. Distinct from KindNonPublicIP, which means a well-formed host
	// that points somewhere private.
	KindInvalidHost
	// KindProtocolsRefused indicates the transport's Protocols enable
	// unencrypted HTTP/2 without HTTP/1, under which net/http pools http and
	// https connections by host and port alone.
	KindProtocolsRefused

	// Append new Kinds here, before kindEnd, so the values above keep their
	// numbers.

	// kindEnd is one past the last Kind. It must stay last: the exhaustive
	// Kind tests iterate up to it, so a Kind declared below it goes unchecked.
	//deadset:ignore DS1102 -- Sentinel the exhaustive Kind tests iterate up to, so a newly added Kind cannot go untested.
	kindEnd
)

// Error is a structured SSRF validation error with a machine-readable Kind.
// The refused host, the refused value and the underlying cause are the three
// members that can hold caller text, so all three live in unexported fields:
// no default rendering of this error carries them, [json.Marshal], a nested
// slog record, %#v and a copy of the struct included. [Error.Host],
// [Error.Value] and [Error.Unwrap] reach them.
type Error struct {
	cause *causeHolder
	host  *string
	value *string
	// Msg is the package's own fixed description of the refusal. It never
	// holds the refused value or the cause's text; those are behind
	// [Error.Host], [Error.Value] and [Error.Unwrap].
	Msg string
	// Kind classifies the refusal; switch on it after errors.As.
	Kind ErrorKind
}

// Error renders Msg alone. The cause stays reachable through Unwrap.
func (e *Error) Error() string { return e.Msg }

// Host returns the hostname or IP that triggered the error, and "" when the
// refusal names none. It is caller-supplied text and must not be logged. It is
// sanitized to one line and capped at 253 bytes, RFC 1035's maximum DNS name
// length, the "..." marking a cut included, so compare it for equality only
// against a host you know is legal.
func (e *Error) Host() string {
	if e.host == nil {
		return ""
	}
	return *e.host
}

// Value returns the refused value when it is not a host, and "" when none is:
// the scheme, the port text, the address or the zone identifier. It is
// caller-supplied text and must not be logged. It is sanitized to one line and
// capped at 259 bytes, marker included.
func (e *Error) Value() string {
	if e.value == nil {
		return ""
	}
	return *e.value
}

// Unwrap returns the underlying cause, so errors.Is and errors.As reach it.
func (e *Error) Unwrap() error { return e.cause.unwrap() }

// causeHolder keeps a cause out of every default rendering of an Error. A
// resolver's error can be a value type, such as net.InvalidAddrError, whose
// value is its own text; held in an error field it prints under %#v on the
// error and under %+v on a copy of it. A pointer to this holder prints as an
// address instead, and Unwrap hands back the original error.
type causeHolder struct{ err error }

// holdCause boxes err, and returns nil for a nil error so Unwrap keeps
// answering nil.
func holdCause(err error) *causeHolder {
	if err == nil {
		return nil
	}
	return &causeHolder{err: err}
}

// unwrap returns the held error, and nil for no holder.
func (h *causeHolder) unwrap() error {
	if h == nil {
		return nil
	}
	return h.err
}

// NewError builds an *Error with kind, the fixed message msg and cause, which
// [Error.Unwrap] returns. It is for a caller that needs a typed refusal of its
// own, such as a test fixture: the host and the value are the package's own
// operands, boxed behind [Error.Host] and [Error.Value], and a refusal this
// package returns is the way to obtain one carrying them.
func NewError(kind ErrorKind, msg string, cause error) *Error {
	return ssrfErr(kind, "", msg, cause)
}

// ssrfErr builds the package's error. It is the SINGLE producer of the boxed
// host and cause, so the sanitize-and-bound policy holds at every call site
// without any of them repeating it.
func ssrfErr(kind ErrorKind, host, msg string, err error) *Error {
	e := &Error{Kind: kind, Msg: msg, cause: holdCause(err)}
	if h := hostForLog(host); h != "" {
		e.host = &h
	}
	return e
}

// withValue sets the boxed value under its sanitize-and-cap policy and
// returns e.
func (e *Error) withValue(v string) *Error {
	if s := valueForLog(v); s != "" {
		e.value = &s
	}
	return e
}

// AddressPolicy controls whether a resolved IP address is allowed or denied.
// Return true to allow the connection, false to block it.
// The default policy (used when none is provided) is [IsPublicAddr].
type AddressPolicy func(addr netip.Addr) bool

// Resolver abstracts DNS resolution for testing and custom environments.
// The standard library's [net.Resolver] satisfies this interface.
type Resolver interface {
	// LookupNetIP resolves host to its addresses for network ("ip", "ip4" or
	// "ip6"), as net.Resolver.LookupNetIP does.
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// TransportOption configures [SafeTransport].
type TransportOption func(*transportConfig)

type transportConfig struct {
	policy            AddressPolicy
	dialer            *net.Dialer
	resolver          Resolver
	logger            *slog.Logger
	allowedPorts      map[uint16]struct{}
	proxy             func(*http.Request) (*url.URL, error)
	proxyTLS          *tls.Config
	urlPolicy         *URLPolicy
	fixedHosts        []string
	fixedHostsInvalid bool
	policyIsCustom    bool
}

// WithAddressPolicy sets a custom allow/deny policy for resolved IP addresses.
// The policy is called after unmapping IPv4-mapped IPv6 addresses, and never
// with a zoned or invalid address, which is refused as [KindNonPublicIP].
// A nil policy is ignored (the default [IsPublicAddr] policy is retained).
func WithAddressPolicy(p AddressPolicy) TransportOption {
	return func(c *transportConfig) {
		if p != nil {
			c.policy = p
			c.policyIsCustom = true
		}
	}
}

// WithDialer sets the [net.Dialer] for outbound connections, wrapped with
// SSRF-safe DNS resolution; its Timeout, KeepAlive and other fields apply. A
// nil dialer keeps the default.
//
// Its ControlContext hook is always replaced with the socket-time IP check,
// the layer against DNS rebinding, and its Control is cleared. SafeTransport
// copies d, so a later change to d reaches no dial, direct or through a proxy.
func WithDialer(d *net.Dialer) TransportOption {
	return func(c *transportConfig) {
		if d != nil {
			c.dialer = d
		}
	}
}

// WithResolver sets a custom DNS resolver for hostname resolution.
// Useful for testing or environments with custom resolvers (e.g., CoreDNS sidecar).
// A nil resolver is ignored (net.DefaultResolver is retained).
func WithResolver(r Resolver) TransportOption {
	return func(c *transportConfig) {
		if r != nil {
			c.resolver = r
		}
	}
}

// WithLogger sets the logger the transport writes its dial, Control and
// [WithURLPolicy] refusals to, so a caller running one transport per peer can
// attribute each line. A nil logger is ignored; with none, each line goes to
// slog.Default as it is written. The redirect policies take their logger from
// URLPolicy.WithLogger.
func WithLogger(l *slog.Logger) TransportOption {
	return func(c *transportConfig) {
		if l != nil {
			c.logger = l
		}
	}
}

// orDefault is l, or slog.Default at the moment of the call when l is nil.
func orDefault(l *slog.Logger) *slog.Logger {
	if l != nil {
		return l
	}
	return slog.Default()
}

// WithAllowedPorts sets the ports that outbound connections may target.
// By default only port 443 is allowed (matching the HTTPS-only posture).
// Passing no ports retains that default. Later calls replace the set, so this
// is last-wins with itself.
//
// There is deliberately no way to switch the port check off. A caller whose
// peer lives on a port it cannot enumerate ahead of time should build its
// transport once the destination IS known and pass that one port — pinning the
// destination it already validated is a stronger check than any standing
// permissive policy, and it keeps the widest setting off this library's
// surface.
func WithAllowedPorts(ports ...uint16) TransportOption {
	return func(c *transportConfig) {
		if len(ports) == 0 {
			return
		}
		m := make(map[uint16]struct{}, len(ports))
		for _, p := range ports {
			m[p] = struct{}{}
		}
		c.allowedPorts = m
	}
}

// WithURLPolicy makes the transport judge every http and https request's URL
// against p, redirect hops and reused HTTP/2 connections included, before a
// proxy is chosen, a connection is taken or a dial starts, so a refused URL
// opens no connection and reaches no [WithProxy] function. A refusal is an
// [*Error] of the Kind p.Validate gives, its Msg prefixed "request blocked
// (SSRF): ", logged on the transport's [WithLogger] logger, never p's.
// [SafeTransport] leaves any other scheme to net/http and a protocol
// registered for it; [SafeRoundTripper] judges it too. Later calls replace p.
func WithURLPolicy(p URLPolicy) TransportOption {
	return func(c *transportConfig) {
		c.urlPolicy = &p
	}
}

// URLPolicy validates URL schemes and hosts before requests or redirect hops.
// The zero value allows HTTPS only, so it is ready for use without a constructor.
// A URLPolicy performs no DNS lookup; pair it with [SafeTransport] when making
// requests so resolved and connected addresses are validated at the dial boundary.
type URLPolicy struct {
	logger         *slog.Logger
	allowedSchemes []string
}

// WithLogger returns a copy of p whose RedirectPolicy writes its refusals to
// l, so a caller running one client per peer can attribute each line. A nil l
// is ignored, as the transport's WithLogger ignores it, so the copy keeps p's
// logger; a policy that never had one writes to slog.Default at the time of
// each line.
func (p URLPolicy) WithLogger(l *slog.Logger) URLPolicy {
	if l != nil {
		p.logger = l
	}
	return p
}

// NewURLPolicy returns a URL policy allowing the given schemes. With no
// schemes it returns the HTTPS-only default. An empty scheme is skipped: a
// protocol-relative URL has an empty scheme, so allowing "" would let
// //8.8.8.8/ through; if no scheme remains, the HTTPS-only default applies.
//
// Scheme matching is case-insensitive over ASCII and byte-exact outside it,
// which is the whole of RFC 3986's scheme grammar. Folding it over Unicode would
// mean a scheme the grammar excludes could match an allowed one: strings.ToLower
// maps U+212A KELVIN SIGN to "k", so "\u212Aafka" would satisfy an allowed
// "kafka".
func NewURLPolicy(schemes ...string) URLPolicy {
	if len(schemes) == 0 {
		return URLPolicy{}
	}
	allowed := make([]string, 0, len(schemes))
	for _, scheme := range schemes {
		if scheme != "" {
			allowed = append(allowed, scheme)
		}
	}
	if len(allowed) == 0 {
		return URLPolicy{}
	}
	return URLPolicy{allowedSchemes: allowed}
}

// Validate checks that raw uses an allowed scheme and that its host, as
// written, is a literal public address or a dotted name other than localhost.
// It performs no DNS lookup, so a public name that resolves to a private
// address passes: pair it with SafeTransport, which checks every resolved and
// connected address.
func (p URLPolicy) Validate(raw string) error {
	return validateURLWithSchemes(raw, p.allowedSchemes)
}

// ValidateURL checks that a URL uses HTTPS and that its host, as written, is
// a literal public address or a dotted name other than localhost. It rejects
// HTTP (cleartext), non-HTTP schemes, loopback, private and link-local
// literals, and hostnames without dots ("localhost", "internal"). It performs
// no DNS lookup, so a public name that resolves to a private address passes:
// pair it with SafeTransport, which checks every resolved and connected
// address.
func ValidateURL(raw string) error {
	return validateURLWithSchemes(raw, nil)
}

// classifyURL is the classification core: it returns the *Error describing why
// u is unsafe (nil if safe). Like every function on the validation path it
// performs no logging; see [validateURLWithSchemes] for why.
//
// It judges the parsed URL it is handed. That is deliberate: the redirect policy
// validates the very *url.URL net/http is about to dial, not a re-parse of its
// text, so the check and the use cannot land on two different objects. Measured
// on go1.27.0 over 36 adversarial seeds plus 400,000 randomized authorities,
// url.Parse(u.String()) preserved Scheme, Hostname and Port in every case — the
// round trip was faithful, and taking the parsed URL directly means that no
// longer has to be re-established on each toolchain.
//
// If schemes is nil, only HTTPS is allowed. Scheme matching folds over ASCII
// ([urlform.EqualASCIIFold]) rather than through strings.ToLower, because u may
// be caller-constructed rather than parsed and its Scheme can then hold bytes
// RFC 3986's grammar excludes.
func classifyURL(u *url.URL, schemes []string) *Error {
	if schemes == nil {
		if !urlform.EqualASCIIFold(u.Scheme, schemeHTTPS) {
			return ssrfErr(KindBadScheme, "", "URL scheme must be https", nil).withValue(u.Scheme)
		}
	} else if !slices.ContainsFunc(schemes, func(s string) bool { return urlform.EqualASCIIFold(s, u.Scheme) }) {
		return ssrfErr(KindBadScheme, "", "URL scheme is not allowed", nil).withValue(u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return ssrfErr(KindEmptyHost, "", "URL has empty host", nil)
	}
	return hostValidationError(host)
}

// classifyURLWithSchemes parses raw and hands the result to [classifyURL],
// returning the concrete *Error. [validateURLWithSchemes] is the wrapper that
// converts it to the error interface. If schemes is nil, only HTTPS is allowed.
func classifyURLWithSchemes(raw string, schemes []string) *Error {
	u, err := url.Parse(raw)
	if err != nil {
		return ssrfErr(KindInvalidURL, "", "invalid URL", err)
	}
	return classifyURL(u, schemes)
}

// validateURLWithSchemes validates a URL against a set of allowed schemes,
// converting the *Error from [classifyURLWithSchemes] to the error interface.
// If schemes is nil, only HTTPS is allowed.
//
// It does NOT log, and that is deliberate. Validation computes a verdict and
// returns it fully described in the *Error — Kind, Host, Msg and Err — so the
// caller already holds everything a log line could carry, and whether to record
// it belongs to the caller rather than to this package. Emitting here would give
// a pure predicate a side channel into a global sink the caller cannot see,
// configure, or silence. Only the transport half logs, because its rejections
// fire inside net/http where the error can be retried or wrapped past
// recognition before any caller sees it. [IsPublicHost] is silent for the same
// reason, and every entry point on this path behaves the same way.
//
// The explicit nil check is load-bearing: `return classifyURLWithSchemes(...)`
// would put a typed nil *Error into a non-nil error interface, so every valid
// URL would report a failure. Do not collapse it.
func validateURLWithSchemes(raw string, schemes []string) error {
	if verr := classifyURLWithSchemes(raw, schemes); verr != nil {
		return verr
	}
	return nil
}

// IsPublicHost reports whether host, as written, is a literal public address
// or a dotted name other than localhost. It returns false for localhost, bare
// hostnames, RFC 1918 and link-local literals, and RFC 6598 shared address
// space. It performs no DNS lookup, so a public name that resolves to a
// private address is reported public: pair it with SafeTransport, which checks
// every resolved and connected address.
//
// Like [ValidateURL] it emits no log line: the whole validation path returns
// its verdict and lets the caller decide whether to record it.
func IsPublicHost(host string) bool {
	return hostValidationError(host) == nil
}

// IsPublicAddr reports whether addr is a globally routable unicast address.
// Rejects loopback, private (RFC 1918/RFC 4193), link-local, multicast,
// unspecified, shared (RFC 6598 CGNAT), "this host" (0.0.0.0/8), former
// Class E (240.0.0.0/4), non-routable documentation/benchmarking ranges
// (RFC 5737, RFC 2544, RFC 6666, RFC 3849, RFC 9637, RFC 9602), and
// embedded IPv4 inside 6to4, NAT64, Teredo, or IPv4-compatible wrappers.
func IsPublicAddr(addr netip.Addr) bool {
	return isPublicAddr(addr)
}

// normalizeHostForValidation trims and canonicalizes host for the public-host
// classification core, returning the cleaned host or the *Error for the
// whitespace and empty-host rejections it detects along the way (nil error when
// host is well-formed enough to classify).
func normalizeHostForValidation(host string) (string, *Error) {
	// Trim surrounding ASCII whitespace. The canonical-host gate would refuse a
	// space anyway (it is not a legal host byte), so this is a compatibility
	// affordance for a padded but otherwise well-formed host, not a security
	// measure. Interior whitespace is left for that gate to refuse.
	host = strings.Trim(host, " \t\n\v\f\r")

	// A single trailing dot is the root label, and RFC 1034 presentation syntax
	// admits it: "example.com." and "example.com" name the same node, and WHATWG
	// treats both as valid ("The example.com and example.com. domains are not
	// equivalent and typically treated as distinct"). Strip exactly one, and do
	// it HERE, before the localhost fold in [hostValidationError], so that
	// "localhost." still reports KindLocalhost rather than degrading to a
	// generic refusal.
	//
	// A trailing dot also DISABLES resolver search-list suffixing
	// (resolv.conf(5)), so the dotted spelling is the safer one against
	// ndots expansion. Refusing it would push callers toward the riskier form.
	//
	// Two or more trailing dots are not presentation syntax; they leave an empty
	// label, which the gate refuses.
	host = strings.TrimSuffix(host, ".")

	if host == "" {
		return host, ssrfErr(KindEmptyHost, host, "empty host", nil)
	}
	return host, nil
}

// canonicalHostError is the CLOSED terminal gate: it returns nil only for a host
// this package positively recognizes, and an *Error for everything else. It is
// what replaced a permissive "contains a dot, therefore a public hostname" arm.
//
// The arm it replaced was the root cause of a family of bypasses, each closed
// individually as it was found: non-canonical IPv4 encodings, bracketed IPv6,
// trailing dots, interior whitespace. Two more were found in 2026-08 and are the
// reason this gate exists, both of which reach a private literal through
// STANDARD IDNA processing rather than through anything exotic:
//
//   - Format characters UTS-46 deletes. "127.0.0.1\u200b" (ZWSP) and the same
//     with U+00AD, U+2060, U+FEFF or U+180B all map to exactly "127.0.0.1" with
//     no error, and "169.254.169.254\u200b" maps to the cloud metadata address.
//   - Characters UTS-46 maps to ASCII digits. "\uff11\uff16\uff19.254.169.254"
//     (fullwidth digits) maps to "169.254.169.254"; "\u2460.\u2461.\u2462.\u2463"
//     (circled digits) maps to "1.2.3.4". WHATWG names this class
//     IPv4-non-ASCII-input.
//
// Enumerating those runes would be endless, so the gate inverts the question:
// only ASCII letters, digits, hyphen and underscore may appear in a label, which
// refuses every rune in both families with one condition and refuses the next
// such family without an edit.
//
// SCOPE, and it is narrower than it looks: this is SYNTACTIC closure. A
// well-formed public-looking name that RESOLVES to a private address still
// passes, by design — "metadata.google.internal" and "a.localhost" are the
// canonical examples. Only [SafeTransport]'s post-resolution checks stop those.
func canonicalHostError(host string) *Error {
	// Why non-ASCII is refused and not converted: docs/host-validation.md.
	// This check is a DIAGNOSTIC, not the guard. The label byte class below
	// already refuses every non-ASCII byte, so deleting this loop would open no
	// hole; it buys the message naming the remedy, and the correct Kind for a
	// SINGLE-LABEL U-label ("bücher" reports KindBareHostname without it).
	// Verified by mutation.
	for i := range len(host) {
		if host[i] >= utf8.RuneSelf {
			return ssrfErr(KindInvalidHost, host, "URL host is not ASCII, supply an A-label", nil)
		}
	}

	// Authority syntax is not a host. url.Hostname() and net.SplitHostPort both
	// strip brackets, so ValidateURL never reaches here with them; a direct
	// IsPublicHost caller passing raw authority syntax is refused rather than
	// silently reinterpreted. Stripping them was how smokescreen's deny list was
	// bypassed (CVE-2022-29188).
	if strings.ContainsAny(host, "[]") {
		return ssrfErr(KindInvalidHost, host, "URL host carries authority syntax, pass a bare host", nil)
	}

	// The DNS presentation-form limit. Checked before splitting so an
	// attacker-sized host costs one comparison.
	if len(host) > maxDNSName {
		return ssrfErr(KindInvalidHost, host,
			fmt.Sprintf("URL host exceeds %d bytes", maxDNSName), nil)
	}

	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return ssrfErr(KindBareHostname, host, "URL points to bare hostname", nil)
	}
	for _, label := range labels {
		if verr := hostLabelError(host, label); verr != nil {
			return verr
		}
	}

	// A name whose rightmost label is numeric is an IPv4 encoding, not a domain.
	// This is what catches the alternate encodings netip.ParseAddr rejects but a
	// libc resolver accepts: dotted-octal "0177.0.0.1", dotted-hex "0x7f.0.0.1",
	// short-form "127.1", oversized inet_aton "192.168.257".
	if endsInNumber(labels[len(labels)-1]) {
		return ssrfErr(KindNonPublicIP, host, "URL host is a non-canonical IP encoding", nil)
	}
	return nil
}

// hostLabelError returns the *Error describing why label is not a legal DNS
// label, or nil if it is. host is carried only so [Error.Host] names the whole
// host the caller passed rather than the fragment that failed.
func hostLabelError(host, label string) *Error {
	if label == "" || len(label) > maxDNSLabel {
		return ssrfErr(KindInvalidHost, host, "URL host has an empty or oversized label", nil)
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return ssrfErr(KindInvalidHost, host, "URL host has a label bounded by a hyphen", nil)
	}
	for i := range len(label) {
		if !isHostLabelByte(label[i]) {
			return ssrfErr(KindInvalidHost, host, "URL host is not a canonical DNS name", nil)
		}
	}
	return nil
}

// isHostLabelByte reports whether c may appear in a DNS label.
//
// Letters, digits and hyphen are RFC 1034's set. Underscore is admitted
// deliberately, and the two authorities disagree about it: WHATWG omits it from
// both the forbidden-host and forbidden-domain code point sets, while
// x/net/idna's Lookup profile refuses it under UTS-46 UseSTD3ASCIIRules. It is
// admitted here because refusing it has no security value (underscore cannot be
// mapped to a dot or a digit, and cannot form an IP literal) while a Go consumer
// CAN reach such a host: measured, net.Resolver puts "a_b.example.com" on the
// wire, unlike a U-label, which it refuses before sending anything.
func isHostLabelByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') || c == '-' || c == '_'
}

// endsInNumber reports whether a name's rightmost label makes the whole name an
// IPv4 address rather than a domain. It implements WHATWG's "ends in a number"
// checker: the label is all ASCII digits, or it is "0x"/"0X" followed by zero or
// more ASCII hex digits.
//
// https://url.spec.whatwg.org/#ends-in-a-number-checker
//
// A stricter rule was considered and rejected: "the rightmost label must begin
// with an ASCII letter" gives an identical verdict on every dangerous input and
// on every real TLD, and differs only by ALSO refusing digit-leading
// non-numeric labels ("3internal", "4chan"). That is compatibility cost for no
// security gain, and it would tie this grammar to today's root-zone inventory
// rather than to a published rule.
//
// The sibling httpserver library carries its own numeric-IPv4 heuristic (inside
// CanonicalHost's hostname validation) with a deliberately DIFFERENT reject set:
// httpserver keys an exact-match inbound Host allowlist with no resolution, so it
// accepts dotted-hex forms like "0x7f.0.0.1" as plain textual labels, while this
// outbound classifier must reject them because they reach a resolver. The two
// must NOT be unified — see CanonicalHost's doc for the inbound rationale.
func endsInNumber(label string) bool {
	if label == "" {
		return false
	}
	if isDecimalDigits(label) {
		return true
	}
	// "0x" alone qualifies: the spec says "zero or more ASCII hex digits".
	if len(label) >= 2 && label[0] == '0' && (label[1] == 'x' || label[1] == 'X') {
		return isHexDigits(label[2:])
	}
	return false
}

// hostValidationError returns the SSRF *Error describing why host is not a
// public hostname, or nil if it is public. It performs NO logging — it is the
// shared classification core behind both [ValidateURL] and the [IsPublicHost]
// predicate, and the whole validation path is silent by design
// ([validateURLWithSchemes] carries the reasoning).
func hostValidationError(host string) *Error {
	host, verr := normalizeHostForValidation(host)
	if verr != nil {
		return verr
	}

	// A host's grammar is ASCII (RFC 1035; an internationalized name arrives
	// as an "xn--" A-label), so the fold is ASCII-only: a Unicode fold would
	// make this verdict depend on the toolchain's fold table.
	if urlform.EqualASCIIFold(host, "localhost") {
		return ssrfErr(KindLocalhost, host, "URL points to localhost", nil)
	}

	// Parse as IP first.
	if addr, err := netip.ParseAddr(host); err == nil {
		// A zone identifier scopes an address to one interface, so it is
		// meaningless on a globally routable address and cannot be dialed as
		// written by a normal client. netip.ParseAddr accepts one only on IPv6,
		// which is why "2606:4700::1111%eth0" reaches here at all while
		// "127.0.0.1%eth0" does not (that one fails to parse and is caught by
		// the canonical-host gate below). Refusing here closes the IPv6 half:
		// without it, isPublicAddr judges the address and reports a zoned
		// global address PUBLIC. RFC 6874 permits a zone in a URI only for
		// link-local, and WHATWG omits zone support from URL host parsing
		// outright ("Support for <zone_id> is intentionally omitted").
		if addr.Zone() != "" {
			return ssrfErr(KindInvalidHost, host, "URL host carries a zone identifier", nil).withValue(addr.Zone())
		}
		addr = addr.Unmap()
		if !isPublicAddr(addr) {
			return ssrfErr(KindNonPublicIP, host, "URL points to non-public IP", nil)
		}
		return nil
	}

	// Not an IP literal, so the closed gate decides. Everything it does not
	// positively recognize is refused; there is no permissive fallthrough.
	return canonicalHostError(host)
}

// isHexDigits reports whether every rune in s is a hexadecimal digit. An empty
// s reports true (vacuous), which is what endsInNumber wants for the bare "0x"
// form the WHATWG rule admits.
func isHexDigits(s string) bool {
	for _, c := range s {
		if !isHexDigit(c) {
			return false
		}
	}
	return true
}

// isHexDigit reports whether c is a hexadecimal digit (0-9, a-f, A-F).
func isHexDigit(c rune) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// isDecimalDigits reports whether every rune in s is a decimal digit (0-9).
func isDecimalDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// reasonLabels is the bounded, low-cardinality label table backing
// [reasonLabel]. Keep it in sync with the Kinds routed through that helper: a
// new Kind without an entry here silently degrades to "blocked". Every value is
// a snake_case constant and never embeds a host or IP.
var reasonLabels = map[ErrorKind]string{
	KindInvalidURL:       "invalid_url",
	KindBadScheme:        "scheme",
	KindEmptyHost:        "empty_host",
	KindLocalhost:        "localhost",
	KindBareHostname:     "bare_hostname",
	KindNonPublicIP:      "non_public_ip",
	KindDNSFailed:        "dns_failed",
	KindPolicyDenied:     "policy_denied",
	KindBadPort:          "bad_port",
	KindTooManyRedirects: "too_many_redirects",
	KindInvalidHost:      "invalid_host",
	KindProtocolsRefused: "protocols_refused",
}

// String returns the Kind's snake_case reason label, or "blocked" for a value
// outside the constants. It is the "reason" the redirect policy, the
// [WithURLPolicy] check, the address-policy refusals and the Protocols refusal
// log for this Kind. The transport's structural refusals and its
// disallowed-port refusal log finer labels of their own ("port_not_allowed"
// for KindBadPort, and "disallowed_network" and "unparseable_ip" for
// KindNonPublicIP, among others), so a transport line's reason can be finer
// than String for the Kind the call returns.
func (k ErrorKind) String() string { return reasonLabel(k) }

// reasonLabel maps an ErrorKind to the bounded "reason" label logged by the
// redirect policy and the [WithURLPolicy] check (each validates with
// [classifyURL], so every validation Kind reaches them), the address-policy
// refusals ([safeControl], [safeDialContext]) and [refuseProtocols].
// TestReasonLabel_exhaustive keeps [reasonLabels] complete; a missing Kind
// logs "blocked". The structural refusals and checkAllowedPort log finer
// inline labels of their own. A label never carries a host or address.
func reasonLabel(kind ErrorKind) string {
	if label, ok := reasonLabels[kind]; ok {
		return label
	}
	return "blocked"
}

// --- Log attribute shaping ---

// Byte bounds for the untrusted text this package writes to a log attribute.
// Each is the longest LEGAL value for its key, so a well-formed value is never
// truncated and only a malformed one is cut — and on these paths every logged
// value is malformed by definition, because the log line exists to record a
// refusal.
//
// The bounds are per key rather than one number for all of them: a redirect
// URL legitimately runs past a host's ceiling, and a port's text is five digits
// at most, so a single bound would either truncate good data or fail to bound
// the shortest field.
const (
	// maxHostLog is RFC 1035's maximum DNS name length (253 characters as
	// presented, 255 on the wire including the root label and its length
	// byte), so no resolvable host is ever truncated.
	maxHostLog = 253
	// maxAddrLog is a host, ":", and the longest port text ("65535").
	maxAddrLog = maxHostLog + len(":") + len("65535")
)

// hostForLog returns host sanitized and bounded for the host [Error] boxes.
//
// Every site that keeps untrusted text routes it through one of these helpers
// instead of calling textsafe directly. That keeps one policy per
// key in one place, so a site added later cannot silently pick a different
// bound, and it keeps the choice of preset out of the call site.
//
// The preset is [textsafe.SanitizeSingleLineCapped] rather than a plain byte
// cap because a cap alone is not enough: slog's JSONHandler escapes only what
// JSON requires plus U+2028/U+2029, so C1 controls and Unicode Bidi_Control
// reach a JSON log sink intact. The marker counts inside the cap, so each bound
// is the attribute's total. It is not the [textsafe.Untrusted] type either,
// whose LogValue resolves to the unbounded multi-line form.
func hostForLog(host string) string {
	return capForLog(host, maxHostLog)
}

// valueForLog returns a refused non-host value sanitized and bounded for
// [Error.Value]; the widest value it carries is an address. See [hostForLog].
func valueForLog(v string) string {
	return capForLog(v, maxAddrLog)
}

// capForLog is the one preset every ForLog helper applies.
func capForLog(s string, n int) string {
	text, _ := textsafe.SanitizeSingleLineCapped(s, n, "...")
	return text
}

// --- Blocked ranges ---

// IPv4 ranges not globally reachable (RFC 6890 + RFC 5737 + RFC 2544).
var (
	sharedAddrSpace = netip.MustParsePrefix("100.64.0.0/10")   // RFC 6598 CGNAT
	thisHostNet     = netip.MustParsePrefix("0.0.0.0/8")       // RFC 6890 "this host"
	reserved240     = netip.MustParsePrefix("240.0.0.0/4")     // RFC 1112 Class E
	ietfProtoAssign = netip.MustParsePrefix("192.0.0.0/24")    // RFC 5736 IETF Protocol Assignments
	testNet1        = netip.MustParsePrefix("192.0.2.0/24")    // RFC 5737 TEST-NET-1
	testNet2        = netip.MustParsePrefix("198.51.100.0/24") // RFC 5737 TEST-NET-2
	testNet3        = netip.MustParsePrefix("203.0.113.0/24")  // RFC 5737 TEST-NET-3
	benchmarking4   = netip.MustParsePrefix("198.18.0.0/15")   // RFC 2544 Benchmarking
	sixToFourRelay  = netip.MustParsePrefix("192.88.99.0/24")  // RFC 7526 deprecated 6to4 relay
)

// IPv6 ranges not globally reachable.
var (
	discardOnly   = netip.MustParsePrefix("100::/64")      // RFC 6666 Discard-Only
	benchmarking6 = netip.MustParsePrefix("2001:2::/48")   // RFC 5180 Benchmarking
	documentation = netip.MustParsePrefix("2001:db8::/32") // RFC 3849 Documentation
	doc6New       = netip.MustParsePrefix("3fff::/20")     // RFC 9637 Documentation (2024)
	srv6SIDs      = netip.MustParsePrefix("5f00::/16")     // RFC 9602 SRv6 SIDs (2024)
	siteLocal     = netip.MustParsePrefix("fec0::/10")     // RFC 3879 deprecated site-local
)

// IPv6 transition mechanism prefixes.
var (
	sixToFour      = netip.MustParsePrefix("2002::/16")      // RFC 3056 6to4
	nat64Wellknown = netip.MustParsePrefix("64:ff9b::/96")   // RFC 6052 NAT64
	nat64Local     = netip.MustParsePrefix("64:ff9b:1::/48") // RFC 8215 local NAT64
	teredoPrefix   = netip.MustParsePrefix("2001::/32")      // RFC 4380 Teredo
	ipv4Compat     = netip.MustParsePrefix("::/96")          // RFC 4291 §2.5.5.1 deprecated
)

// isPublicAddr returns true only for globally routable unicast addresses.
func isPublicAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	// Unmap IPv4-mapped IPv6 (::ffff:x.x.x.x) so all subsequent checks
	// operate on the canonical IPv4 form. Without this, IPv4 prefix checks
	// (e.g. sharedAddrSpace) would miss mapped addresses.
	addr = addr.Unmap()
	if isStdlibBlockedAddr(addr) || isBaseBlockedAddr(addr) || isNonRoutableRange(addr) {
		return false
	}

	return embeddedIPv4IsPublic(addr)
}

// isStdlibBlockedAddr reports whether addr falls in a range the netip stdlib
// predicates already classify as non-global: loopback, private (RFC 1918 /
// RFC 4193), link-local unicast, multicast, or unspecified. addr must already
// be unmapped (callers guarantee this via isPublicAddr).
func isStdlibBlockedAddr(addr netip.Addr) bool {
	return addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified()
}

// isBaseBlockedAddr reports whether addr is in the RFC 6598 CGNAT shared
// space, the RFC 6890 "this host" 0.0.0.0/8 net, or the RFC 1112 reserved
// 240.0.0.0/4 former Class E range. addr must already be unmapped (callers
// guarantee this via isPublicAddr).
func isBaseBlockedAddr(addr netip.Addr) bool {
	return sharedAddrSpace.Contains(addr) ||
		thisHostNet.Contains(addr) ||
		reserved240.Contains(addr)
}

// isNonRoutableRange checks documentation/benchmarking/discard ranges.
// addr must already be unmapped (callers guarantee this via isPublicAddr).
func isNonRoutableRange(addr netip.Addr) bool {
	if addr.Is4() {
		return isNonRoutableV4(addr)
	}
	if addr.Is6() {
		return isNonRoutableV6(addr)
	}
	return false
}

// isNonRoutableV4 reports whether addr is in an IPv4 documentation,
// benchmarking, IETF-protocol-assignment, or deprecated 6to4-relay range.
func isNonRoutableV4(addr netip.Addr) bool {
	return ietfProtoAssign.Contains(addr) ||
		testNet1.Contains(addr) ||
		testNet2.Contains(addr) ||
		testNet3.Contains(addr) ||
		benchmarking4.Contains(addr) ||
		sixToFourRelay.Contains(addr)
}

// isNonRoutableV6 reports whether addr is in an IPv6 discard, benchmarking,
// documentation, SRv6-SID, deprecated site-local, or local-NAT64 range.
//
// nat64Local (RFC 8215 64:ff9b:1::/48) is blocked outright: its RFC 6052 /48
// IPv4-embedding offset differs from the well-known /96, so extracting bytes
// 12-15 would risk an SSRF bypass.
func isNonRoutableV6(addr netip.Addr) bool {
	return discardOnly.Contains(addr) ||
		benchmarking6.Contains(addr) ||
		documentation.Contains(addr) ||
		doc6New.Contains(addr) ||
		srv6SIDs.Contains(addr) ||
		siteLocal.Contains(addr) ||
		nat64Local.Contains(addr)
}

// embeddedIPv4IsPublic validates IPv4 addresses embedded in IPv6 transition
// mechanism wrappers (6to4, NAT64, Teredo, IPv4-compatible). For each wrapper
// whose prefix contains addr, the embedded IPv4 is extracted and re-validated
// through isPublicAddr; a wrapper whose prefix does not match contributes no
// constraint. Byte extraction is cheap and pure, so it is done unconditionally
// and the result is consulted only when the wrapper is active.
func embeddedIPv4IsPublic(addr netip.Addr) bool {
	b := addr.As16()
	// RFC 3056: 2002:V4ADDR::/48 -- 32-bit IPv4 is bytes 2-5 (after 0x2002).
	if !embeddedAddrIsPublic(sixToFour.Contains(addr), netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})) {
		return false
	}
	// RFC 6052 sec 2.2: for the /96 well-known prefix IPv4 is the last 32 bits, bytes 12-15.
	if !embeddedAddrIsPublic(nat64Wellknown.Contains(addr), netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})) {
		return false
	}
	// RFC 4380 sec 4: bytes 4-7 = Teredo server IPv4; bytes 12-15 = client IPv4
	// stored bitwise-inverted (see teredoClientIPv4). Both embedded IPv4s must
	// be public for the Teredo address to be treated as public.
	if teredoPrefix.Contains(addr) && (!isPublicAddr(teredoClientIPv4(b)) || !isPublicAddr(teredoServerIPv4(b))) {
		return false
	}
	// RFC 4291 sec 2.5.5.1: deprecated IPv4-compatible ::a.b.c.d -- IPv4 is bytes 12-15.
	// IsUnspecified guard excludes :: (all-zeros).
	return embeddedAddrIsPublic(ipv4Compat.Contains(addr) && !addr.IsUnspecified(), netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}))
}

// embeddedAddrIsPublic reports whether an embedded-IPv4 constraint is
// satisfied: when the wrapper prefix is not active the constraint holds
// vacuously; otherwise the embedded addr must itself be public.
func embeddedAddrIsPublic(active bool, addr netip.Addr) bool {
	return !active || isPublicAddr(addr)
}

// teredoClientIPv4 extracts the Teredo client IPv4 (RFC 4380 sec 4, bytes
// 12-15). It is stored bitwise-inverted (XOR 0xffffffff / ^0xFF per byte) so it
// is obscured in the packet header. The inversion is load-bearing: without it
// an attacker could encode an internal client IP as its bitwise inverse and
// pass the check.
func teredoClientIPv4(b [16]byte) netip.Addr {
	return netip.AddrFrom4([4]byte{b[12] ^ 0xFF, b[13] ^ 0xFF, b[14] ^ 0xFF, b[15] ^ 0xFF})
}

// teredoServerIPv4 extracts the Teredo server IPv4 (RFC 4380 sec 4, bytes 4-7).
func teredoServerIPv4(b [16]byte) netip.Addr {
	return netip.AddrFrom4([4]byte{b[4], b[5], b[6], b[7]})
}

// SafeRedirectPolicy returns an http.Client CheckRedirect function that
// validates each redirect target URL against SSRF rules (HTTPS-only).
// For custom schemes, use [URLPolicy.RedirectPolicy].
func SafeRedirectPolicy(
	next func(req *http.Request, via []*http.Request) error,
) func(req *http.Request, via []*http.Request) error {
	return URLPolicy{}.RedirectPolicy(next)
}

// RedirectPolicy returns an http.Client CheckRedirect function that validates
// each redirect target URL against this policy's allowed schemes and the SSRF
// host rules. next, if non-nil, is called after validation passes, so callers
// can chain their own redirect logic; when next answers nil the hop is
// validated again, since next may rewrite req.URL, and a refusal then is the
// same [*Error] the first check gives. next's own error is returned as it is.
// Every hop it follows is sent without a Referer header, deleted after next.
func (p URLPolicy) RedirectPolicy(
	next func(req *http.Request, via []*http.Request) error,
) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if err := p.judgeRedirect(req, via); err != nil {
			return err
		}
		if next != nil {
			if err := next(req, via); err != nil {
				return err
			}
			if err := p.judgeRedirect(req, via); err != nil {
				return err
			}
		}
		// net/http set Referer before calling CheckRedirect (net/http/client.go,
		// Client.do).
		req.Header.Del("Referer")
		return nil
	}
}

// judgeRedirect caps hops and validates req's target, logging a refusal.
func (p URLPolicy) judgeRedirect(req *http.Request, via []*http.Request) error {
	ctx := req.Context()
	if len(via) >= maxRedirects {
		orDefault(p.logger).Log(ctx, slog.LevelWarn, "ssrf redirect blocked",
			"reason", "too_many_redirects", "hops", len(via))
		return ssrfErr(KindTooManyRedirects, "", fmt.Sprintf("stopped after %d redirects", maxRedirects), nil)
	}
	if req.URL == nil {
		orDefault(p.logger).Log(ctx, slog.LevelWarn, "ssrf redirect blocked", "reason", reasonLabel(KindInvalidURL))
		return ssrfErr(KindInvalidURL, "", "redirect blocked (SSRF): no URL", nil)
	}
	if verr := classifyURL(req.URL, p.allowedSchemes); verr != nil {
		orDefault(p.logger).Log(ctx, slog.LevelWarn, "ssrf redirect blocked", "reason", reasonLabel(verr.Kind))
		return refusedURL("redirect", req.URL, verr)
	}
	return nil
}

// refusedURL is verr, the verdict [classifyURL] gave u, as the refusal of the
// named stage ("redirect" or "request"). It keeps verr's Kind, so a caller's
// errors.As sees the real reason rather than a blanket value.
func refusedURL(stage string, u *url.URL, verr *Error) *Error {
	e := ssrfErr(verr.Kind, u.Hostname(), stage+" blocked (SSRF): "+verr.Msg, verr)
	e.value = verr.value
	return e
}

// urlJudge is the check [WithURLPolicy] installs, registered as the
// Transport's "http" and "https" protocol and set as its Proxy. RoundTrip asks
// a registered protocol first, before the HTTP/2 cached-connection lookup
// (net/http/transport.go, alternateRoundTripper), so a request that reuses an
// HTTP/2 connection is judged too; Proxy covers what skips it, an HTTP/1-only
// https request and [http.Transport.NewClientConn].
type urlJudge struct {
	logger *slog.Logger
	policy URLPolicy
}

// RoundTrip refuses a request the policy refuses and hands any other back to
// the Transport with [http.ErrSkipAltProtocol].
func (j *urlJudge) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := j.refuse(req); err != nil {
		return nil, err
	}
	return nil, http.ErrSkipAltProtocol
}

// refuse judges req and closes the body of a refused one, since the Transport
// returns the refusal as it is and a RoundTripper must close the body.
func (j *urlJudge) refuse(req *http.Request) error {
	err := j.judge(req)
	if err != nil && req.Body != nil {
		_ = req.Body.Close()
	}
	return err
}

// proxy names no proxy: a WithProxy choice is made in the dial.
func (j *urlJudge) proxy(req *http.Request) (*url.URL, error) {
	return nil, j.judge(req)
}

func (j *urlJudge) judge(req *http.Request) error {
	if verr := classifyURL(req.URL, j.policy.allowedSchemes); verr != nil {
		orDefault(j.logger).Log(req.Context(), slog.LevelWarn, "ssrf request blocked", "reason", reasonLabel(verr.Kind))
		return refusedURL("request", req.URL, verr)
	}
	return nil
}

// checkAllowedPort verifies portStr is one of the permitted ports. stage
// ("control" or "dial") selects the log/message context so both validation
// layers share one definition while keeping their distinct diagnostics.
// Returns a KindBadPort error on an unparseable or disallowed port.
//
// There is no permissive path: an empty or nil set refuses everything rather
// than allowing everything, so a construction bug fails closed. That is why
// an unparseable port needs no special case — it never reaches a lookup that
// might have been switched off.
func checkAllowedPort(ctx context.Context, allowedPorts map[uint16]struct{}, logger *slog.Logger, host, portStr, stage string) error {
	p, parseErr := strconv.ParseUint(portStr, 10, 16)
	if parseErr != nil {
		orDefault(logger).Log(ctx, slog.LevelWarn, "ssrf "+stage+" blocked", "reason", "bad_port")
		return ssrfErr(KindBadPort, host, "SSRF "+stage+": invalid port", parseErr).withValue(portStr)
	}
	if _, ok := allowedPorts[uint16(p)]; !ok {
		orDefault(logger).Log(ctx, slog.LevelWarn, "ssrf "+stage+" blocked", "reason", "port_not_allowed")
		return ssrfErr(KindBadPort, host, "SSRF "+stage+": port is not allowed", nil).withValue(portStr)
	}
	return nil
}

// safeControl returns a net.Dialer ControlContext function that validates the
// connected IP after DNS resolution and before the handshake, closing the DNS
// rebinding window. A policy rejection reports denyKind (default
// KindNonPublicIP; SafeTransport passes KindPolicyDenied under a custom
// WithAddressPolicy); structural rejections always report KindNonPublicIP.
func safeControl(policy AddressPolicy, allowedPorts map[uint16]struct{}, logger *slog.Logger, denyKind ...ErrorKind) func(ctx context.Context, network, address string, c syscall.RawConn) error {
	policyDenyKind := KindNonPublicIP
	if len(denyKind) > 0 {
		policyDenyKind = denyKind[0]
	}
	return func(ctx context.Context, network, address string, _ syscall.RawConn) error {
		if network != "tcp4" && network != "tcp6" {
			// The network is not logged: SafeDialContext is exported, so the
			// argument is the caller's, and Go hands the hook the UDP variants of
			// a network too (net/dial.go:206-215,303-317).
			orDefault(logger).Log(ctx, slog.LevelWarn, "ssrf control blocked", "reason", "disallowed_network")
			return ssrfErr(KindNonPublicIP, "", "SSRF control: disallowed network", nil).withValue(network)
		}

		host, portStr, err := net.SplitHostPort(address)
		if err != nil {
			orDefault(logger).Log(ctx, slog.LevelWarn, "ssrf control blocked", "reason", "invalid_address")
			return ssrfErr(KindInvalidURL, "", "SSRF control: invalid address", err).withValue(address)
		}

		// Validate port at dial time.
		if err := checkAllowedPort(ctx, allowedPorts, logger, host, portStr, "control"); err != nil {
			return err
		}

		// Validate IP at dial time (defense-in-depth).
		addr, parseErr := netip.ParseAddr(host)
		if parseErr != nil {
			orDefault(logger).Log(ctx, slog.LevelWarn, "ssrf control blocked", "reason", "unparseable_ip")
			return ssrfErr(KindNonPublicIP, host, "SSRF control: cannot parse IP", parseErr)
		}
		if addr.Zone() != "" {
			orDefault(logger).Log(ctx, slog.LevelWarn, "ssrf control blocked", "reason", "zoned_or_invalid_ip")
			return ssrfErr(KindNonPublicIP, host, "SSRF control: IP is zoned", nil).withValue(addr.String())
		}
		addr = addr.Unmap()
		if !policy(addr) {
			orDefault(logger).Log(ctx, slog.LevelWarn, "ssrf control blocked", "reason", reasonLabel(policyDenyKind))
			return ssrfErr(policyDenyKind, host, "SSRF control: IP is not public", nil).withValue(addr.String())
		}
		return nil
	}
}

// safeDialContext returns a DialContext function that resolves DNS and
// validates all resolved IPs against the given policy before connecting.
// The dialer also has a ControlContext hook for defense-in-depth validation.
//
// denyKind is an optional override for the ErrorKind emitted when policy
// rejects a resolved IP; it defaults to KindNonPublicIP and is forwarded to
// safeControl so both validation layers report the same kind. SafeTransport
// passes KindPolicyDenied when a custom WithAddressPolicy is in effect.
func safeDialContext(dialer *net.Dialer, policy AddressPolicy, resolver Resolver, allowedPorts map[uint16]struct{}, logger *slog.Logger, denyKind ...ErrorKind) func(ctx context.Context, network, addr string) (net.Conn, error) {
	policyDenyKind := KindNonPublicIP
	if len(denyKind) > 0 {
		policyDenyKind = denyKind[0]
	}
	// Clone the caller-supplied dialer so installing the SSRF hook never mutates
	// a *net.Dialer the caller passed via WithDialer (and may share across
	// transports with differing policy/port configs). Setting ControlContext
	// replaces the caller's, and net.Dialer ignores Control once it is set.
	d := *dialer
	d.Control = nil
	d.ControlContext = safeControl(policy, allowedPorts, logger, policyDenyKind)
	dialer = &d

	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			orDefault(logger).Log(ctx, slog.LevelWarn, "ssrf dial blocked", "reason", "invalid_address")
			return nil, ssrfErr(KindInvalidURL, "", "SSRF dial: invalid address", err).withValue(addr)
		}

		// Validate port at resolve time (fail fast).
		if portErr := checkAllowedPort(ctx, allowedPorts, logger, host, port, "dial"); portErr != nil {
			return nil, portErr
		}

		safe, err := resolveAndValidate(ctx, resolver, policy, logger, host, policyDenyKind)
		if err != nil {
			return nil, err
		}
		return dialValidatedIPs(ctx, dialer, logger, network, port, safe)
	}
}

// resolveAndValidate resolves host with a bounded DNS timeout, then unmaps and
// policy-validates EVERY returned IP, failing closed on the first non-public
// one. It returns a freshly allocated slice (never aliasing the resolver's
// cached return value) so the caller can cap dial attempts without affecting
// which IPs are validated. A failed lookup is not a refusal: it carries no
// "SSRF" prefix and logs at Debug, since the caller receives it unchanged.
func resolveAndValidate(ctx context.Context, resolver Resolver, policy AddressPolicy, logger *slog.Logger, host string, policyDenyKind ErrorKind) ([]netip.Addr, error) {
	dnsCtx, cancel := context.WithTimeout(ctx, dnsLookupTimeout)
	ips, err := resolver.LookupNetIP(dnsCtx, "ip", host)
	cancel()
	if err != nil {
		orDefault(logger).Log(ctx, slog.LevelDebug, "ssrf dial failed", "reason", "dns_failed")
		return nil, ssrfErr(KindDNSFailed, host, "dial: DNS lookup failed", err)
	}
	if len(ips) == 0 {
		orDefault(logger).Log(ctx, slog.LevelDebug, "ssrf dial failed", "reason", "no_ips_resolved")
		// net.Resolver answers a name with no address as this not-found
		// *net.DNSError, so a caller's errors.As sees one DNS verdict for both.
		notFound := &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		return nil, ssrfErr(KindDNSFailed, host, "dial: no IPs resolved", notFound)
	}

	// Copy the slice so we never mutate the resolver's cached return value.
	safe := make([]netip.Addr, len(ips))
	for i := range ips {
		// A zone drops out of every Prefix.Contains match, so it is refused
		// before the policy, which would judge the address without it.
		if !ips[i].IsValid() || ips[i].Zone() != "" {
			orDefault(logger).Log(ctx, slog.LevelWarn, "ssrf dial blocked", "reason", "zoned_or_invalid_ip")
			return nil, ssrfErr(KindNonPublicIP, host, "SSRF dial: resolved IP is zoned or invalid", nil).withValue(ips[i].String())
		}
		safe[i] = ips[i].Unmap()
		if !policy(safe[i]) {
			orDefault(logger).Log(ctx, slog.LevelWarn, "ssrf dial blocked", "reason", reasonLabel(policyDenyKind))
			return nil, ssrfErr(policyDenyKind, host, "SSRF dial: resolved IP is not public", nil).withValue(safe[i].String())
		}
	}
	return safe, nil
}

// dialValidatedIPs connects to the already-validated addresses in safe, capping
// the number of dial ATTEMPTS at maxDialIPs to bound total dial time against an
// attacker-controlled resolver returning many policy-passing-but-blackholed
// IPs. The cap never gates validation (every address in safe was already
// policy-checked); it only limits how many are dialed.
func dialValidatedIPs(ctx context.Context, dialer *net.Dialer, logger *slog.Logger, network, port string, safe []netip.Addr) (net.Conn, error) {
	// maxDialIPs is applied ONLY here, after resolveAndValidate validated every
	// resolved IP and failed closed on the first non-public one. Do NOT hoist
	// this truncation into validation to skip validating IPs we won't dial: a
	// resolver returning a few public IPs followed by internal ones would then
	// succeed. The cap bounds dial *attempts* among the already-validated set;
	// it must never gate which IPs get validated.
	dialList := capDialList(ctx, logger, safe)
	deadline := dialDeadline(ctx, dialer)
	var lastErr error
	for i, ip := range dialList {
		if ctx.Err() != nil {
			return nil, dialAborted(ctx, logger)
		}
		addrCtx, cancel := addrContext(ctx, deadline, len(dialList)-i)
		conn, dialErr := dialer.DialContext(addrCtx, network, net.JoinHostPort(ip.String(), port))
		cancel()
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	orDefault(logger).Log(ctx, slog.LevelDebug, "ssrf dial failed", "reason", "all_addresses_failed", "ips_tried", len(dialList))
	return nil, &dialError{msg: fmt.Sprintf("dial: all %d addresses failed", len(dialList)), cause: holdCause(lastErr)}
}

// capDialList returns the first maxDialIPs addresses of ips, logging the cut.
func capDialList(ctx context.Context, logger *slog.Logger, ips []netip.Addr) []netip.Addr {
	if len(ips) > maxDialIPs {
		orDefault(logger).Log(ctx, slog.LevelWarn, "ssrf dial capped", "resolved", len(ips), "dialing", maxDialIPs)
		return ips[:maxDialIPs]
	}
	return ips
}

// minAddrBudget is the least time one of several addresses gets, net.Dialer's
// own floor (net/dial.go partialDeadline).
const minAddrBudget = 2 * time.Second

// dialDeadline is when a dial with d under ctx ends, as net.Dialer computes
// it: the earliest of d.Timeout from now, ctx's deadline and d.Deadline.
func dialDeadline(ctx context.Context, d *net.Dialer) time.Time {
	var deadline time.Time
	if d.Timeout != 0 {
		deadline = time.Now().Add(d.Timeout)
	}
	for _, t := range []time.Time{d.Deadline, contextDeadline(ctx)} {
		if !t.IsZero() && (deadline.IsZero() || t.Before(deadline)) {
			deadline = t
		}
	}
	return deadline
}

func contextDeadline(ctx context.Context) time.Time {
	d, _ := ctx.Deadline()
	return d
}

// addrContext bounds the attempt at the first of left remaining addresses as
// net.Dialer does: the time to deadline divided by left, at least
// minAddrBudget, so a blackholed first address leaves time for the next. A
// zero deadline leaves ctx as it is.
func addrContext(ctx context.Context, deadline time.Time, left int) (context.Context, context.CancelFunc) {
	if deadline.IsZero() {
		return ctx, func() {}
	}
	remaining := time.Until(deadline)
	budget := remaining / time.Duration(left)
	if budget < minAddrBudget {
		budget = min(minAddrBudget, remaining)
	}
	return context.WithTimeout(ctx, budget)
}

// dialAborted is the error for a dial whose context ended before a
// connection.
func dialAborted(ctx context.Context, logger *slog.Logger) error {
	orDefault(logger).Log(ctx, slog.LevelDebug, "ssrf dial aborted", "reason", "context_cancelled")
	return &dialError{msg: "dial: context done before a connection", cause: holdCause(ctx.Err())}
}

// dialError is a connection failure after every check passed, so it is not an
// *Error: nothing was refused. Its message is fixed text, since the cause names
// the resolved address or the peer's certificate, and the cause stays
// reachable through Unwrap, boxed as an *Error's is.
type dialError struct {
	cause *causeHolder
	msg   string
}

func (e *dialError) Error() string { return e.msg }
func (e *dialError) Unwrap() error { return e.cause.unwrap() }

// Timeout reports whether the cause is a timeout. url.Error.Timeout asserts
// its direct cause, so without it a timed-out dial reads as no timeout.
func (e *dialError) Timeout() bool {
	ne, ok := errors.AsType[net.Error](e.cause.unwrap())
	return ok && ne.Timeout()
}

// refuseProtocols refuses a dial while tr's Protocols enable unencrypted
// HTTP/2 without HTTP/1: net/http's h2 pool then keys connections by host and
// port alone (net/http/internal/http2 authorityAddr), so an https request
// could reuse a plaintext connection dialed for http.
func refuseProtocols(ctx context.Context, tr *http.Transport, logger *slog.Logger) error {
	if pr := tr.Protocols; pr != nil && pr.UnencryptedHTTP2() && !pr.HTTP1() {
		orDefault(logger).Log(ctx, slog.LevelWarn, "ssrf dial blocked", "reason", reasonLabel(KindProtocolsRefused))
		return ssrfErr(KindProtocolsRefused, "", "SSRF dial: unencrypted HTTP/2 without HTTP/1 is refused", nil)
	}
	return nil
}

// SafeTransport returns an *http.Transport hardened against SSRF and DNS
// rebinding; set a proxy with [WithProxy], since Proxy and the registered
// "http" and "https" protocols hold the [WithURLPolicy] check. Its dials read
// its Protocols and, under WithProxy, TLS fields, and a Clone skips the check
// on a reused HTTP/2 connection: call SafeTransport again. Its HTTP2 PING
// closes a silent connection 13 s after its last frame, before the 15 s header
// timeout, so a request whose deadline is above 13 s fails fast and a retry
// dials anew. Lowering ResponseHeaderTimeout means lowering HTTP2's timeouts.
func SafeTransport(opts ...TransportOption) *http.Transport {
	tr, j := safeTransport(opts)
	if j != nil {
		// Registered before first use: the HTTP/2 setup that runs then
		// leaves an existing "https" protocol in place and still enables h2
		// (net/http/http2.go, configureHTTP2), which the h2 reuse test pins.
		tr.RegisterProtocol("https", j)
		tr.RegisterProtocol("http", j)
		tr.Proxy = j.proxy
	}
	return tr
}

// SafeRoundTripper returns [SafeTransport]'s transport behind the
// [WithURLPolicy] check, which then judges every request's URL before net/http
// dispatches it, so a scheme the policy does not allow is refused whatever the
// transport could carry. The transport behind the check cannot be reached to
// change or clone it. Without WithURLPolicy it returns SafeTransport's.
func SafeRoundTripper(opts ...TransportOption) http.RoundTripper {
	tr, j := safeTransport(opts)
	if j == nil {
		return tr
	}
	return guarded{j: j, tr: tr}
}

// guarded is [SafeRoundTripper]'s check in front of a transport holding none.
type guarded struct {
	j  *urlJudge
	tr *http.Transport
}

func (g guarded) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := g.j.refuse(req); err != nil {
		return nil, err
	}
	return g.tr.RoundTrip(req)
}

// CloseIdleConnections lets [http.Client.CloseIdleConnections] reach the transport.
func (g guarded) CloseIdleConnections() {
	g.tr.CloseIdleConnections()
}

// safeTransport builds SafeTransport's transport without the URL check and
// returns the check [WithURLPolicy] asks for, nil without it.
func safeTransport(opts []TransportOption) (*http.Transport, *urlJudge) {
	cfg := transportConfig{
		policy: isPublicAddr,
		dialer: &net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		},
		resolver:     net.DefaultResolver,
		allowedPorts: map[uint16]struct{}{443: {}},
	}
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	// A custom WithAddressPolicy denial reports KindPolicyDenied (the
	// documented "custom policy rejected the IP" kind); the default
	// isPublicAddr policy keeps reporting KindNonPublicIP.
	denyKind := KindNonPublicIP
	if cfg.policyIsCustom {
		denyKind = KindPolicyDenied
	}
	dial := safeDialContext(cfg.dialer, cfg.policy, cfg.resolver, cfg.allowedPorts, cfg.logger, denyKind)
	tr := &http.Transport{
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
		ExpectContinueTimeout: 1 * time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   4,
		ForceAttemptHTTP2:     true,
		HTTP2: &http.HTTP2Config{
			SendPingTimeout: h2SendPingTimeout,
			PingTimeout:     h2PingTimeout,
		},
	}
	logger := cfg.logger
	var j *urlJudge
	if cfg.urlPolicy != nil {
		j = &urlJudge{logger: logger, policy: *cfg.urlPolicy}
	}
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if err := refuseProtocols(ctx, tr, logger); err != nil {
			return nil, err
		}
		return dial(ctx, network, addr)
	}
	if cfg.proxy != nil {
		pd := &proxyDialer{
			fn: cfg.proxy, direct: dial, tls: cfg.proxyTLS, dialer: *cfg.dialer, resolver: cfg.resolver,
			policy: cfg.policy, allowedPorts: cfg.allowedPorts, logger: cfg.logger, tr: tr,
			fixedHosts: cfg.fixedHosts, fixedInvalid: cfg.fixedHostsInvalid, denyKind: denyKind,
		}
		tr.DialContext, tr.DialTLSContext = pd.dialHTTP, pd.dialTLS
	}
	return tr, j
}
