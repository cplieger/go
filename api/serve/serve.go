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
	"strings"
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

	Page       http.Handler // everything outside /api/; nil answers not_found
	Metrics    http.Handler // nil answers an empty page
	Ready      func() error // nil is always ready
	NoHomeKeys bool         // refuse keys over plain HTTP also from the home network
	Log        *slog.Logger
}

// The refusals in front of the calls that are this package's own.
var (
	// EncryptionNeeded is answered to a key or sign-in on the plain port.
	EncryptionNeeded = api.Code{Name: "encryption_needed", Status: 403, About: "Use the https address of this app."}
	// HomeUnproven is answered to a key on the plain port when the server
	// cannot tell whether the caller is at home.
	HomeUnproven = api.Code{Name: "home_unproven", Status: 403, About: "This server cannot see where the request comes from, so it takes no key without encryption. Use the https address, or let the container see its callers' real addresses (host network, or Docker's userland proxy switched off)."}
)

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

func open(ctx context.Context, h *api.API, cfg Config, forwarder func(netip.Addr) bool) (s *Server, err error) {
	if h == nil || cfg.Name == "" || !filepath.IsAbs(cfg.Data) {
		return nil, errors.New("serve: it needs the calls, a Name and an absolute Data folder")
	}
	https := httpserver.ListenSetting{Name: "Config.HTTPS", Addr: cfg.HTTPS}
	plain := httpserver.ListenSetting{Name: "Config.Plain", Addr: cfg.Plain}
	if err := httpserver.CheckListenAddrs(https, plain, httpserver.ListenSetting{Name: "Config.Ops", Addr: cfg.Ops}); err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}
	var undo []func() error
	closeAll := func() error {
		var errs []error
		for i := len(undo) - 1; i >= 0; i-- {
			errs = append(errs, undo[i]())
		}
		undo = nil
		return errors.Join(errs...)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, closeAll())
		}
	}()

	trusted, refused := httpserver.NewTrustedProxies(ctx, cfg.Proxies, cfg.Log)
	undo = append(undo, trusted.Close)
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
	undo = append(undo, certs.Close)

	httpsLn, err := httpserver.ListenTLS(ctx, https, certs)
	if err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}
	served := false
	undo = append(undo, func() error { return closeUnless(&served, httpsLn) })
	plainLn, err := httpserver.Listen(ctx, plain)
	if err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}
	undo = append(undo, func() error { return closeUnless(&served, plainLn) })

	f := &front{h: h, cfg: cfg, trusted: trusted, forwarder: forwarder}
	stopping := make(chan struct{})
	opsCtx, endOps := context.WithCancel(ctx)
	undo = append(undo, func() error { endOps(); return nil })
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
		HSTS:            httpserver.HSTS{MaxAge: 365 * 24 * time.Hour},
	}
	port := httpsLn.Addr().(*net.TCPAddr).Port
	httpsGate, err := httpserver.HTTPSGate(gate)
	if err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}
	plainGate, err := httpserver.HTTPGate(gate, port)
	if err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}

	routes := f.routes()
	stack := func(gate httpserver.Middleware) *http.Server {
		return httpserver.New(httpserver.Chain(routes, httpserver.Logging(httpserver.WithLogger(cfg.Log)), httpserver.Recoverer(httpserver.WithRecoverLogger(cfg.Log), httpserver.WithRecoverResponder(f.refuse)), gate))
	}
	end := httpserver.WithPreDrain(func(context.Context) { close(stopping); h.Stop() })
	return &Server{
		HTTPS: httpsLn.Addr(), Plain: plainLn.Addr(), Ops: ops.Addr(), close: closeAll,
		run: func() error {
			served = true // the servers close their listeners themselves
			return httpserver.RunWithOps(ctx, ops,
				httpserver.Served{Server: stack(httpsGate), Listener: httpsLn, Options: []httpserver.RunOption{end}},
				httpserver.Served{Server: stack(f.home(plainGate)), Listener: plainLn},
			)
		},
	}, nil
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
		if f.cfg.Page == nil || isCall(r) {
			calls.ServeHTTP(w, sameID(r))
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
	return r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/")
}

// refuse writes the gate's refusals in the one form.
func (f *front) refuse(w http.ResponseWriter, r *http.Request, status int, code errcode.Code, message string) {
	if code == "auth_https_required" {
		f.h.Refuse(w, sameID(r), api.Refuse(EncryptionNeeded, ""))
		return
	}
	f.h.Refuse(w, sameID(r), api.Refuse(api.Code{Name: string(code), Status: status, About: message}, ""))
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
				direct.ServeHTTP(w, api.WithUnencrypted(r))
			case homeUnknown:
				f.h.Refuse(w, sameID(r), api.Refuse(HomeUnproven, ""))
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

// fromHome says yes only when all is certain: a call with one key and no
// cookie, sent by the caller itself, from a private address or this machine,
// which is no gateway or relay that others stand behind.
func (f *front) fromHome(r *http.Request) homeAnswer {
	keys := r.Header.Values("Authorization")
	scheme, _, _ := strings.Cut(strings.Join(keys, ","), " ")
	if f.cfg.NoHomeKeys || !isCall(r) || len(keys) != 1 || !strings.EqualFold(scheme, "Bearer") || len(r.Header.Values("Cookie")) > 0 {
		return homeNo
	}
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
