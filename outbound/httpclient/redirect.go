package httpclient

import (
	"net/http"
	"net/netip"
	"net/url"
	"slices"

	"github.com/cplieger/go/core/urlform"
)

// maxRedirects is how many redirects of one request a policy follows.
const maxRedirects = 5

// RedirectReason names the rule that refused a redirect.
type RedirectReason int

const (
	// RedirectOtherOrigin means the target is none the policy allows.
	RedirectOtherOrigin RedirectReason = iota + 1
	// RedirectDowngrade means the redirect leads from https to http.
	RedirectDowngrade
	// RedirectTooMany means it was the sixth.
	RedirectTooMany
)

// RedirectRefusedError is a redirect a policy did not follow. http.Client returns
// it in a *url.Error. It does not keep the target, which the server chose.
type RedirectRefusedError struct{ Reason RedirectReason }

func (e *RedirectRefusedError) Error() string {
	switch e.Reason {
	case RedirectDowngrade:
		return "refusing scheme downgrade"
	case RedirectTooMany:
		return "too many redirects"
	}
	return "refusing redirect to a target not allowed"
}

type redirectRules struct {
	next           func(*http.Request, []*http.Request) error
	hosts          []string
	sameHost       bool
	sameOrigin     bool
	preserveMethod bool
}

// RedirectOption allows or limits what a [RedirectPolicy] follows.
type RedirectOption func(*redirectRules)

// WithAllowedHosts allows redirects to these hosts, on any port.
func WithAllowedHosts(hosts ...string) RedirectOption {
	return func(r *redirectRules) {
		r.hosts = nil
		for _, h := range hosts {
			r.hosts = append(r.hosts, sameSpelling(h))
		}
	}
}

// WithSameOrigin allows redirects within the scheme, host and port of the first
// request. Its host is then allowed at that origin alone, [WithAllowedHosts] or
// not: another port can be another service.
func WithSameOrigin(same bool) RedirectOption {
	return func(r *redirectRules) { r.sameOrigin = same }
}

// WithPreserveMethod does not follow a redirect that turns the first request's
// method into a GET, as a 301, 302 or 303 does with a POST. The client then
// returns the redirect itself without an error; [CheckStatus] makes it one.
func WithPreserveMethod(preserve bool) RedirectOption {
	return func(r *redirectRules) { r.preserveMethod = preserve }
}

// WithNext runs next on each redirect the policy allows. next may rewrite
// req.URL, so the policy judges the redirect again after it.
func WithNext(next func(req *http.Request, via []*http.Request) error) RedirectOption {
	return func(r *redirectRules) { r.next = next }
}

// RedirectPolicy returns an http.Client CheckRedirect that follows a redirect
// only where an option allows it, at most five of them, and never from https to
// http. A refusal is a *[RedirectRefusedError]. A followed redirect carries no
// Referer, whose path and query can hold a key.
func RedirectPolicy(opts ...RedirectOption) func(*http.Request, []*http.Request) error {
	r := &redirectRules{}
	for _, o := range opts {
		if o != nil {
			o(r)
		}
	}
	return r.check
}

var defaultPolicy = (&redirectRules{sameHost: true}).check

// DefaultRedirectPolicy follows redirects within the first request's host, on any
// port, and from http to https there. Its other rules are [RedirectPolicy]'s.
func DefaultRedirectPolicy(req *http.Request, via []*http.Request) error {
	return defaultPolicy(req, via)
}

// RefuseAllRedirects follows no redirect: the client returns it as the response,
// without an error, and [CheckStatus] makes it one. It is the policy for a client
// with a key in a header of its own and an API that never redirects.
func RefuseAllRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (r *redirectRules) check(req *http.Request, via []*http.Request) error {
	if err := r.judge(req, via); err != nil {
		return err
	}
	if r.next != nil {
		if err := r.next(req, via); err != nil {
			return err
		}
		if err := r.judge(req, via); err != nil {
			return err
		}
	}
	req.Header.Del("Referer")
	return nil
}

func (r *redirectRules) judge(req *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects {
		return &RedirectRefusedError{Reason: RedirectTooMany}
	}
	to, from := originOf(req.URL), originOf(via[0].URL)
	allowed := slices.Contains(r.hosts, to.host) || r.sameHost && to.host == from.host
	if r.sameOrigin && to.host == from.host {
		allowed = to == from
	}
	if !allowed {
		return &RedirectRefusedError{Reason: RedirectOtherOrigin}
	}
	wasHTTPS := func(v *http.Request) bool { return v.URL.Scheme == "https" }
	if to.scheme == "http" && slices.ContainsFunc(via, wasHTTPS) {
		return &RedirectRefusedError{Reason: RedirectDowngrade}
	}
	if r.preserveMethod && methodOf(req) != methodOf(via[0]) {
		return http.ErrUseLastResponse
	}
	return nil
}

func methodOf(req *http.Request) string {
	if req.Method == "" {
		return http.MethodGet
	}
	return req.Method
}

// origin is a URL's scheme, host and port, to be compared.
type origin struct{ scheme, host, port string }

func originOf(u *url.URL) origin {
	o := origin{scheme: u.Scheme, host: sameSpelling(u.Hostname()), port: u.Port()}
	if o.port == "" {
		o.port = map[string]string{"http": "80", "https": "443"}[o.scheme]
	}
	return o
}

// sameSpelling spells one host one way: a name in lowercase, folding ASCII
// letters only, and an IP address as netip writes it.
func sameSpelling(host string) string {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.String()
	}
	return urlform.FoldHostASCII(host)
}
