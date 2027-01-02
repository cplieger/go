package httpserver_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/slogx/capture"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpserver/v3"
)

// portsOf is an app's configuration on three free ports, its data in a folder of its own.
func portsOf(t *testing.T) *app {
	t.Helper()
	return &app{
		Metrics: okHandler(), Healthz: okHandler(), Readyz: okHandler(), Logger: discardLogger(),
		Addrs: httpserver.PortAddrs{HTTPS: freeAddr(t), Plain: freeAddr(t), Ops: freeAddr(t)}, Name: "app", DataDir: t.TempDir(),
		Handler:         http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello") }),
		CredentialNames: func() httpserver.CredentialNames { return httpserver.CredentialNames{Cookies: []string{"sid"}} },
	}
}

// app is what a test opens and serves.
type app struct {
	httpserver.Site
	httpserver.PortsConfig
}

// openPorts opens c and serves it until the test ends, or until stop is called. first is
// done between the two.
func openPorts(t *testing.T, c *app, first ...func(*httpserver.Ports)) (p *httpserver.Ports, client *running, stop func() error) {
	t.Helper()
	before := libraryGoroutines()
	p, err := httpserver.OpenPorts(t.Context(), &c.PortsConfig)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range first {
		f(p)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- p.Run(ctx, &c.Site) }()
	stop = func() error {
		cancel()
		err, open := <-served
		if open {
			close(served)
		}
		return err
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Errorf("Run = %v", err)
		}
		wantNoLibraryGoroutine(t, before)
		wantReleased(t, c.Addrs.HTTPS, c.Addrs.Plain)
		if strings.TrimSpace(c.Addrs.Ops) != "" {
			wantReleased(t, c.Addrs.Ops)
		}
	})
	b, err := os.ReadFile(filepath.Join(c.DataDir, "tls-public", "bundle.pem"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(b)
	return p, &running{pool: pool, settings: appSettings{HTTPSAddr: c.Addrs.HTTPS, PlainAddr: c.Addrs.Plain, OpsAddr: c.Addrs.Ops}}, stop
}

// An app without a logger of its own gets the default one, in every line of the ports.
func TestPorts_withoutALogger(t *testing.T) {
	rec := capture.Default(t)
	c := portsOf(t)
	c.Logger = nil
	_, _, stop := openPorts(t, c)
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if rec.Count("httpserver.ports.opened") != 1 {
		t.Error("the default logger has no line on where the app answers")
	}
}

// One line says where the app answers, also for an app that keeps its operations port itself.
func TestPorts_sayWhereTheyAre(t *testing.T) {
	for _, ops := range []bool{true, false} {
		c := portsOf(t)
		log, rec := capture.New()
		c.Logger = log
		if !ops {
			c.Addrs.Ops, c.Metrics, c.Healthz, c.Readyz = "", nil, nil, nil
			c.Settings.OpsHosts = []string{"prometheus"}
		}
		p, _, stop := openPorts(t, c)
		if !ops && (p.Addrs().Ops != "" || p.OpsHosts().Size() != 1) {
			t.Errorf("an app with an operations port of its own: Addrs().Ops %q, %d names for it, want none and 1", p.Addrs().Ops, p.OpsHosts().Size())
		}
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		var lines int
		for _, r := range rec.Records() {
			if r.Message != "httpserver.ports.opened" {
				continue
			}
			lines++
			got := map[string]string{}
			r.Attrs(func(a slog.Attr) bool { got[a.Key] = a.Value.String(); return true })
			delete(got, "detail")
			want := map[string]string{"https": c.Addrs.HTTPS, "plain": c.Addrs.Plain}
			if ops {
				want["ops"] = c.Addrs.Ops
			}
			if r.Level != slog.LevelInfo || !maps.Equal(got, want) {
				t.Errorf("%v at %v, want %v at Info", got, r.Level, want)
			}
		}
		if lines != 1 {
			t.Errorf("with an operations port %v: %d lines, want 1", ops, lines)
		}
	}
}

// Each request line of both ports names the visitor behind the proxies that are trusted at
// that moment, and an app's own answer counts instead.
func TestPorts_nameTheVisitor(t *testing.T) {
	const far = "203.0.113.9"
	for name, tt := range map[string]struct {
		own  []httpserver.LogOption
		want []string // before the proxy is trusted, while it is, and after
	}{
		"by the ports": {nil, []string{"127.0.0.1", far, "127.0.0.1"}},
		"by the app":   {[]httpserver.LogOption{httpserver.WithClientIPFunc(func(*http.Request) string { return "mine" })}, []string{"mine", "mine", "mine"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := portsOf(t)
			log, rec := capture.New()
			c.Logger, c.Log = log, tt.own
			p, app, stop := openPorts(t, c)
			var want []string
			for i, proxies := range [][]string{nil, {"127.0.0.1"}, nil} {
				if err := p.Apply(t.Context(), &httpserver.PortSettings{TrustedProxies: proxies}); err != nil {
					t.Fatal(err)
				}
				for _, url := range []string{app.https("/"), app.plain("/")} {
					app.send(t, http.MethodGet, url, "", "X-Forwarded-For", far, "X-Forwarded-Proto", "https")
					want = append(want, tt.want[i])
				}
			}
			if err := stop(); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range rec.Records() {
				if r.Message != "httpserver.request.answered" {
					continue
				}
				r.Attrs(func(a slog.Attr) bool {
					if a.Key == "client_ip" {
						got = append(got, a.Value.String())
					}
					return true
				})
			}
			if !slices.Equal(got, want) {
				t.Errorf("the lines name %v, want %v", got, want)
			}
		})
	}
}

// The line of a request that is still open names who it came from, whoever is trusted by the
// time it is answered, and whatever the app does to its headers.
func TestPorts_nameTheVisitorAsItCame(t *testing.T) {
	c := portsOf(t)
	log, rec := capture.New()
	c.Logger = log
	c.Settings.TrustedProxies = []string{"127.0.0.1"}
	came, goOn := make(chan struct{}), make(chan struct{})
	c.Handler = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-Forwarded-For")
		close(came)
		<-goOn
	})
	p, app, stop := openPorts(t, c)
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.send(t, http.MethodGet, app.https("/"), "", "X-Forwarded-For", "203.0.113.9", "X-Forwarded-Proto", "https")
	}()
	<-came
	if err := p.Apply(t.Context(), &httpserver.PortSettings{}); err != nil {
		t.Error(err)
	}
	close(goOn)
	<-done
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !rec.HasAttr("httpserver.request.answered", "client_ip", "203.0.113.9") {
		t.Errorf("the log says %q, want the visitor that the proxy named", rec.Messages())
	}
}

