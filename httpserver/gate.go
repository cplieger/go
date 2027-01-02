package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/textsafe"
)

// The gates' own refusals.
const (
	codeAuthHTTPSRequired      errcode.Code = "auth_https_required"
	codeForwardedProtoRequired errcode.Code = "forwarded_proto_required"

	msgAuthHTTPSRequired      = "this request must be sent over HTTPS"
	msgForwardedProtoRequired = "the trusted proxy did not send one X-Forwarded-Proto field naming its client's scheme"
)

// gateHSTSMinMaxAge is the shortest HSTS max-age a gate is built with: one
// year, the floor for a policy that pins HTTPS.
const gateHSTSMinMaxAge = 365 * 24 * time.Hour

// GateConfig configures HTTPSGate and HTTPGate; one value serves both.
type GateConfig struct {
	// Certs is the store whose live generation the Host check, the redirect
	// target and the cross-origin check read. Required.
	Certs *Certs
	// Trusted is the trusted-proxy set and the host's relay addresses. Required.
	Trusted *TrustedProxies
	// CredentialNames is called on each request the gate tests for a
	// credential, and once per Certs generation for its cross-origin check,
	// so a changed cookie name reaches that check at the next Certs.Save.
	// Required.
	CredentialNames func() CredentialNames
	// Errors writes every refusal of the gate's own; nil means WriteError.
	Errors ErrorResponder
	// Logger receives the gate's construction warnings; nil means
	// slog.Default.
	Logger *slog.Logger
	// Security are the options of the gate's own SecurityHeaders step.
	Security []SecurityOption
	// Surfaces are the app's protocol surfaces. Every answer to a request
	// under one carries Referrer-Policy: no-referrer and Cache-Control:
	// private, no-store.
	Surfaces []ProtocolSurface
	// HomeKeys lets [HTTPGate] pass a request on whose one credential is a key in
	// Authorization: Bearer, from the clients that reach a surface, also a write or one
	// with a body. Such a key crosses the network in clear, so the app judges what a key
	// may do that came without HTTPS ([CountsAsHTTPS]).
	HomeKeys bool
	// HSTS is sent on every answer to a request that counts as HTTPS. A
	// MaxAge under one year refuses the gate.
	HSTS HSTS
}

// gateRequest is what a gate hands the chain below it on the request's
// context.
type gateRequest struct {
	next  http.Handler
	from  *http.Request // as it came to the gate
	entry string
	cover crossOriginCover
	https bool
}

// crossOriginCover is which writes the cross-origin check a request ran through
// checks: those with its credential cookies, or all. The zero value is none.
type crossOriginCover struct {
	cookies    []string
	everyWrite bool
}

// covers reports whether c's mounted check covers n: every cookie n names,
// matched with an ASCII case fold as CrossOrigin matches it, and, when
// n.EveryWrite is set, every write. A cover with everyWrite covers every n.
// Query parameters take no part in the check.
func (c crossOriginCover) covers(n CredentialNames) bool {
	if c.everyWrite {
		return true
	}
	if n.EveryWrite {
		return false
	}
	for _, name := range n.Cookies {
		if !slices.ContainsFunc(c.cookies, func(have string) bool { return equalASCIIFold(have, name) }) {
			return false
		}
	}
	return true
}

// covering records cover on the request's gateRequest before serving next.
func covering(cover crossOriginCover, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v, ok := r.Context().Value(gateKey{}).(*gateRequest); ok {
			v.cover = cover
		}
		next.ServeHTTP(w, r)
	})
}

type gateKey struct{}

// MatchedAuthority is the authority-list entry the request's Host matched,
// canonical, with its port when the entry keeps one. Outside a gate it is ""
// and false.
func MatchedAuthority(ctx context.Context) (string, bool) {
	if v, ok := ctx.Value(gateKey{}).(*gateRequest); ok {
		return v.entry, true
	}
	return "", false
}

// WithTestAuthority returns a context under which MatchedAuthority answers
// host and true, as below a gate that names no credential; CountsAsHTTPS
// stays false. It is for tests: production never needs it, because the gates
// set the authority, and a production caller that uses it marks an ungated
// request as gated.
func WithTestAuthority(ctx context.Context, host string) context.Context {
	return context.WithValue(ctx, gateKey{}, &gateRequest{entry: host})
}

