package httpserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/health/v2"
)

// The limits of both product ports, the same in every app. A handler that needs longer,
// for an upload or an open line, moves its own deadline with http.ResponseController.
const (
	portsReadTimeout    = 30 * time.Second
	portsWriteTimeout   = 60 * time.Second
	portsMaxHeaderBytes = 64 << 10
	portsHSTSMaxAge     = 365 * 24 * time.Hour

	// noPagePolicy is for an app that answers with data alone.
	noPagePolicy = "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	// noDevices is what a page may use of the machine it is opened on, unless it says so.
	noDevices = "camera=(), microphone=(), geolocation=()"
	// opsHostsSetting is what a refusal of the operations port tells to look for.
	opsHostsSetting = "the host names for monitoring in the app's settings"
)

// ErrPortsCertificates is in the error of [OpenPorts] when the app's own certificates do not
// open, for an app that goes on without its ports then. Its cause has the reason.
var ErrPortsCertificates = errors.New("httpserver: the certificates in the data folder do not open")

// PortAddrs are the addresses an app listens on, the values of LISTEN_ADDR,
// PLAIN_LISTEN_ADDR and OPS_LISTEN_ADDR, by which an error names them.
type PortAddrs struct {
	HTTPS string
	Plain string
	Ops   string // "" for no operations port
}

// PortSettings are what a person sets about the way into an app. [Ports.Apply] puts them in
// force while the app runs.
type PortSettings struct {
	// Files is a certificate from outside, which another program renews.
	Files CertFiles
	// PublicURLs and Aliases are the app's addresses, as for [NewAuthorities].
	PublicURLs, Aliases []string
	// TrustedProxies are the reverse proxies before the app, as for [NewTrustedProxies].
	TrustedProxies []string
	// OpsHosts are the names a monitoring program calls the operations port by. An address
	// in numbers needs none.
	OpsHosts []string
}

// PortsConfig is what [OpenPorts] opens.
type PortsConfig struct {
	// Metrics, Healthz and Readyz answer on the operations port, as in [OpsConfig]. An app
	// without one needs none of them.
	Metrics, Healthz, Readyz http.Handler
	// Logger gets every line of the ports; nil means slog.Default.
	Logger *slog.Logger
	// Addrs are where the ports listen.
	Addrs PortAddrs
	// Name is the app's, such as "forge-scout". Every certificate carries Name.internal.
	Name string
	// DataDir is the app's data folder, an absolute path. The keys are in its tls folder,
	// and the public trust bundle is tls-public/bundle.pem.
	DataDir string
	// Settings are those in force at the start. What is wrong in them is a condition and
	// never stops the start.
	Settings PortSettings
}

// Site is what an app answers with on its two product ports.
type Site struct {
	// Handler answers every request a port lets through. Required.
	Handler http.Handler
	// CredentialNames, Surfaces and HomeKeys are as in [GateConfig]; the first is required.
	CredentialNames func() CredentialNames
	// Errors writes every refusal of a port; nil means WriteError.
	Errors ErrorResponder
	// Drain is called once as the stop begins, to end what the stop would wait for: held
	// requests, open lines and every WebSocket. Its context has the time the stop has.
	Drain func(ctx context.Context)
	// PagePolicy is the Content-Security-Policy of an app with a page, which [SPAPolicy]
	// builds. "" is for an app without one.
	PagePolicy string
	// PagePermissions is the page's Permissions-Policy. Empty shuts the camera, the
	// microphone and the place it is opened at; an app that takes dictation passes
	// "camera=(), microphone=(self), geolocation=()". It counts with a PagePolicy alone.
	PagePermissions string
	// Outer runs before the access log, such as what adds a value to the context, and
	// Inner between the gate and Handler, such as [Gzip].
	Outer, Inner []Middleware
	// Log and Recover are added to those of the ports' own [Logging] and [Recoverer]. Each
	// line names the visitor as client_ip, behind the proxies that were trusted as the
	// request arrived.
	Log      []LogOption
	Recover  []RecoverOption
	Surfaces []ProtocolSurface
	HomeKeys bool
}