// signIn has the fields of access.ClientAddr. Visitor turns into it only while both have the
// same ones.
type signIn struct {
	Peer      netip.Addr
	Forwarded netip.Addr
	Direct    bool
	Secure    bool
}

func TestPorts_Visitor(t *testing.T) {
	const far = "203.0.113.9"
	home, visitor := netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr(far)
	proxied := []string{"X-Forwarded-For", far, "X-Forwarded-Proto", "https"}
	for name, tt := range map[string]struct {
		trusted []string
		plain   bool // to the HTTP port
		headers []string
		want    signIn
	}{
		"nobody between":                      {nil, false, nil, signIn{Peer: home, Direct: true, Secure: true}},
		"a proxy that nobody named":           {nil, false, proxied, signIn{Peer: home, Secure: true}},
		"only a word of a proxy":              {nil, false, []string{"Via", "1.1 x"}, signIn{Peer: home, Secure: true}},
		"a trusted proxy":                     {[]string{"127.0.0.1"}, false, proxied, signIn{Peer: home, Forwarded: visitor, Secure: true}},
		"a trusted proxy to the HTTP port":    {[]string{"127.0.0.1"}, true, proxied, signIn{Peer: home, Forwarded: visitor, Secure: true}},
		"a trusted proxy that names nobody":   {[]string{"127.0.0.1"}, false, proxied[2:], signIn{Peer: home, Secure: true}},
		"a neighbour of the proxy, by itself": {[]string{"127.0.0.0/8"}, false, nil, signIn{Peer: home, Secure: true}},
		"a trusted proxy that says nothing":   {[]string{"127.0.0.1"}, false, nil, signIn{Peer: home}},
	} {
		t.Run(name, func(t *testing.T) {
			c := portsOf(t)
			c.Settings.TrustedProxies = tt.trusted
			var p *httpserver.Ports
			got := make(chan signIn, 2)
			look := func(r *http.Request) { got <- signIn(p.Visitor(r)) }
			c.Outer = []httpserver.Middleware{func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					look(r)
					// Between here and the gate somebody saves other proxies.
					if err := p.Apply(r.Context(), &httpserver.PortSettings{TrustedProxies: []string{"192.0.2.1"}}); err != nil {
						t.Error(err)
					}
					next.ServeHTTP(w, r)
				})
			}}
			c.Handler = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				r.Header.Set("X-Forwarded-For", "198.51.100.1")
				look(r)
			})
			_, app, _ := openPorts(t, c, func(open *httpserver.Ports) { p = open })
			url := app.https("/")
			if tt.plain {
				url = app.plain("/")
			}
			resp := app.send(t, http.MethodGet, url, "", tt.headers...)
			if first := <-got; first != tt.want {
				t.Errorf("before the log: %+v, want %+v", first, tt.want)
			}
			if !tt.want.Secure { // the gate refuses it
				if resp.StatusCode != http.StatusBadRequest || len(got) != 0 {
					t.Errorf("the port answers %d and asks the app %d times, want 400 and never", resp.StatusCode, len(got))
				}
				return
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("the port answers %d %s", resp.StatusCode, resp.Body)
			}
			if last := <-got; last != tt.want {
				t.Errorf("in the handler: %+v, want %+v", last, tt.want)
			}
		})
	}
}

