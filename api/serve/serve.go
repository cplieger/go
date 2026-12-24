// Package serve starts an app: its calls and its page behind everything that
// must stand in front of them. Two ports for people and programs, one
// encrypted and one plain, and a third for health and metrics.
package serve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/go/api"
	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// Config is what an app says about itself and where it runs.
type Config struct {
	Name string // lowercase, one word; the certificate also names Name.internal
	Data string // absolute path of the app's folder, for the certificates

	HTTPS string // address of the encrypted port, such as ":8443"
	Plain string // address of the plain port, such as ":8080"
	Ops   string // address for /healthz, /readyz and /metrics, such as "127.0.0.1:9090"

	PublicURLs []string // https addresses the app is reached by
	Aliases    []string // further ones
	Proxies    []string // addresses of trusted proxies on this machine
	Cookies    []string // names of the cookies the app sets

	Page    http.Handler // everything outside /api/; nil answers not_found
	Foreign []Foreign    // addresses outside /api/ for programs with a protocol of their own
	Retired []Retired    // addresses this app had once
	Metrics http.Handler // nil answers an empty page
	// Count hears of every answered request: route is the address as the call
	// has it, such as /api/titles/{id}, or "unmatched". A few values each, so
	// they can name a series.
	Count      func(method, route string, status int, took time.Duration)
	Ready      func() error // nil is always ready
	NoHomeKeys bool         // refuse keys over plain HTTP also from the home network
	Log        *slog.Logger
}

// Server is an app whose ports are open but not served yet.
type Server struct {
	HTTPS, Plain, Ops net.Addr
	run               func() error
	close             func() error
}

// Run serves until the context of Open ends, then ends the held calls and
// lets the others finish.
func (s *Server) Run() error { return errors.Join(s.run(), s.close()) }

type front struct {
	h         *api.API
	port      int // the encrypted one
	cfg       Config
	trusted   *httpserver.TrustedProxies
	forwarder func(netip.Addr) bool
}

// Open checks cfg, makes or loads the certificates and opens the ports.
// Nothing is answered before Run.
func Open(ctx context.Context, h *api.API, cfg Config) (*Server, error) {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return open(ctx, h, cfg, httpserver.NewForwarderCheck(httpserver.WithForwarderLogger(cfg.Log)).IsForwarder)
}

// opened is what closes everything that was opened.
type opened []func() error

// close closes the last first.
func (o *opened) close() error {
	var errs []error
	for _, f := range slices.Backward(*o) {
		errs = append(errs, f())
	}
	*o = nil
	return errors.Join(errs...)
}

