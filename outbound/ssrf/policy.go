package ssrf

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/cplieger/go/core/link"
	"github.com/cplieger/go/outbound/internal/proxyrule"
)

// maxRedirects is the number of requests after which a redirect policy stops,
// as net/http's own does: it follows nine redirects.
const maxRedirects = 10

const schemeHTTPS = "https"

// ErrorKind names the rule that refused a URL or an address. Its String is the
// "reason" of the log line.
type ErrorKind int

const (
	// KindInvalidURL means the URL or the dialed address does not parse.
	KindInvalidURL ErrorKind = iota + 1
	// KindBadScheme means the policy does not allow the URL's scheme.
	KindBadScheme
	// KindEmptyHost means the URL names no host.
	KindEmptyHost
	// KindLocalhost means the host is localhost.
	KindLocalhost
	// KindBareHostname means the host is a name without a dot, such as
	// "internal".
	KindBareHostname
	// KindNonPublicIP means the address is not on the public internet.
	KindNonPublicIP
	// KindDNSFailed means the name did not resolve. Nothing was refused.
	KindDNSFailed
	// KindPolicyDenied means the app's own [WithAddressPolicy] refused the
	// address.
	KindPolicyDenied
	// KindBadPort means the port is not an allowed one.
	KindBadPort
	// KindTooManyRedirects means the chain of redirects got too long.
	KindTooManyRedirects
	// KindInvalidHost means the host is neither an IP address nor a DNS name in
	// ASCII, or is an address with a zone.
	KindInvalidHost
)

var kindNames = [...]string{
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
}

// String returns the kind's snake_case name, "blocked" for a value outside the
// constants.
func (k ErrorKind) String() string {
	if k >= KindInvalidURL && int(k) < len(kindNames) {
		return kindNames[k]
	}
	return "blocked"
}

// Error is a refused URL or address, or a name that did not resolve. Its text
// is fixed and never holds the host, the address or the words of the cause,
// which a stranger may have written. Unwrap gives the cause.
type Error struct {
	cause error
	Msg   string
	Kind  ErrorKind
}

// NewError builds an *Error, for a test that needs one or a resolver or
// transport of your own that refuses.
func NewError(kind ErrorKind, msg string, cause error) *Error {
	return &Error{Kind: kind, Msg: msg, cause: cause}
}

func (e *Error) Error() string { return e.Msg }

func (e *Error) Unwrap() error { return e.cause }

// LogSafe marks an error whose text holds nothing a stranger wrote.
func (*Error) LogSafe() {}

// checkHost says why host, as it is written, is no public host, nil when it is
// one: a public IP address, or a DNS name of two labels or more. A name is
// taken only when every byte of it may stand in a DNS name. Anything else could
// become another host later: UTS-46 deletes a zero-width space and turns a wide
// digit into an ASCII one, so "169.254.169.254" with one of them inside is the
// cloud's metadata address to some resolvers.
func checkHost(host string) *Error {
	host = strings.TrimSuffix(strings.Trim(host, " \t\n\v\f\r"), ".")
	switch {
	case host == "":
		return NewError(KindEmptyHost, "URL has empty host", nil)
	case link.SameHost(host, "localhost"):
		return NewError(KindLocalhost, "URL points to localhost", nil)
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		switch {
		case addr.Zone() != "":
			return NewError(KindInvalidHost, "URL host carries a zone identifier", nil)
		case !IsPublicAddr(addr):
			return NewError(KindNonPublicIP, "URL points to non-public IP", nil)
		}
		return nil
	}
	return checkName(host)
}

func checkName(name string) *Error {
	switch {
	case !proxyrule.ValidName(name):
		return NewError(KindInvalidHost, "URL host is not a DNS name in ASCII", nil)
	case !strings.Contains(name, "."):
		return NewError(KindBareHostname, "URL points to bare hostname", nil)
	case proxyrule.EndsInNumber(name):
		// "127.1", "0x7f.0.0.1", "0177.0.0.1": the C library reads an address.
		return NewError(KindNonPublicIP, "URL host is a non-canonical IP encoding", nil)
	}
	return nil
}