// Ports are an app's open ports: HTTPS, the plain one that leads there, and the one for
// monitoring.
type Ports struct {
	certs    *Certs
	trusted  *TrustedProxies
	ops      *Ops
	logger   *slog.Logger
	inForce  atomic.Pointer[portsInForce]
	letGo    context.CancelFunc
	handlers handlers
	https    net.Listener
	plain    net.Listener
	applying sync.Mutex
	grace    time.Duration
	served   atomic.Bool
}

// portsInForce is what the start or the last Apply put in force.
type portsInForce struct {
	opsHosts     *HostPolicy
	settings     PortSettings
	hostsRefused AuthorityRefusals
	opsRefused   HostSettingRefusals
	noHostLeft   bool // addresses were entered, and none of them counts
}

func (p *Ports) judged(s *PortSettings) (*Authorities, *portsInForce) {
	a, hosts := NewAuthorities(s.PublicURLs, s.Aliases)
	policy, ops := ParseHostSetting(opsHostsSetting, s.OpsHosts, WithDirectHosts(true), WithHostAllowlistLogger(p.logger))
	kept := *s
	kept.PublicURLs, kept.Aliases, kept.OpsHosts = slices.Clone(s.PublicURLs), slices.Clone(s.Aliases), slices.Clone(s.OpsHosts)
	return a, &portsInForce{
		opsHosts: policy, settings: kept, hostsRefused: hosts, opsRefused: ops,
		noHostLeft: len(a.entries) == 0 && len(hosts.PublicURLs)+len(hosts.Aliases) > 0,
	}
}

// OpenPorts opens an app's ports in the one order that works: it reads the settings, checks
// the addresses, opens the certificates and binds the ports. A step that fails closes what
// the steps before it opened. A product port answers nobody before [Ports.Run]. ctx bounds
// the opening alone: the ports stay open until Run or [Ports.Close] is over.
func OpenPorts(ctx context.Context, c *PortsConfig) (*Ports, error) {
	if !filepath.IsAbs(c.DataDir) {
		return nil, fmt.Errorf("httpserver: PortsConfig.DataDir %q is not an absolute path", c.DataDir)
	}
	p := &Ports{logger: c.Logger, grace: defaultShutdownGrace}
	// What the ports keep running outlives ctx, so that /healthz answers while the app stops.
	run, letGo := context.WithCancel(context.WithoutCancel(ctx))
	p.letGo = letGo
	opening := context.AfterFunc(ctx, letGo)
	err := p.open(run, c)
	if !opening() && err == nil {
		err = context.Cause(ctx)
	}
	if err != nil {
		return nil, errors.Join(err, p.Close())
	}
	return p, nil
}

func (p *Ports) open(ctx context.Context, c *PortsConfig) error {
	https := ListenSetting{Name: "LISTEN_ADDR", Addr: c.Addrs.HTTPS}
	plain := ListenSetting{Name: "PLAIN_LISTEN_ADDR", Addr: c.Addrs.Plain}
	ops := ListenSetting{Name: "OPS_LISTEN_ADDR", Addr: c.Addrs.Ops}
	if err := CheckListenAddrs(https, plain, ops); err != nil {
		return err
	}
	hosts, now := p.judged(&c.Settings)
	p.inForce.Store(now)
	var proxies []int
	p.trusted, proxies = NewTrustedProxies(ctx, c.Settings.TrustedProxies, c.Logger)
	p.tellRefused(now, proxies)
	var err error
	if p.certs, err = OpenCerts(ctx, CertConfig{
		Dir: filepath.Join(c.DataDir, "tls"), TrustBundleFile: filepath.Join(c.DataDir, "tls-public", "bundle.pem"),
		FixedName: c.Name + ".internal", Files: c.Settings.Files, Logger: c.Logger,
	}, hosts); err != nil {
		if ctx.Err() != nil {
			return err // the start was given up, which says nothing about the files
		}
		return fmt.Errorf("%w: %w", ErrPortsCertificates, err)
	}
	if p.https, err = ListenTLS(ctx, https, p.certs); err != nil {
		return err
	}
	if p.plain, err = Listen(ctx, plain); err != nil {
		return err
	}
	if ListenAddr(c.Addrs.Ops, "") != "" {
		if p.ops, err = ListenOps(ctx, OpsConfig{
			Metrics: p.handlers.count(c.Metrics), Healthz: p.handlers.count(c.Healthz), Readyz: p.handlers.count(c.Readyz),
			Logger: c.Logger, Setting: ops.Name, Addr: ops.Addr, HostPolicy: p.OpsHosts,
		}); err != nil {
			return err
		}
	}
	return nil
}