// A request that came by no port, such as one of a test or of the operations port.
func TestPorts_Visitor_ofAnotherRequest(t *testing.T) {
	c := portsOf(t)
	c.Settings.TrustedProxies = []string{"192.0.2.1"}
	p, _, _ := openPorts(t, c)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://app.internal/", http.NoBody)
	r.Header.Set("X-Forwarded-For", "203.0.113.9")
	if got, want := signIn(p.Visitor(r)), (signIn{Peer: netip.MustParseAddr("192.0.2.1"), Forwarded: netip.MustParseAddr("203.0.113.9")}); got != want {
		t.Errorf("Visitor = %+v, want %+v", got, want)
	}
}

func TestPorts_whatEachAnswers(t *testing.T) {
	c := portsOf(t)
	var order []string
	step := func(name string) httpserver.Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, name)
				next.ServeHTTP(w, r)
			})
		}
	}
	c.Outer, c.Inner = []httpserver.Middleware{step("outer")}, []httpserver.Middleware{step("inner")}
	p, app, _ := openPorts(t, c)
	if got := p.Addrs(); got != c.Addrs {
		t.Errorf("Addrs = %+v, want %+v", got, c.Addrs)
	}

	resp := app.send(t, http.MethodGet, app.https("/hello"), "")
	if resp.StatusCode != http.StatusOK || string(resp.Body) != "hello" || !slices.Equal(order, []string{"outer", "inner"}) {
		t.Errorf("HTTPS: %d %q through %q", resp.StatusCode, resp.Body, order)
	}
	for name, want := range map[string]string{
		"Content-Security-Policy":   "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
		"Referrer-Policy":           "no-referrer",
		"Strict-Transport-Security": "max-age=31536000",
	} {
		if got := resp.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if err := app.handshake(t, "app.internal"); err != nil {
		t.Errorf("the certificate does not name app.internal: %v", err)
	}
	if resp := app.send(t, http.MethodGet, app.plain("/hello"), ""); resp.StatusCode != http.StatusPermanentRedirect {
		t.Errorf("the plain port: %d, want 308", resp.StatusCode)
	}
	if resp := app.send(t, http.MethodGet, "http://"+c.Addrs.Ops+"/readyz", ""); resp.StatusCode != http.StatusOK {
		t.Errorf("the operations port: %d, want 200", resp.StatusCode)
	}
}

