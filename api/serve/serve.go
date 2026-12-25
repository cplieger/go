// Package serve starts an app: its calls and its page behind everything that
// must stand in front of them. Two ports for people and programs, one
// encrypted and one plain, and a third for health and metrics.
package serve

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/api"
	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// Config is what an app says about itself and where it runs.
type Config struct {
	Name string // lowercase, one word; the app also answers to Name.internal, and its certificate names it
	Data string // absolute path of the app's folder, for the certificates

	HTTPS string // address of the encrypted port, such as ":8443"
	Plain string // address of the plain port, such as ":8080"
	Ops   string // address for /healthz, /readyz and /metrics, such as "127.0.0.1:9090"

	PublicURLs []string // https addresses the app is reached by
	Aliases    []string // further ones
	// Proxies are the addresses of the proxies in front. Each must say in
	// X-Forwarded-For and X-Forwarded-Proto who asks and how they came, and must
	// not also pass raw connections on to these ports: whoever came through one
	// could then say so themselves.
	Proxies []string
	// ProxySecret is how a proxy proves itself where its address cannot:
	// behind Docker, which often shows it as the gateway everybody stands
	// behind. It sends the secret with every request in X-Proxy-Secret, in
	// place of what a caller sent there, and is then believed like one of
	// Proxies. At least 32 random characters: whoever knows it can say to be
	// anywhere.
	ProxySecret string
	// Blind hears, once, that somebody's browser came and the app cannot see
	// from where. See CallersUnseen.
	Blind func()
	// Home are further networks whose callers are sure to be themselves: a
	// second Docker network with other apps in it, such as "172.20.0.0/16", or
	// a home network without private addresses, such as NetBird's
	// "100.64.0.0/10" or the IPv6 network of a house. By itself the app takes
	// only private addresses, and sees only the network its way out goes
	// through.
	Home    []string
	Cookies []string // names of the cookies the app sets

	// Files is the folder of the built page, with its index.html, read once by
	// Open. An address inside the page gets the page, so it can be opened from a
	// link.
	Files fs.FS
	// Page answers everything outside /api/ in place of Files. With neither it
	// is not_found.
	Page http.Handler
	// PageRules is another Content-Security-Policy than the strict one, for a
	// page that cannot do with it. What the page sets by itself does not count.
	PageRules string
	Foreign   []Foreign    // addresses outside /api/ for programs with a protocol of their own
	Retired   []Retired    // addresses this app had once
	Metrics   http.Handler // nil answers an empty page
	// Count hears of every answered request: route is the address as the call
	// has it, such as /api/titles/{id}, or "unmatched". A few values each, so
	// they can name a series.
	Count func(method, route string, status int, took time.Duration)
	Ready func() error // for /readyz; nil is always ready
	// Health answers /healthz, such as health.Handler of go/process does; nil
	// always says 200. Docker asks it, and what watches containers starts one
	// anew that says no for long: so it is only for what a new start repairs,
	// such as work that hangs, never for a site that does not answer.
	Health     http.Handler
	NoHomeKeys bool     // take keys and feeds only encrypted, from the home network too
	OpsHosts   []string // names the third port is asked by from other machines or containers
	// Help says where this app repairs what the front refuses, by the name of
	// the code: "host_not_allowed": "Set MYAPP_URL to the new address." It
	// follows the sentence of the code. The others are home_unproven,
	// encryption_needed, forwarded_proto_required and proxy_secret_wrong.
	Help map[string]string
	Log  *slog.Logger

	still time.Duration // for the tests
}

// Server is an app whose ports are open but not served yet.
type Server struct {
	HTTPS, Plain, Ops net.Addr
	run               func() error
	close             func() error
	used              atomic.Bool
}

// Run serves until the context of Open ends, then ends the held calls and
// lets the others finish. It runs once.
func (s *Server) Run() error {
	if s.used.Swap(true) {
		return errors.New("serve: Run or Close was called before")
	}
	return errors.Join(s.run(), s.close())
}

// Close closes the ports of an app that will not Run. After Run it does
// nothing.
func (s *Server) Close() error {
	if s.used.Swap(true) {
		return nil
	}
	return s.close()
}