func open(ctx context.Context, h *api.API, cfg Config, forwarder func(netip.Addr) bool) (s *Server, err error) {
	if h == nil || cfg.Name == "" || !filepath.IsAbs(cfg.Data) {
		return nil, errors.New("serve: it needs the calls, a Name and an absolute Data folder")
	}
	https := httpserver.ListenSetting{Name: "Config.HTTPS", Addr: cfg.HTTPS}
	plain := httpserver.ListenSetting{Name: "Config.Plain", Addr: cfg.Plain}
	if err = httpserver.CheckListenAddrs(https, plain, httpserver.ListenSetting{Name: "Config.Ops", Addr: cfg.Ops}); err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}
	if wrong := errors.Join(checkCalls(h), checkAddresses(cfg.Foreign, cfg.Retired)); wrong != nil {
		return nil, wrong
	}
	var all opened
	defer func() {
		if err != nil {
			err = errors.Join(err, all.close())
		}
	}()

	trusted, refused := httpserver.NewTrustedProxies(ctx, cfg.Proxies, cfg.Log)
	all = append(all, trusted.Close)
	if len(refused) > 0 {
		cfg.Log.WarnContext(ctx, "serve: entries of Config.Proxies are refused, so no proxy is trusted", "positions", refused)
	}
	names, notNames := httpserver.NewAuthorities(cfg.PublicURLs, cfg.Aliases)
	if len(notNames.PublicURLs)+len(notNames.Aliases) > 0 {
		cfg.Log.WarnContext(ctx, "serve: addresses that are no https URL are left out", "public_urls", notNames.PublicURLs, "aliases", notNames.Aliases)
	}
	certs, err := httpserver.OpenCerts(ctx, httpserver.CertConfig{
		Dir: filepath.Join(cfg.Data, "tls"), TrustBundleFile: filepath.Join(cfg.Data, "tls-public", "bundle.pem"),
		FixedName: cfg.Name + ".internal", Logger: cfg.Log,
	}, names)
	if err != nil {
		return nil, fmt.Errorf("serve: the certificates: %w", err)
	}
	all = append(all, certs.Close)

	httpsLn, err := httpserver.ListenTLS(ctx, https, certs)
	if err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}
	served := false
	all = append(all, func() error { return closeUnless(&served, httpsLn) })
	plainLn, err := httpserver.Listen(ctx, plain)
	if err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}
	all = append(all, func() error { return closeUnless(&served, plainLn) })

	f := &front{h: h, cfg: cfg, trusted: trusted, forwarder: forwarder}
	stopping := make(chan struct{})
	opsCtx, endOps := context.WithCancel(ctx)
	all = append(all, func() error { endOps(); return nil })
	ops, err := httpserver.ListenOps(opsCtx, httpserver.OpsConfig{
		Addr: cfg.Ops, Setting: "Config.Ops", Logger: cfg.Log, Metrics: orEmpty(cfg.Metrics),
		Healthz: orEmpty(nil), Readyz: ready(cfg.Ready, stopping),
	})
	if err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}

	gate := httpserver.GateConfig{
		Certs: certs, Trusted: trusted, Errors: f.refuse, Logger: cfg.Log,
		CredentialNames: func() httpserver.CredentialNames { return httpserver.CredentialNames{Cookies: cfg.Cookies} },
		HSTS:            httpserver.HSTS{MaxAge: 365 * 24 * time.Hour}, Security: pageRules,
	}
	tcp, _ := httpsLn.Addr().(*net.TCPAddr) // as is every port that ListenTLS opens
	f.port = tcp.Port
	httpsGate, err := httpserver.HTTPSGate(gate)
	if err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}
	plainGate, err := httpserver.HTTPGate(gate, f.port)
	if err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}

	end := httpserver.WithPreDrain(func(context.Context) { close(stopping); h.Stop() })
	return &Server{
		HTTPS: httpsLn.Addr(), Plain: plainLn.Addr(), Ops: ops.Addr(), close: all.close,
		run: func() error {
			served = true // the servers close their listeners themselves
			return httpserver.RunWithOps(ctx, ops,
				httpserver.Served{Server: f.behind(httpsGate), Listener: httpsLn, Options: []httpserver.RunOption{end}},
				httpserver.Served{Server: f.behind(f.home(plainGate)), Listener: plainLn},
			)
		},
	}, nil
}

// behind is the server of one port: its gate, and what is the same for both.
func (f *front) behind(gate httpserver.Middleware) *http.Server {
	logging := []httpserver.LogOption{httpserver.WithLogger(f.cfg.Log), httpserver.WithPathFunc(f.loggedPath)}
	if count := f.cfg.Count; count != nil {
		logging = append(logging, httpserver.WithRecordRouteMetric(func(m httpserver.RequestMetric) { count(m.Method, m.Path, m.Status, m.Latency) }))
	}
	return httpserver.New(httpserver.Chain(f.routes(),
		httpserver.SecurityHeaders(pageRules...), httpserver.Logging(logging...),
		httpserver.Recoverer(httpserver.WithRecoverLogger(f.cfg.Log), httpserver.WithRecoverResponder(f.refuse)),
		f.foreign, gate))
}

// checkCalls refuses a call at an address the page would answer for.
func checkCalls(h *api.API) error {
	for i := range h.Calls {
		if p := h.Calls[i].Path; !strings.HasPrefix(p, "/api/") && p != api.Catalog {
			return fmt.Errorf("serve: call %q: only what is under /api/ is answered by the calls, not %s", h.Calls[i].Name, p)
		}
	}
	return nil
}

// pageRules go with every page and every refusal: everything a page loads,
// runs or sends to is the app's own, and nobody else shows it in a frame. An
// answer of a call has stricter ones.
var pageRules = []httpserver.SecurityOption{
	httpserver.WithCSP("default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; media-src 'self'; font-src 'self'; connect-src 'self'; worker-src 'self'; manifest-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"),
	httpserver.WithReferrerPolicy("same-origin"), // a followed link does not tell the app's name
	httpserver.WithCOOP("same-origin"),
}

func closeUnless(served *bool, ln net.Listener) error {
	if *served {
		return nil
	}
	return ln.Close()
}

func orEmpty(h http.Handler) http.Handler {
	if h != nil {
		return h
	}
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
}

func ready(check func() error, stopping <-chan struct{}) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case <-stopping:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		default:
		}
		if check != nil && check() != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}