func TestPorts_thePageOfAnApp(t *testing.T) {
	const page = "default-src 'self'"
	for name, c := range map[string]struct {
		policy, permissions, wantPermissions, wantOpener string
	}{
		"an app with a page":            {policy: page, wantPermissions: "camera=(), microphone=(), geolocation=()", wantOpener: "same-origin"},
		"a page that takes dictation":   {policy: page, permissions: "microphone=(self)", wantPermissions: "microphone=(self)", wantOpener: "same-origin"},
		"an app that answers data only": {permissions: "microphone=(self)"},
	} {
		t.Run(name, func(t *testing.T) {
			a := portsOf(t)
			a.PagePolicy, a.PagePermissions = c.policy, c.permissions
			_, app, _ := openPorts(t, a)
			got := app.send(t, http.MethodGet, app.https("/"), "").Header
			if c.policy != "" && got.Get("Content-Security-Policy") != c.policy {
				t.Errorf("Content-Security-Policy = %q, want %q", got.Get("Content-Security-Policy"), c.policy)
			}
			if got.Get("Permissions-Policy") != c.wantPermissions || got.Get("Cross-Origin-Opener-Policy") != c.wantOpener {
				t.Errorf("Permissions-Policy %q and Cross-Origin-Opener-Policy %q, want %q and %q",
					got.Get("Permissions-Policy"), got.Get("Cross-Origin-Opener-Policy"), c.wantPermissions, c.wantOpener)
			}
		})
	}
}

func TestOpenPorts_aStepThatFailsLeavesNothing(t *testing.T) {
	ended, end := context.WithCancel(context.Background())
	end()
	for name, edit := range map[string]func(*testing.T, *app) context.Context{
		"a data folder without root": func(_ *testing.T, c *app) context.Context { c.DataDir = "data"; return t.Context() },
		"two ports on one address":   func(_ *testing.T, c *app) context.Context { c.Addrs.Plain = c.Addrs.HTTPS; return t.Context() },
		"a name no certificate has":  func(_ *testing.T, c *app) context.Context { c.Name = "not a name"; return t.Context() },
		"an operations port in use":  func(t *testing.T, c *app) context.Context { c.Addrs.Ops = heldAddr(t); return t.Context() },
		"a start that was given up":  func(*testing.T, *app) context.Context { return ended },
	} {
		t.Run(name, func(t *testing.T) {
			c := portsOf(t)
			ops := c.Addrs.Ops
			ctx := edit(t, c)
			before := libraryGoroutines()
			p, err := httpserver.OpenPorts(ctx, &c.PortsConfig)
			if err == nil || p != nil || errors.Is(err, httpserver.ErrPortsCertificates) != (name == "a name no certificate has") {
				t.Fatalf("OpenPorts = %v, %v", p, err)
			}
			wantNoLibraryGoroutine(t, before)
			wantReleased(t, c.Addrs.HTTPS, c.Addrs.Plain, ops)
		})
	}
}

// An app that opened its ports and then fails to start closes them, and the context of the
// start says nothing about ports that are open.
func TestPorts_closeWithoutRun(t *testing.T) {
	c := portsOf(t)
	before := libraryGoroutines()
	ctx, end := context.WithCancel(t.Context())
	p, err := httpserver.OpenPorts(ctx, &c.PortsConfig)
	if err != nil {
		t.Fatal(err)
	}
	end()
	for _, addr := range []string{c.Addrs.HTTPS, c.Addrs.Ops} {
		conn, err := net.Dial("tcp", addr)
		if err != nil {
			t.Errorf("the end of the start's context closed a port: %v", err)
			continue
		}
		_ = conn.Close()
	}
	for range 2 {
		if err := p.Close(); err != nil {
			t.Errorf("Close = %v", err)
		}
	}
	if err := p.Run(t.Context(), &c.Site); err == nil {
		t.Error("Run after Close = nil")
	}
	// An app that says why its store does not open takes the same ports again afterwards.
	again, err := httpserver.OpenPorts(t.Context(), &c.PortsConfig)
	if err != nil {
		t.Fatalf("the same ports a second time: %v", err)
	}
	if err := again.Run(t.Context(), &httpserver.Site{Handler: c.Handler}); err == nil {
		t.Error("Run without CredentialNames = nil")
	}
	wantNoLibraryGoroutine(t, before)
	wantReleased(t, c.Addrs.HTTPS, c.Addrs.Plain, c.Addrs.Ops)
}