// IsPublicHost reports whether host, as it is written, is a public IP address
// or a dotted name other than localhost. It makes no lookup: a name that
// resolves to a private address passes, and only [SafeTransport] stops it.
func IsPublicHost(host string) bool { return checkHost(host) == nil }

// URLPolicy checks URLs by scheme and host, as they are written. The zero value
// allows https only. It makes no lookup, so use it with [SafeTransport].
type URLPolicy struct {
	logger  *slog.Logger
	schemes []string
}

// NewURLPolicy returns a policy that allows the given schemes, in any case. An
// empty one is skipped, or "//host/" would pass; with none left the policy
// allows https only.
func NewURLPolicy(schemes ...string) URLPolicy {
	return URLPolicy{schemes: slices.DeleteFunc(slices.Clone(schemes), func(s string) bool { return s == "" })}
}

// WithLogger returns a copy of p whose redirect policy logs its refusals to l,
// so a line can name the peer. A nil l changes nothing.
func (p URLPolicy) WithLogger(l *slog.Logger) URLPolicy {
	if l != nil {
		p.logger = l
	}
	return p
}

// Validate refuses raw with an *[Error] unless its scheme is allowed and its
// host is a public IP address or a dotted name other than localhost.
func (p URLPolicy) Validate(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return NewError(KindInvalidURL, "invalid URL", err)
	}
	if refused := p.check(u); refused != nil {
		return refused
	}
	return nil
}

func (p URLPolicy) check(u *url.URL) *Error {
	if u == nil {
		return NewError(KindInvalidURL, "no URL", nil)
	}
	allowed := p.schemes
	if len(allowed) == 0 {
		allowed = []string{schemeHTTPS}
	}
	if !slices.ContainsFunc(allowed, func(s string) bool { return link.SameHost(s, u.Scheme) }) {
		return NewError(KindBadScheme, "URL scheme is not allowed", nil)
	}
	return checkHost(u.Hostname())
}

// SafeRedirectPolicy is the zero [URLPolicy]'s RedirectPolicy: it follows a
// redirect to a public https host only.
func SafeRedirectPolicy(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return URLPolicy{}.RedirectPolicy(next)
}

// RedirectPolicy returns an http.Client CheckRedirect that refuses a hop p does
// not allow, and the tenth hop, with an *[Error]. next, when not nil, runs on
// each allowed hop; it may rewrite req.URL, so the hop is checked again after
// it. A followed hop carries no Referer, whose path and query can hold a key.
//
// It decides where a request goes, not what it carries: net/http sends a header
// of your own, such as X-Api-Key, on to any host a redirect names. A client
// with such a header passes a next that keeps to one origin.
func (p URLPolicy) RedirectPolicy(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return refuse(req.Context(), p.logger, "redirect", NewError(KindTooManyRedirects, fmt.Sprintf("stopped after %d redirects", maxRedirects), nil))
		}
		if err := p.judge(req, p.logger, "redirect"); err != nil {
			return err
		}
		if next != nil {
			if err := next(req, via); err != nil {
				return err
			}
			if err := p.judge(req, p.logger, "redirect"); err != nil {
				return err
			}
		}
		req.Header.Del("Referer")
		return nil
	}
}

// judge refuses req by its URL; stage is "redirect" or "request".
func (p URLPolicy) judge(req *http.Request, logger *slog.Logger, stage string) error {
	if refused := p.check(req.URL); refused != nil {
		refused.Msg = stage + " blocked (SSRF): " + refused.Msg
		return refuse(req.Context(), logger, stage, refused)
	}
	return nil
}

// refuse logs a refusal and returns it.
func refuse(ctx context.Context, logger *slog.Logger, stage string, e *Error) error {
	orDefault(logger).WarnContext(ctx, "ssrf "+stage+" blocked", "reason", e.Kind.String())
	return e
}

// orDefault is l, or the default logger of this moment.
func orDefault(l *slog.Logger) *slog.Logger {
	if l != nil {
		return l
	}
	return slog.Default()
}