// tellRefused writes one line for the entries that count for nothing, by their places from 1.
func (p *Ports) tellRefused(f *portsInForce, proxies []int) {
	if len(f.hostsRefused.PublicURLs)+len(f.hostsRefused.Aliases)+len(f.opsRefused.Setting)+len(proxies) == 0 {
		return
	}
	orDefault(p.logger).Warn("httpserver.settings.refused",
		"public_urls", fromOne(f.hostsRefused.PublicURLs), "aliases", fromOne(f.hostsRefused.Aliases),
		"monitoring_names", fromOne(f.opsRefused.Setting), "trusted_proxies", fromOne(proxies))
}

func fromOne(positions []int) []int {
	places := make([]int, len(positions))
	for i, n := range positions {
		places[i] = n + 1
	}
	return places
}

// gates are those of both product ports, the HTTPS one first.
func (p *Ports) gates(s *Site) (https, plain Middleware, err error) {
	security := []SecurityOption{WithReferrerPolicy("no-referrer")}
	if s.PagePolicy == "" {
		security = append(security, WithCSP(noPagePolicy))
	} else {
		// The window that opened the page, or that it opens, cannot steer it.
		security = append(security, WithCSP(s.PagePolicy), WithCOOP("same-origin"), WithPermissionsPolicy(cmp.Or(s.PagePermissions, noDevices)))
	}
	c := GateConfig{
		Certs: p.certs, Trusted: p.trusted, CredentialNames: s.CredentialNames, Errors: s.Errors, Logger: p.logger,
		Security: security, Surfaces: s.Surfaces,
		HSTS: HSTS{MaxAge: portsHSTSMaxAge}, HomeKeys: s.HomeKeys,
	}
	https, err1 := HTTPSGate(c)
	plain, err2 := HTTPGate(c, p.https.Addr().(*net.TCPAddr).Port) //nolint:errcheck,forcetypeassert // Listen binds TCP alone
	return https, plain, errors.Join(err1, err2)
}

// server is a product port's. Every request's context ends with ctx.
func (p *Ports) server(ctx context.Context, s *Site, gate Middleware) *http.Server {
	chain := append([]Middleware{p.handlers.count, p.keepArrival}, s.Outer...)
	chain = append(chain,
		Logging(append([]LogOption{WithLogger(p.logger), WithClientIPFunc(func(r *http.Request) string { return p.trusted.arrived(r).res.IP.String() })}, s.Log...)...),
		Recoverer(append([]RecoverOption{WithRecoverLogger(p.logger), WithRecoverResponder(s.Errors)}, s.Recover...)...),
		gate)
	srv := New(Chain(s.Handler, append(chain, s.Inner...)...))
	srv.ErrorLog = log.New(errorLogWriter{logger: p.logger, level: slog.LevelWarn}, "", 0)
	srv.ReadTimeout, srv.WriteTimeout, srv.MaxHeaderBytes = portsReadTimeout, portsWriteTimeout, portsMaxHeaderBytes
	srv.BaseContext = func(net.Listener) context.Context { return ctx }
	return srv
}

type visitorKey struct{}