// The stop calls Drain once while /healthz answers, and what Drain ends is not cut.
func TestPorts_theStop(t *testing.T) {
	c := portsOf(t)
	held, let := make(chan struct{}), make(chan struct{})
	c.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(held)
		<-let
		_, _ = io.WriteString(w, "the answer")
	})
	drains, health := 0, 0
	var app *running
	c.Drain = func(context.Context) {
		drains++
		health = app.send(t, http.MethodGet, "http://"+c.Addrs.Ops+"/healthz", "").StatusCode
		close(let)
	}
	_, app, stop := openPorts(t, c)
	answer := make(chan string, 1)
	go func() { answer <- string(app.send(t, http.MethodGet, app.https("/"), "").Body) }()
	<-held
	if err := stop(); err != nil {
		t.Errorf("Run = %v", err)
	}
	if got := <-answer; got != "the answer" {
		t.Errorf("the held request got %q", got)
	}
	if drains != 1 || health != http.StatusOK {
		t.Errorf("Drain ran %d times, /healthz said %d meanwhile; want 1 and 200", drains, health)
	}
}

// Run waits for Drain, which keeps its time when no connection is open and the server
// stops at once.
func TestPorts_theStopWaitsForDrain(t *testing.T) {
	c := portsOf(t)
	over := false
	c.Drain = func(ctx context.Context) {
		if at, ok := ctx.Deadline(); !ok || time.Until(at) < 4*time.Second || time.Until(at) > 5*time.Second {
			t.Errorf("Drain has until %v", at)
		}
		select {
		case <-ctx.Done():
			t.Errorf("Drain lost its time: %v", ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
		over = true
	}
	_, _, stop := openPorts(t, c)
	if err := stop(); err != nil || !over {
		t.Errorf("Run = %v before the end of Drain", err)
	}
}

// Drain says goodbye to a WebSocket while its request still lives, and the request ends
// after it. The server knows nothing of such a connection any more.
func TestPorts_aWebSocketLivesUntilDrainIsOver(t *testing.T) {
	c := portsOf(t)
	begun, ended := make(chan struct{}), make(chan struct{})
	c.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("Hijack: %v", err)
			return
		}
		defer conn.Close()
		close(begun)
		<-r.Context().Done()
		close(ended)
	})
	c.Drain = func(context.Context) {
		select {
		case <-ended:
			t.Error("the request ended before Drain could say goodbye")
		case <-time.After(200 * time.Millisecond):
		}
	}
	_, app, stop := openPorts(t, c)
	conn, err := tls.Dial("tcp", c.Addrs.HTTPS, &tls.Config{RootCAs: app.pool, ServerName: "localhost"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	<-begun
	if err := stop(); err != nil {
		t.Errorf("Run = %v", err)
	}
	select {
	case <-ended:
	default:
		t.Error("Run returned under the WebSocket's handler")
	}
}

// A handler that outlives the stop loses its connection, and Run waits for it: the app
// closes its store after Run.
func TestPorts_aHandlerThatOutlivesTheStop(t *testing.T) {
	c := portsOf(t)
	begun, cut, over := make(chan struct{}), make(chan struct{}), false
	c.Handler = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(begun)
		<-r.Context().Done()
		close(cut)
		time.Sleep(50 * time.Millisecond)
		over = true
	})
	_, app, stop := openPorts(t, c, func(p *httpserver.Ports) { httpserver.SetPortsGrace(p, 100*time.Millisecond) })
	conn, err := tls.Dial("tcp", c.Addrs.HTTPS, &tls.Config{RootCAs: app.pool, ServerName: "localhost"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// The server reads no body the handler leaves alone, so it cannot see that the connection is gone.
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Length: 9\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	<-begun
	err = stop()
	if !errors.Is(err, httpserver.ErrShutdownGraceExpired) {
		t.Errorf("Run = %v, want ErrShutdownGraceExpired", err)
	}
	select {
	case <-cut:
	default:
		t.Error("the request's context did not end")
	}
	if !over {
		t.Error("Run returned under a running handler")
	}
}

func TestPorts_theLimits(t *testing.T) {
	c := portsOf(t)
	p, app, _ := openPorts(t, c)
	if got := app.send(t, http.MethodGet, app.https("/"), "", "X-Long", strings.Repeat("a", 80<<10)).StatusCode; got != http.StatusRequestHeaderFieldsTooLarge {
		t.Errorf("80 KiB of header: %d, want 431", got)
	}
	for _, s := range []*http.Server{httpserver.PortServer(p, &c.Site)} {
		if s.ReadHeaderTimeout != 10*time.Second || s.ReadTimeout != 30*time.Second || s.WriteTimeout != time.Minute || s.ErrorLog == nil {
			t.Errorf("header %v, body %v, answer %v, a log for net/http: %v", s.ReadHeaderTimeout, s.ReadTimeout, s.WriteTimeout, s.ErrorLog != nil)
		}
	}
}

func TestPortsApply_everyReaderAtOnce(t *testing.T) {
	c := portsOf(t)
	p, app, _ := openPorts(t, c)
	ask := func(host string) int { return app.send(t, http.MethodGet, app.https("/"), host).StatusCode }
	ops := func() int {
		return app.send(t, http.MethodGet, "http://"+c.Addrs.Ops+"/healthz", "prometheus.example").StatusCode
	}
	if ask("app.example") != http.StatusForbidden || ops() != http.StatusForbidden {
		t.Fatal("the new names are answered before they are applied")
	}
	next := httpserver.PortSettings{
		Aliases: []string{"https://app.example"}, OpsHosts: []string{"prometheus.example"}, TrustedProxies: []string{"192.0.2.9"},
	}
	if err := p.Apply(t.Context(), &next); err != nil {
		t.Fatal(err)
	}
	if ask("app.example") != http.StatusOK || ops() != http.StatusOK || len(p.TrustedProxies().Live()) != 1 {
		t.Error("the settings did not reach every port")
	}
	if err := app.handshake(t, "app.example"); err != nil {
		t.Errorf("the certificate does not have the new name: %v", err)
	}

	// Without a change of the names the certificate stays the same.
	served := p.Certs().ServingFingerprint()
	next.OpsHosts = nil
	if err := p.Apply(t.Context(), &next); err != nil || p.Certs().ServingFingerprint() != served || ops() != http.StatusForbidden {
		t.Errorf("Apply = %v; the certificate changed, or the operations port kept its name", err)
	}
}

// A pair that breaks between its check and here is a condition, and one that works is used
// although the request that saved it is over.
func TestPortsApply_aCertificateFromOutside(t *testing.T) {
	c := portsOf(t)
	p, app, _ := openPorts(t, c)
	next := httpserver.PortSettings{Files: httpserver.CertFiles{Certificate: filepath.Join(c.DataDir, "fullchain.pem"), Key: filepath.Join(c.DataDir, "privkey.pem")}}
	if got := p.CheckFiles(t.Context(), next.Files).Wrong; got == nil || got.Reason != "missing" {
		t.Errorf("CheckFiles of files that are not there = %v", got)
	}
	if err := p.Apply(t.Context(), &next); err != nil {
		t.Fatal(err)
	}
	if got := p.Conditions(); len(got) != 1 || got[0].Code != "tls_files_failing" {
		t.Errorf("Conditions = %v, want tls_files_failing at once", got)
	}

	cert, key := httpserver.PEMPair(t, time.Now().Add(-time.Hour), 90, "app.example")
	for name, text := range map[string]string{next.Files.Certificate: cert, next.Files.Key: key} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := p.CheckFiles(t.Context(), next.Files).Wrong; got != nil {
		t.Errorf("CheckFiles of good files = %v", got)
	}
	if err := errors.Join(p.Apply(t.Context(), &httpserver.PortSettings{}), app.handshake(t, "app.internal")); err != nil {
		t.Fatal(err)
	}
	over, end := context.WithCancel(t.Context())
	end()
	if err := p.Apply(over, &next); err != nil || len(p.Conditions()) != 0 {
		t.Errorf("Apply = %v, conditions %v", err, p.Conditions())
	}
	if !httpserver.FromOutside(t, p.Certs(), "app.example") {
		t.Error("app.example does not get the certificate from outside")
	}

	by := func(name string) context.Context {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "https://"+name+"/", http.NoBody)
		r.TLS.ServerName = name
		return httpserver.WithRequest(r)
	}
	if !p.CheckFiles(by("app.example"), httpserver.CertFiles{}).LosesName {
		t.Error("a browser that remembers app.example is shut out, and CheckFiles does not say so")
	}
	if p.CheckFiles(by("app.example"), next.Files).LosesName || p.CheckFiles(by("app.internal"), httpserver.CertFiles{}).LosesName {
		t.Error("CheckFiles warns of a certificate that stays, or of a name that never had it")
	}
	mistyped := httpserver.CertFiles{Certificate: next.Files.Certificate + "x", Key: next.Files.Key}
	if got := p.CheckFiles(by("app.example"), mistyped); got.LosesName || got.Wrong == nil || got.Wrong.Reason != "missing" {
		t.Errorf("CheckFiles of a mistyped path = %+v, want the file and not the name", got)
	}
	if err := os.Remove(next.Files.Key); err != nil {
		t.Fatal(err)
	}
	if got := p.CheckFiles(by("app.example"), next.Files); got.LosesName || got.Wrong != nil {
		t.Errorf("CheckFiles blames a save that leaves the files as they are for a file that is gone: %+v", got)
	}
}