// WithTestAuthorityCovering is WithTestAuthority below a gate whose
// cross-origin check covers names, so CrossOriginCovers answers true for
// names and any CredentialNames they cover. It is for tests, as
// WithTestAuthority is.
func WithTestAuthorityCovering(ctx context.Context, host string, names CredentialNames) context.Context {
	cover := crossOriginCover{cookies: slices.Clone(names.Cookies), everyWrite: names.EveryWrite}
	return context.WithValue(ctx, gateKey{}, &gateRequest{entry: host, cover: cover})
}

// CrossOriginCovers reports whether the gate that matched r ran it through a
// cross-origin check over every cookie in names, matched case-insensitively,
// and, when names.EveryWrite is set, over every write. A gate checks the
// names its GateConfig.CredentialNames answered for the live Certs
// generation; a gate whose names have no cookie and no EveryWrite checks no
// write. Every gate checks each WebSocket that names an Origin. Outside a gate
// it is false; below one, names with no cookie and no EveryWrite are always
// covered.
func CrossOriginCovers(r *http.Request, names CredentialNames) bool {
	v, ok := r.Context().Value(gateKey{}).(*gateRequest)
	return ok && v.cover.covers(names)
}

// CountsAsHTTPS reports whether the gate counted the request as HTTPS: by
// ClientResolution.ForwardedHTTPS where a trusted proxy handed it on, else by its
// own TLS.
// Outside a gate it is false.
func CountsAsHTTPS(ctx context.Context) bool {
	v, ok := ctx.Value(gateKey{}).(*gateRequest)
	return ok && v.https
}

// gateChain is the handler every generation's cross-origin check wraps: the
// chain the gate was applied to, read from the request, since a generation is
// built before any chain exists.
var gateChain http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	if v, ok := r.Context().Value(gateKey{}).(*gateRequest); ok {
		v.next.ServeHTTP(w, r)
	}
})

// admitted is a request past the Host check, for the arm that answers it.
type admitted struct {
	next  http.Handler
	gen   *generation
	peer  netip.Addr
	entry string
	// proxied: an untrusted peer sent a forwarding header, so it asks for somebody else.
	proxied bool
}

// gateSpec is what one gate kind adds to the shared engine: its name in
// errors, whether it reads the surfaces' Refuse and Credentials, and its
// answer to a direct peer's request that counts as plain.
type gateSpec struct {
	direct  func(*gate, http.ResponseWriter, *http.Request, admitted)
	name    string
	forHTTP bool
}

type gate struct {
	certs    *Certs
	trusted  *TrustedProxies
	names    func() CredentialNames
	errs     ErrorResponder
	hsts     string
	spec     gateSpec
	surfaces []ProtocolSurface
	index    int
	homeKeys bool
}

// HTTPSGate is the HTTPS port's gate, mounted directly below Logging and
// Recoverer. It sets the security headers, HSTS when the request counts as
// HTTPS and a surface's two headers; refuses a Host off the live authority
// list with 403 host_not_allowed; answers a trusted proxy's plain request from
// its headers alone, closing the connection: 403 auth_https_required for a
// write or a credential, else 400 forwarded_proto_required; and passes the
// rest, once CanonicalPaths' rule admits its path, through a cross-origin
// check to the chain. An error is a wiring error in c.
func HTTPSGate(c GateConfig) (Middleware, error) {
	return newGate(&c, gateSpec{name: "HTTPSGate", direct: (*gate).refusePlain})
}

func newGate(c *GateConfig, spec gateSpec) (Middleware, error) {
	var errs []error
	fail := func(field, problem string) {
		errs = append(errs, fmt.Errorf("httpserver: %s: GateConfig.%s %s", spec.name, field, problem))
	}
	if c.Certs == nil {
		fail("Certs", "is nil")
	}
	if c.Trusted == nil {
		fail("Trusted", "is nil")
	}
	var names CredentialNames
	if c.CredentialNames == nil {
		fail("CredentialNames", "is nil")
	} else {
		names = c.CredentialNames()
	}
	if c.HSTS.MaxAge < gateHSTSMinMaxAge {
		fail("HSTS", "has a MaxAge under one year")
	}
	errs = append(errs, checkSurfaces(spec.name, c.Surfaces, names.QueryParams, spec.forHTTP))
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if err := c.HSTS.Validate(); err != nil {
		orDefault(c.Logger).Warn("httpserver.hsts.preload_dropped",
			"gate", spec.name, "error", err, "detail", "set HSTS.IncludeSubdomains, or clear HSTS.Preload")
	}
	g := &gate{
		certs: c.Certs, trusted: c.Trusted, names: c.CredentialNames, errs: c.Errors, spec: spec,
		surfaces: cloneSurfaces(c.Surfaces), hsts: c.HSTS.header(), homeKeys: c.HomeKeys,
	}
	if g.errs == nil {
		g.errs = WriteError
	}
	i, err := c.Certs.register(g.build)
	if err != nil {
		return nil, err
	}
	g.index = i
	security := SecurityHeaders(c.Security...)
	return func(next http.Handler) http.Handler {
		return security(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { g.serve(w, r, next) }))
	}, nil
}