type front struct {
	h         *api.API
	port      int // the encrypted one
	cfg       Config
	trusted   *httpserver.TrustedProxies
	forwarder func(netip.Addr) bool
	homes     []netip.Prefix  // Config.Home
	names     map[string]bool // the app's own host names
	still     time.Duration
	rules     map[string]string
	blind     func()
	page      http.Handler // nil when the app has none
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

// check is what is wrong with cfg by itself, before anything is opened.
func check(h *api.API, cfg *Config) error {
	if h == nil || cfg.Name == "" || !filepath.IsAbs(cfg.Data) {
		return errors.New("serve: it needs the calls, a Name and an absolute Data folder")
	}
	if cfg.ProxySecret != "" && len(cfg.ProxySecret) < 32 {
		return errors.New("serve: Config.ProxySecret needs at least 32 characters, such as openssl rand -hex 32 makes")
	}
	helped := []string{api.HostNotAllowed.Name, api.HomeUnproven.Name, api.EncryptionNeeded.Name, api.ProxyMute.Name, api.ProxyWrong.Name}
	for name := range cfg.Help {
		if !slices.Contains(helped, name) {
			return fmt.Errorf("serve: Config.Help: %q is none of %s", name, strings.Join(helped, ", "))
		}
	}
	return errors.Join(checkCalls(h), checkAddresses(cfg.Foreign, cfg.Retired))
}

func open(ctx context.Context, h *api.API, cfg Config, forwarder func(netip.Addr) bool) (s *Server, err error) {
	homes, noNetwork := networks(cfg.Home)
	err = errors.Join(check(h, &cfg), noNetwork)
	if err != nil {
		return nil, err
	}
	https := httpserver.ListenSetting{Name: "Config.HTTPS", Addr: cfg.HTTPS}
	plain := httpserver.ListenSetting{Name: "Config.Plain", Addr: cfg.Plain}
	if err = httpserver.CheckListenAddrs(https, plain, httpserver.ListenSetting{Name: "Config.Ops", Addr: cfg.Ops}); err != nil {
		return nil, fmt.Errorf("serve: %w", err)
	}
	var all opened
	defer func() {
		if err != nil {
			err = errors.Join(err, all.close())
		}
	}()

	trusted, blind := trust(ctx, &cfg)
	all = append(all, trusted.Close)
	names, notNames := httpserver.NewAuthorities(cfg.PublicURLs, append(slices.Clone(cfg.Aliases), "https://"+cfg.Name+".internal"))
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

	f := &front{
		h: h, cfg: cfg, trusted: trusted, forwarder: forwarder, homes: homes, names: ownNames(cfg), still: cmp.Or(cfg.still, stillness), blind: blind,
		rules: map[string]string{
			"Content-Security-Policy": cmp.Or(cfg.PageRules, strict), "X-Frame-Options": "DENY",
			"X-Content-Type-Options": "nosniff", "Cross-Origin-Opener-Policy": "same-origin",
		},
	}
	err = f.takePage()
	if err != nil {
		return nil, err
	}
	stopping := make(chan struct{})
	opsCtx, endOps := context.WithCancel(ctx)
	all = append(all, func() error { endOps(); return nil })
	ops, err := httpserver.ListenOps(opsCtx, httpserver.OpsConfig{
		Addr: cfg.Ops, Setting: "Config.Ops", Logger: cfg.Log, Metrics: orEmpty(cfg.Metrics),
		Healthz: orEmpty(cfg.Health), Readyz: ready(cfg.Ready, stopping), Hosts: cfg.OpsHosts, HostsSetting: "Config.OpsHosts",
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
	s := httpserver.New(httpserver.Chain(f.routes(),
		f.patience, httpserver.SecurityHeaders(pageRules...), httpserver.Logging(logging...),
		httpserver.Recoverer(httpserver.WithRecoverLogger(f.cfg.Log), httpserver.WithRecoverResponder(f.refuse)),
		f.introduced, f.foreign, gate), httpserver.WithSlogErrorLog(slog.LevelWarn))
	s.DisableGeneralOptionsHandler = true // "OPTIONS *" is a request like any other
	return s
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
	httpserver.WithCSP(strict),
	httpserver.WithReferrerPolicy("same-origin"), // a followed link does not tell the app's name
	httpserver.WithCOOP("same-origin"),
}

const strict = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; media-src 'self'; font-src 'self'; connect-src 'self'; worker-src 'self'; manifest-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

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

// takePage makes the page ready, once for both ports.
func (f *front) takePage() (err error) {
	f.page = f.cfg.Page
	if f.page == nil && f.cfg.Files != nil {
		calls := f.h.Bare() // they say that something is not there
		f.page, err = files(f.cfg.Files, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.ServeHTTP(w, sameID(r)) }))
	}
	return err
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
		if f.page == nil || isCall(r) {
			in := api.WithClientAddr(sameID(r), sync.OnceValue(func() netip.Addr { return f.client(r) }))
			defer func() { r.Pattern = in.Pattern }() // for the numbers in front
			calls.ServeHTTP(w, in)
			return
		}
		f.page.ServeHTTP(w, r)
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
				if !f.knows(r.Host) { // a page of somebody else's that calls this address by its own name
					f.h.Refuse(w, sameID(r), f.refusal(api.HostNotAllowed))
					return
				}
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
	if !isCall(r) || len(keys) != 1 || !strings.EqualFold(scheme, "Bearer") || len(r.Header.Values("Cookie")) > 0 {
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
	from := who.IP.Unmap()
	if who.PeerTrusted != who.Forwarded || !who.PeerTrusted && passedOn(r) || f.hides(from) {
		return netip.Addr{}
	}
	return from
}

// hides reports that others may stand behind a, as behind a gateway.
func (f *front) hides(a netip.Addr) bool {
	for _, home := range f.homes {
		if home.Contains(a) && a != home.Masked().Addr().Next() { // the first address is Docker's gateway
			return false
		}
	}
	return f.forwarder(a)
}

func passedOn(r *http.Request) bool {
	return slices.ContainsFunc(relayed, func(name string) bool { return len(r.Header.Values(name)) > 0 })
}

// networks reads Config.Home.
func networks(all []string) (out []netip.Prefix, err error) {
	for _, s := range all {
		p, wrong := netip.ParsePrefix(s)
		if wrong != nil || p.Masked() != p || p.Bits() < 8 || p.Addr().Is6() && p.Bits() < 32 { // wider is no home
			err = errors.Join(err, fmt.Errorf("serve: Config.Home: %q is no network of a home such as 172.20.0.0/16", s))
			continue
		}
		out = append(out, p)
	}
	return out, err
}

// ownNames are the names in the app's addresses.
func ownNames(cfg Config) map[string]bool {
	out := map[string]bool{cfg.Name + ".internal": true}
	for _, s := range slices.Concat(cfg.PublicURLs, cfg.Aliases) {
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			out[strings.ToLower(u.Hostname())] = true
		} else {
			out[hostOf(s)] = true
		}
	}
	return out
}

func hostOf(hostport string) string {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	return strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
}

// knows reports a host name nobody outside can own: an address, a name of the
// app's, or one without a dot, such as a container's.
func (f *front) knows(hostport string) bool {
	host := hostOf(hostport)
	_, err := netip.ParseAddr(host)
	return err == nil || host != "" && !strings.Contains(host, ".") || f.names[host]
}

// near says yes only when all is certain: sent by the caller itself, from a
// private or named address or this machine, which is no gateway or relay that others
// stand behind.
func (f *front) near(r *http.Request) homeAnswer {
	who := httpserver.ResolveClient(r, f.trusted.Live()...)
	peer := who.Peer.Unmap()
	named := slices.ContainsFunc(f.homes, func(home netip.Prefix) bool { return home.Contains(peer) })
	if f.cfg.NoHomeKeys || who.PeerTrusted || !named && !inside(peer) {
		return homeNo
	}
	if passedOn(r) || f.hides(peer) {
		return homeUnknown
	}
	return homeYes
}