func TestPortsCheck(t *testing.T) {
	c := portsOf(t)
	c.Settings = httpserver.PortSettings{Aliases: []string{"https://app.example"}, TrustedProxies: []string{"127.0.0.1"}}
	var p *httpserver.Ports
	var next httpserver.PortSettings
	var got httpserver.PortsCheck
	c.Handler = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = p.Check(r.Context(), &next) })
	p, app, _ := openPorts(t, c)

	throughProxy := []string{"X-Forwarded-For", "192.0.2.7", "X-Forwarded-Proto", "https"}
	next = c.Settings
	if app.send(t, http.MethodGet, app.plain("/"), "app.example", throughProxy...); got.LosesName || got.LosesProxy {
		t.Errorf("the settings in force: %+v", got)
	}
	next = httpserver.PortSettings{Aliases: []string{"https://other.example", "nothing"}, OpsHosts: []string{"a b"}, TrustedProxies: []string{"proxy"}}
	app.send(t, http.MethodGet, app.plain("/"), "app.example", throughProxy...)
	if !got.LosesName || !got.LosesProxy {
		t.Errorf("a save that shuts its author out: %+v", got)
	}
	if !slices.Equal(got.Hosts.Aliases, []int{1}) || !slices.Equal(got.OpsHosts.Setting, []int{0}) || !slices.Equal(got.Proxies.Positions, []int{0}) {
		t.Errorf("the refused entries: %+v", got)
	}
	if got := p.Check(t.Context(), &next); got.LosesName || got.LosesProxy || len(got.Hosts.Aliases) != 1 {
		t.Errorf("Check without a request: %+v", got)
	}
	if got := app.send(t, http.MethodGet, app.plain("/"), "app.example", throughProxy...).StatusCode; got != http.StatusOK {
		t.Errorf("Check changed the names in force: %d", got)
	}
}