// keepVisitor keeps who a request comes from for its line in the log, which is written when
// the answer is out. The proxies that are trusted can be others by then.
func (p *Ports) keepVisitor(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := ClientIP(r, p.trusted.live.Load().live...)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), visitorKey{}, ip)))
	})
}

func visitorOf(r *http.Request) string {
	ip, _ := r.Context().Value(visitorKey{}).(string) // keepVisitor stands before every reader
	return ip
}

// handlers are those that run now, also when their connection is gone.
type handlers struct {
	running sync.WaitGroup
	mu      sync.Mutex
	over    bool
}

func (h *handlers) count(next http.Handler) http.Handler {
	if next == nil {
		return nil // ListenOps names what is missing
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		if h.over {
			h.mu.Unlock()
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		h.running.Add(1)
		h.mu.Unlock()
		defer h.running.Done()
		next.ServeHTTP(w, r)
	})
}

// end lets no other begin and waits for those that run.
func (h *handlers) end() {
	h.mu.Lock()
	h.over = true
	h.mu.Unlock()
	h.running.Wait()
}

// Run serves s until ctx ends or a port fails, which stops the others, and closes
// everything OpenPorts opened. The operations port answers until the others are done. A stop
// gives the open requests five seconds. Then their connections are cut and their contexts
// end, and Run returns when no handler runs any more, so that nothing is closed under one.
// It serves once.
func (p *Ports) Run(ctx context.Context, s *Site) error {
	if !p.served.CompareAndSwap(false, true) {
		return errors.New("httpserver: Ports.Run or Ports.Close was called before")
	}
	if s.Handler == nil || s.CredentialNames == nil {
		return errors.Join(errors.New("httpserver: a Site needs a Handler and CredentialNames"), p.release())
	}
	https, plain, err := p.gates(s)
	if err != nil {
		return errors.Join(err, p.release())
	}
	requests, cut := context.WithCancel(context.WithoutCancel(ctx))
	defer cut()
	drain := sync.OnceFunc(func() {
		if s.Drain != nil {
			// Its own time: with no connection open the server has stopped at once.
			within, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.grace)
			defer cancel()
			s.Drain(within)
		}
	})
	served := make([]Served, 0, 2)
	for _, one := range []struct {
		ln   net.Listener
		gate Middleware
	}{{p.https, https}, {p.plain, plain}} {
		srv := p.server(requests, s, one.gate)
		srv.RegisterOnShutdown(drain)
		served = append(served, Served{Server: srv, Listener: one.ln, Options: []RunOption{WithShutdownGrace(p.grace)}})
	}
	at := p.Addrs()
	where := []any{"https", at.HTTPS, "plain", at.Plain}
	if at.Ops != "" {
		where = append(where, "ops", at.Ops)
	}
	orDefault(p.logger).Info("httpserver.ports.opened", append(where, "detail", "The app answers at these addresses.")...)
	err = RunWithOps(ctx, p.ops, served...)
	for _, one := range served {
		_ = one.Server.Close() // the connection of a request that outlived the stop
	}
	drain() // waits for the one that runs, since it says goodbye to what cut ends
	// A WebSocket's request has no connection that Close knows, and one whose body nobody
	// reads does not see its connection go.
	cut()
	p.handlers.end()
	return errors.Join(err, p.release())
}

// Close closes the ports of an app whose start fails after OpenPorts. After Run it does
// nothing.
func (p *Ports) Close() error {
	if !p.served.CompareAndSwap(false, true) {
		return nil
	}
	return p.release()
}

// release closes what is still open, and returns when it is.
func (p *Ports) release() error {
	var errs []error
	for _, ln := range []net.Listener{p.https, p.plain} {
		if ln != nil {
			errs = append(errs, notClosedBefore(ln.Close()))
		}
	}
	if p.ops != nil && p.ops.closeLn != nil {
		errs = append(errs, notClosedBefore(p.ops.closeLn()))
	}
	p.letGo()
	if p.certs != nil {
		errs = append(errs, p.certs.Close())
	}
	if p.trusted != nil {
		errs = append(errs, p.trusted.Close())
	}
	return errors.Join(errs...)
}