func cloneSurfaces(ss []ProtocolSurface) []ProtocolSurface {
	out := slices.Clone(ss)
	for i := range out {
		out[i].Credentials = slices.Clone(out[i].Credentials)
	}
	return out
}

// build is the gate's handler for the generation of a: a cross-origin check
// over gateChain. A name CrossOrigin would panic on is an error naming its
// position, never the name.
func (g *gate) build(a *Authorities) (http.Handler, error) {
	n := g.names()
	for i, name := range n.Cookies {
		if !textsafe.IsToken(name) {
			return nil, fmt.Errorf("httpserver: %s: CredentialNames().Cookies[%d] is not an HTTP token", g.spec.name, i)
		}
	}
	cover := crossOriginCover{cookies: slices.Clone(n.Cookies), everyWrite: n.EveryWrite}
	origins := a.originList()
	return covering(cover, checkOrigin(gateChain, g.refuse, CrossOriginConfig{
		Origins:           func() []string { return origins },
		Hosts:             a.hostPolicy(),
		CredentialCookies: cover.cookies,
		EveryWrite:        cover.everyWrite,
	})), nil
}

// serve runs below the gate's SecurityHeaders step. The transport is decided
// before any refusal, so HSTS and the surface headers are on every answer.
func (g *gate) serve(w http.ResponseWriter, r *http.Request, next http.Handler) {
	at := g.trusted.arrived(r)
	res, forwarded, https := &at.res, at.forwarded, at.https
	h := w.Header()
	if https {
		h.Set("Strict-Transport-Security", g.hsts)
	}
	if surfaceHeaderMatch(g.surfaces, r.URL) {
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "private, no-store")
	}
	gen := g.certs.gen.Load()
	entry, ok := gen.auth.admit(r)
	if !ok {
		gen.auth.hostPolicy().LogRefusal(r)
		g.refuse(w, r, http.StatusForbidden, hostRefusalCode, hostRefusal(r))
		return
	}
	a := admitted{next: next, gen: gen, entry: entry, peer: res.Peer, proxied: res.UntrustedForwarding}
	switch {
	case https:
		if !refusedNonCanonical(w, r, g.errs) {
			g.pass(w, r, a, true)
		}
	case forwarded:
		g.trustedPlain(w, r)
	default:
		g.spec.direct(g, w, r, a)
	}
}

// pass hands r to the generation's handler on a clone carrying the context
// readers. ServeMux records the matched pattern on that clone, so it is copied
// back to r, which Logging above reads, also when the chain panics.
func (g *gate) pass(w http.ResponseWriter, r *http.Request, a admitted, https bool) {
	clone := r.WithContext(context.WithValue(r.Context(), gateKey{}, &gateRequest{next: a.next, entry: a.entry, https: https, from: r}))
	defer func() { r.Pattern = clone.Pattern }()
	a.gen.gate(g.index).ServeHTTP(w, clone)
}

// trustedPlain answers a trusted proxy's request that counts as plain from
// its method and credential names alone, never its body.
func (g *gate) trustedPlain(w http.ResponseWriter, r *http.Request) {
	if !getOrHead(r.Method) || carriesCredential(r, g.names()) {
		g.refusePlain(w, r, admitted{})
		return
	}
	w.Header().Set("Connection", "close")
	g.refuse(w, r, http.StatusBadRequest, codeForwardedProtoRequired, msgForwardedProtoRequired)
}

// refusePlain is the 403 auth_https_required for a request that counts as
// plain. Connection: close ends the connection rather than read on through a
// body the gate never reads; HTTP/2 turns it into GOAWAY.
func (g *gate) refusePlain(w http.ResponseWriter, r *http.Request, _ admitted) {
	w.Header().Set("Connection", "close")
	g.refuse(w, r, http.StatusForbidden, codeAuthHTTPSRequired, msgAuthHTTPSRequired)
}

// refuse records code as the request's refusal before writing it.
func (g *gate) refuse(w http.ResponseWriter, r *http.Request, status int, code errcode.Code, msg string) {
	setRefusal(r.Context(), code)
	g.errs(w, r, status, code, msg)
}

func getOrHead(method string) bool { return method == http.MethodGet || method == http.MethodHead }