func TestPortsConditions(t *testing.T) {
	c := portsOf(t)
	c.Addrs.Ops = " " // blank, as an empty line in a file of settings
	c.Settings = httpserver.PortSettings{
		PublicURLs: []string{"http://app.example"}, Aliases: []string{"nothing", ""}, OpsHosts: []string{"a b"}, TrustedProxies: []string{"192.0.2.9", "proxy"},
		Files: httpserver.CertFiles{Certificate: "/nowhere/fullchain.pem", Key: "/nowhere/privkey.pem"},
	}
	log, rec := capture.New()
	c.Logger = log
	p, _, _ := openPorts(t, c)
	const line = "httpserver.settings.refused"
	for key, want := range map[capture.AttrName]string{"public_urls": "[1]", "aliases": "[1]", "monitoring_names": "[1]", "trusted_proxies": "[2]"} {
		if !rec.HasAttr(line, key, want) {
			t.Errorf("the log does not say %s=%s: %q", key, want, rec.Messages())
		}
	}
	codes := httpserver.ConditionCodes()
	var got []string
	for _, cond := range p.Conditions() {
		if err := codes.Check(cond); err != nil {
			t.Error(err)
		}
		if time.Since(cond.Since) > time.Hour {
			t.Errorf("%s began at %v", cond.Code, cond.Since)
		}
		got = append(got, strings.TrimRight(cond.Code+" "+cond.ID, " "))
	}
	slices.Sort(got)
	want := []string{
		"host_list_empty", "host_list_refused alias.0", "host_list_refused public_url.0", "host_setting_refused setting.0",
		"tls_files_failing", "trusted_proxies_refused 1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("Conditions = %q, want %q", got, want)
	}

	if got := p.Addrs().Ops; got != "" {
		t.Errorf("Addrs().Ops = %q", got)
	}
	if err := p.Apply(t.Context(), &httpserver.PortSettings{}); err != nil {
		t.Fatal(err)
	}
	if got := p.Conditions(); len(got) != 0 {
		t.Errorf("after the settings are empty: %v", got)
	}
}