// routes sends /api/ to the calls and the rest to the page.
func (f *front) routes() http.Handler {
	calls := f.h.Bare()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isCall(r) && f.encrypted(r) && strings.HasPrefix(strings.ToLower(r.Header.Get("Origin")), "http://") {
			f.h.Refuse(w, sameID(r), api.Refuse(api.OtherSite, "")) // the same name without encryption is another site
			return
		}
		if !isCall(r) && (r.Method != http.MethodGet && r.Method != http.MethodHead || r.ContentLength != 0) {
			w.Header().Set("Allow", "GET, HEAD")
			f.h.Refuse(w, sameID(r), api.Refuse(api.WrongMethod, "")) // a page is only read
			return
		}
		if f.cfg.Page == nil || isCall(r) {
			in := api.WithClientAddr(sameID(r), sync.OnceValue(func() netip.Addr { return f.client(r) }))
			defer func() { r.Pattern = in.Pattern }() // for the numbers in front
			calls.ServeHTTP(w, in)
			return
		}
		f.cfg.Page.ServeHTTP(w, r)
	})
}

// sameID lets an answer name the request as the log does.
func sameID(r *http.Request) *http.Request {
	if id := httpserver.RequestIDFromContext(r.Context()); id != "" {
		return api.WithRequestID(r, id)
	}
	return r
}

func isCall(r *http.Request) bool {
	return r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == api.Catalog
}

// gateCodes are the gate's refusals under the names the description has.
var gateCodes = map[errcode.Code]api.Code{
	"auth_https_required":      api.EncryptionNeeded,
	"host_not_allowed":         api.HostNotAllowed,
	"forwarded_proto_required": api.ProxyMute,
	"non_canonical_path":       api.CrookedPath,
	"cross_origin_refused":     api.OtherSite,
	"internal_error":           api.Internal,
}

// home lets a key pass on the plain port when it comes straight from the home
// network. Everything else goes to the plain port's gate, which sends pages to
// the encrypted port and refuses the rest.
func (f *front) home(gate httpserver.Middleware) httpserver.Middleware {
	return func(next http.Handler) http.Handler {
		gated := gate(next)
		direct := httpserver.CanonicalPaths(f.refuse)(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch f.fromHome(r) {
			case homeYes:
				in := api.WithUnencrypted(r)
				defer func() { r.Pattern = in.Pattern }()
				direct.ServeHTTP(w, in)
			case homeUnknown:
				f.h.Refuse(w, sameID(r), f.refusal(api.HomeUnproven))
			default:
				gated.ServeHTTP(w, r)
			}
		})
	}
}

type homeAnswer int

const (
	homeNo homeAnswer = iota
	homeYes
	homeUnknown
)

// relayed are the fields a proxy adds. A request with one did not come
// straight from its sender.
var relayed = []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host", "X-Real-Ip", "Via"}

// fromHome says yes only to a call with one key and no cookie from near.
func (f *front) fromHome(r *http.Request) homeAnswer {
	keys := r.Header.Values("Authorization")
	scheme, _, _ := strings.Cut(strings.Join(keys, ","), " ")
	if f.cfg.NoHomeKeys || !isCall(r) || len(keys) != 1 || !strings.EqualFold(scheme, "Bearer") || len(r.Header.Values("Cookie")) > 0 {
		return homeNo
	}
	return f.near(r)
}

// encrypted reports that the caller came encrypted, here or at a trusted
// proxy.
func (f *front) encrypted(r *http.Request) bool {
	if who := httpserver.ResolveClient(r, f.trusted.Live()...); who.PeerTrusted {
		return who.ForwardedHTTPS
	}
	return r.TLS != nil
}

// client is where r comes from, or the zero Addr when a proxy or a gateway
// stands between and does not say it.
func (f *front) client(r *http.Request) netip.Addr {
	who := httpserver.ResolveClient(r, f.trusted.Live()...)
	if who.PeerTrusted != who.Forwarded || who.UntrustedForwarding || f.forwarder(who.IP) {
		return netip.Addr{}
	}
	return who.IP.Unmap()
}

// near says yes only when all is certain: sent by the caller itself, from a
// private address or this machine, which is no gateway or relay that others
// stand behind.
func (f *front) near(r *http.Request) homeAnswer {
	who := httpserver.ResolveClient(r, f.trusted.Live()...)
	peer := who.Peer.Unmap()
	if who.PeerTrusted || !peer.IsValid() || !peer.IsPrivate() && !peer.IsLoopback() {
		return homeNo
	}
	for _, name := range relayed {
		if len(r.Header.Values(name)) > 0 {
			return homeUnknown
		}
	}
	if f.forwarder(peer) {
		return homeUnknown
	}
	return homeYes
}