// notClosedBefore drops the error of a listener that Run has served and closed.
func notClosedBefore(err error) error {
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// Addrs are the addresses the ports are bound to, Ops "" without an operations port.
func (p *Ports) Addrs() PortAddrs {
	a := PortAddrs{HTTPS: p.https.Addr().String(), Plain: p.plain.Addr().String()}
	if p.ops != nil {
		a.Ops = p.ops.Addr().String()
	}
	return a
}

// Certs is the store of the app's certificates, for its commands about the local root.
func (p *Ports) Certs() *Certs { return p.certs }

// TrustedProxies is the live set, for an app's own look at its entries. Who a request comes
// from is [Ports.Visitor].
func (p *Ports) TrustedProxies() *TrustedProxies { return p.trusted }

// OpsHosts is the live check of a Host on the operations port, for an app that opens that
// port itself before its store, with [ListenOps].
func (p *Ports) OpsHosts() *HostPolicy { return p.inForce.Load().opsHosts }

// PortsCheck tells what is wrong with some [PortSettings].
type PortsCheck struct {
	// Hosts, OpsHosts and Proxies are the entries that would count for nothing, by position.
	Hosts    AuthorityRefusals
	OpsHosts HostSettingRefusals
	Proxies  ProxyRefusals
	// LosesName is set when the person who asks came by a name the app would no longer
	// answer to, and LosesProxy when they came through a proxy it would no longer trust.
	LosesName, LosesProxy bool
}

// Check judges s but for its Files, which are for [Ports.CheckFiles], for the person whose
// request ctx belongs to, and changes nothing. Ask it before the settings are saved, so that
// nobody shuts themselves out. With the context of no request, such as for a command on the
// server, it judges the settings alone.
func (p *Ports) Check(ctx context.Context, s *PortSettings) PortsCheck {
	r := gatedRequest(ctx)
	hosts, judged := p.judged(s)
	proxies, admits := p.trusted.Check(r, s.TrustedProxies)
	return PortsCheck{
		Hosts: judged.hostsRefused, OpsHosts: judged.opsRefused, Proxies: proxies,
		LosesName: r != nil && !hosts.Admits(r), LosesProxy: !admits,
	}
}

// gatedRequest is the request that ctx belongs to, nil without one.
func gatedRequest(ctx context.Context) *http.Request {
	if g, ok := ctx.Value(gateKey{}).(*gateRequest); ok && g.from != nil {
		return g.from.WithContext(ctx)
	}
	return nil
}

// CertFilesCheck tells what is wrong with the files of a certificate from outside.
type CertFilesCheck struct {
	// Wrong is why they cannot be used, nil otherwise. It tells which files the machine has,
	// so it is for an owner alone.
	Wrong *CertFilesError
	// LosesName is set when nothing is wrong with them, and the person who asks came by a name
	// that the certificate from outside has now and would not have any more. Their browser
	// refuses the app's own there, since it remembers that the name needs a good one. The
	// address of the machine still works.
	LosesName bool
}

// CheckFiles judges f for the person whose request ctx belongs to, and changes nothing. Ask
// it before the settings are saved, and not inside the save: it reads the files, and a share
// that hangs holds it up for ten seconds. Of the files that are in force it says nothing,
// since they are a condition when they are broken. No files at all are read by nobody.
func (p *Ports) CheckFiles(ctx context.Context, f CertFiles) CertFilesCheck {
	if f == p.inForce.Load().settings.Files {
		return CertFilesCheck{}
	}
	pair, wrong := p.certs.judgeFiles(ctx, f)
	r := gatedRequest(ctx)
	return CertFilesCheck{Wrong: wrong, LosesName: wrong == nil && r != nil && r.TLS != nil && p.certs.loses(r.TLS.ServerName, pair)}
}

// Apply puts settings in force that the app has saved, on every port and from the next
// connection on. What is wrong in them counts for nothing and is a condition, as at the
// start. An error means that no certificate could be issued for the new names, and that
// nothing changed.
func (p *Ports) Apply(ctx context.Context, s *PortSettings) error {
	p.applying.Lock()
	defer p.applying.Unlock()
	hosts, next := p.judged(s)
	old := p.inForce.Load()
	if slices.Equal(s.PublicURLs, old.settings.PublicURLs) && slices.Equal(s.Aliases, old.settings.Aliases) {
		next.hostsRefused = old.hostsRefused // since when they are refused
	} else {
		issued := false
		// An error after that is the certificate's file, which tls_leaf_file_unwritten tells.
		if err := p.certs.Save(hosts, func() error { issued = true; return nil }); !issued {
			return err
		}
	}
	if slices.Equal(s.OpsHosts, old.settings.OpsHosts) {
		next.opsRefused = old.opsRefused
	}
	proxies, _ := p.trusted.Replace(s.TrustedProxies) // it fails only once the ports are closed
	p.inForce.Store(next)
	p.tellRefused(next, proxies)
	if s.Files != old.settings.Files {
		p.certs.setFiles(context.WithoutCancel(ctx), s.Files) // s is saved, whatever becomes of the request
	}
	return nil
}

// Conditions are what is wrong with the certificates, the names and the proxies now, for the
// app's one list. Their codes are [ConditionCodes].
func (p *Ports) Conditions() []health.Condition {
	var l conditionList
	f := p.certs.Facts()
	l.add("tls_root_expiring", "", f.RootFinalWindowSince, func(s *health.Facts) {
		s.SetInstant("not_after_at", f.RootNotAfter)
		s.SetText("root_fingerprint", health.Text(fmt.Sprintf("%x", f.RootFingerprint)))
	})
	l.add("tls_reissue_failed", "", f.ReissueFailedSince, nil)
	l.add("tls_leaf_file_unwritten", "", f.LeafFileUnwrittenSince, nil)
	l.add("tls_candidate_root_invalid", "", f.CandidateInvalidSince, nil)
	l.add("tls_files_failing", "", f.FilesFailedSince, func(s *health.Facts) {
		s.SetText("file", health.Text(f.FilesError.File))
		s.SetText("reason", health.Text(f.FilesError.Reason))
	})
	l.add("tls_files_expiring", "", f.FilesExpiringSince, func(s *health.Facts) {
		s.SetInstant("not_after_at", f.FilesNotAfter)
	})

	proxies := p.trusted.Refused()
	l.each("trusted_proxies_refused", "", proxies.Positions, proxies.RefusedSince)
	l.add("trusted_proxies_unverifiable", "", proxies.UnreadableSince, nil)

	now := p.inForce.Load()
	if now.noHostLeft {
		l.add("host_list_empty", "", now.hostsRefused.Since, nil)
	}
	l.each("host_list_refused", "public_url.", now.hostsRefused.PublicURLs, now.hostsRefused.Since)
	l.each("host_list_refused", "alias.", now.hostsRefused.Aliases, now.hostsRefused.Since)
	l.each("host_setting_refused", "setting.", now.opsRefused.Setting, now.opsRefused.Since)
	return l
}

type conditionList []health.Condition

// add adds the condition code when it has begun.
func (l *conditionList) add(code, id string, since time.Time, facts func(*health.Facts)) {
	if since.IsZero() {
		return
	}
	c := health.Condition{Code: code, ID: id, Since: since, Level: conditionLevel(code)}
	if facts != nil {
		facts(&c.Facts)
	}
	*l = append(*l, c)
}

// each adds code once for every position.
func (l *conditionList) each(code, prefix string, positions []int, since time.Time) {
	for _, n := range positions {
		l.add(code, prefix+strconv.Itoa(n), since, nil)
	}
}

func conditionLevel(code string) health.Level {
	for _, c := range ConditionCodes() {
		if c.Name == code {
			return c.Level
		}
	}
	return health.LevelProblem
}