// Every condition's level is its code's, so an app has nothing to add.
func TestPortsConditions_theirLevels(t *testing.T) {
	c := portsOf(t)
	c.Settings.TrustedProxies, c.Settings.Aliases = []string{"proxy"}, []string{"https://app.example", "nothing"}
	p, _, _ := openPorts(t, c)
	got := map[string]health.Level{}
	for _, cond := range p.Conditions() {
		got[cond.Code] = cond.Level
	}
	if want := map[string]health.Level{"trusted_proxies_refused": health.LevelProblem, "host_list_refused": health.LevelWarning}; !maps.Equal(got, want) {
		t.Errorf("Conditions = %v, want %v: one name still counts", got, want)
	}
}

// What net/http itself complains about goes to the app's own log.
func TestPorts_theComplaintsOfTheServer(t *testing.T) {
	c := portsOf(t)
	log, rec := capture.New()
	c.Logger = log
	_, _, stop := openPorts(t, c)
	conn, err := net.Dial("tcp", c.Addrs.HTTPS)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\n\r\n")
	_, _ = io.Copy(io.Discard, conn)
	_ = conn.Close()
	if err := stop(); err != nil {
		t.Error(err)
	}
	if rec.CountLevel(slog.LevelWarn, "http: TLS handshake error from ") != 1 {
		t.Errorf("the app's log has %q, want the failed handshake as WARN", rec.Messages())
	}
}

func ExampleOpenPorts() {
	dir, _ := os.MkdirTemp("", "ports")
	defer func() { _ = os.RemoveAll(dir) }()
	ok := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}) // health.CheckHandler and a metrics registry in an app
	ports, err := httpserver.OpenPorts(context.Background(), &httpserver.PortsConfig{
		Name:    "app",
		DataDir: dir,
		Addrs:   httpserver.PortAddrs{HTTPS: "127.0.0.1:0", Plain: "127.0.0.1:0", Ops: "127.0.0.1:0"},
		Metrics: ok, Healthz: ok, Readyz: ok,
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		fmt.Println("the ports do not open:", err)
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Millisecond) // signal.NotifyContext in an app
	defer stop()
	err = ports.Run(ctx, &httpserver.Site{
		Handler:         ok,
		CredentialNames: func() httpserver.CredentialNames { return httpserver.CredentialNames{Cookies: []string{"sid"}} },
	})
	fmt.Println("stopped:", err)
	// Output: stopped: <nil>
}
