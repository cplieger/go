package httpserver_test

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// httpRigConfig is what a test varies about HTTPGate under test.
type httpRigConfig struct {
	edit       func(*httpserver.GateConfig)
	trusted    []string
	gateways   []string
	publicURLs []string
	httpsPort  int
	unreadable bool
}

// httpRig is HTTPGate below Logging and Recoverer on a plain listener, with
// a surface at /torznab answered by torznabRefuse.
type httpRig struct {
	metrics chan httpserver.RequestMetric
	logs    *captureHandler
	certs   *testCerts
	reached atomic.Int32
	refused atomic.Int32
	addr    string
}

// testPeerHeader names the address a test request claims as its socket peer.
// The rig rewrites RemoteAddr from it above the gate, since a test can dial
// only from loopback.
const testPeerHeader = "X-Test-Peer"

func newHTTPGateRig(t *testing.T, o httpRigConfig) *httpRig {
	t.Helper()
	c := newTestCerts(t, o.publicURLs...)
	rig := &httpRig{certs: c, metrics: make(chan httpserver.RequestMetric, 64), logs: &captureHandler{}}
	mux := http.NewServeMux()
	reach := func(w http.ResponseWriter, r *http.Request) {
		rig.reached.Add(1)
		entry, ok := httpserver.MatchedAuthority(r.Context())
		w.Header().Set("X-Entry", entry)
		w.Header().Set("X-Entry-Ok", strconv.FormatBool(ok))
		w.Header().Set("X-Https", strconv.FormatBool(httpserver.CountsAsHTTPS(r.Context())))
	}
	mux.HandleFunc("GET /items/{id}", reach)
	mux.HandleFunc("/items", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		reach(w, r)
	})
	mux.HandleFunc("GET /torznab/{op}", reach)
	mux.HandleFunc("GET /torznab/boom/{id}", func(http.ResponseWriter, *http.Request) {
		rig.reached.Add(1)
		panic("boom")
	})
	gateways := make([]netip.Addr, 0, len(o.gateways))
	for _, g := range o.gateways {
		gateways = append(gateways, netip.MustParseAddr(g))
	}
	trusted := httpserver.NewTrustedProxiesStatic(o.trusted, gateways)
	if o.unreadable {
		trusted = httpserver.NewTrustedProxiesUnreadable(o.trusted)
	}
	cfg := httpserver.GateConfig{
		Certs:   c.Certs,
		Trusted: trusted,
		CredentialNames: func() httpserver.CredentialNames {
			return httpserver.CredentialNames{Cookies: []string{"sid"}, QueryParams: []string{"apikey", "token"}}
		},
		Surfaces: []httpserver.ProtocolSurface{{
			Prefix: "/torznab", Credentials: []string{"apikey"},
			Refuse: func(w http.ResponseWriter, _ *http.Request, code errcode.Code) {
				rig.refused.Add(1)
				_, _ = io.WriteString(w, `<error code="100" description="`+string(code)+`"/>`)
			},
		}},
		HSTS:   httpserver.HSTS{MaxAge: gateYear},
		Logger: discardLogger(),
	}
	if o.edit != nil {
		o.edit(&cfg)
	}
	port := o.httpsPort
	if port == 0 {
		port = 8443
	}
	gate, err := httpserver.HTTPGate(cfg, port)
	if err != nil {
		t.Fatalf("HTTPGate: %v", err)
	}
	peerAs := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if p := r.Header.Get(testPeerHeader); p != "" {
				r.RemoteAddr = net.JoinHostPort(p, "40000")
				r.Header.Del(testPeerHeader)
			}
			next.ServeHTTP(w, r)
		})
	}
	h := httpserver.Chain(mux,
		httpserver.Logging(
			httpserver.WithLogger(slog.New(rig.logs)),
			httpserver.WithTemplatePathsUnder("/torznab"),
			httpserver.WithRecordRouteMetric(func(m httpserver.RequestMetric) { rig.metrics <- m }),
		),
		httpserver.Recoverer(httpserver.WithRecoverLogger(discardLogger())),
		peerAs,
		gate,
	)
	ln, err := httpserver.Listen(t.Context(), httpserver.ListenSetting{Name: "PLAIN_LISTEN_ADDR", Addr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	serveUntilCleanup(t, ln, h)
	rig.addr = ln.Addr().String()
	return rig
}

func (g *httpRig) request(t *testing.T, method, path string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "http://"+g.addr+path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// do sends req on a fresh connection, never following a redirect.
func (g *httpRig) do(t *testing.T, req *http.Request) *gateAnswer {
	t.Helper()
	tr := &http.Transport{}
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	return readAnswer(t, resp)
}

func (g *httpRig) metric(t *testing.T) httpserver.RequestMetric {
	t.Helper()
	return (&gateRig{metrics: g.metrics}).metric(t)
}

func TestHTTPGateRefusesItsWiringErrors(t *testing.T) {
	c := newTestCerts(t)
	good := func() httpserver.GateConfig {
		return httpserver.GateConfig{
			Certs: c.Certs, Trusted: httpserver.NewTrustedProxiesStatic(nil, nil),
			CredentialNames: func() httpserver.CredentialNames {
				return httpserver.CredentialNames{QueryParams: []string{"apikey"}}
			},
			Surfaces: []httpserver.ProtocolSurface{{
				Prefix: "/torznab", Credentials: []string{"apikey"},
				Refuse: func(http.ResponseWriter, *http.Request, errcode.Code) {},
			}},
			HSTS: httpserver.HSTS{MaxAge: gateYear}, Logger: discardLogger(),
		}
	}
	for _, tc := range []struct {
		edit func(*httpserver.GateConfig)
		name string
		want string
		port int
	}{
		{name: "port 0", port: 0, want: "0"},
		{name: "port -1", port: -1, want: "-1"},
		{name: "port 65536", port: 65536, want: "65536"},
		{name: "a nil Certs", port: 443, edit: func(g *httpserver.GateConfig) { g.Certs = nil }, want: "GateConfig.Certs"},
		{name: "a nil Trusted", port: 443, edit: func(g *httpserver.GateConfig) { g.Trusted = nil }, want: "GateConfig.Trusted"},
		{name: "an HSTS policy under one year", port: 443, edit: func(g *httpserver.GateConfig) { g.HSTS.MaxAge = gateYear / 2 }, want: "GateConfig.HSTS"},
		{name: "a surface with a nil Refuse", port: 443, edit: func(g *httpserver.GateConfig) { g.Surfaces[0].Refuse = nil }, want: "GateConfig.Surfaces[0]"},
		{name: "a surface credential outside QueryParams", port: 443, edit: func(g *httpserver.GateConfig) {
			g.Surfaces[0].Credentials = []string{"apikey", "key"}
		}, want: "GateConfig.Surfaces[0]"},
		{name: "a non-token cookie name", port: 443, edit: func(g *httpserver.GateConfig) {
			g.CredentialNames = func() httpserver.CredentialNames {
				return httpserver.CredentialNames{Cookies: []string{"a;b"}, QueryParams: []string{"apikey"}}
			}
		}, want: "Cookies[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := good()
			if tc.edit != nil {
				tc.edit(&cfg)
			}
			mw, err := httpserver.HTTPGate(cfg, tc.port)
			if err == nil || mw != nil {
				t.Fatalf("HTTPGate = %v, %v; want no gate and an error", mw != nil, err)
			}
			if !strings.Contains(err.Error(), "httpserver: HTTPGate") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q, want it to name HTTPGate and %q", err, tc.want)
			}
		})
	}
	for _, port := range []int{1, 443, 65535} {
		t.Run("port "+strconv.Itoa(port)+" builds", func(t *testing.T) {
			if mw, err := httpserver.HTTPGate(good(), port); err != nil || mw == nil {
				t.Fatalf("HTTPGate = %v, %v; want a gate", mw != nil, err)
			}
		})
	}
	t.Run("HTTPSGate ignores Refuse and the surface credentials", func(t *testing.T) {
		cfg := good()
		cfg.Surfaces[0].Refuse, cfg.Surfaces[0].Credentials = nil, []string{"key"}
		if _, err := httpserver.HTTPSGate(cfg); err != nil {
			t.Fatalf("HTTPSGate: %v", err)
		}
	})
}

func TestHTTPGateRedirectsToTheMatchedEntry(t *testing.T) {
	rig := newHTTPGateRig(t, httpRigConfig{publicURLs: []string{"https://app.example", "https://other.example:9443"}})
	for _, tc := range []struct {
		host, path, want string
		method           string
	}{
		{method: http.MethodGet, host: "app.example", path: "/items/1?q=a%20b&x=1", want: "https://app.example:8443/items/1?q=a%20b&x=1"},
		{method: http.MethodHead, host: "APP.example:80", path: "/items/1", want: "https://app.example:8443/items/1"},
		{method: http.MethodGet, host: "other.example:9443", path: "/", want: "https://other.example:8443/"},
		{method: http.MethodGet, host: "localhost:8080", path: "/x", want: "https://localhost:8443/x"},
		{method: http.MethodGet, host: "192.0.2.7:8080", path: "/x", want: "https://192.0.2.7:8443/x"},
		{method: http.MethodGet, host: "[2001:db8::7]:8080", path: "/x", want: "https://[2001:db8::7]:8443/x"},
		{method: http.MethodGet, host: "app.example", path: "//evil.example/x", want: "https://app.example:8443//evil.example/x"},
	} {
		t.Run(tc.method+" "+tc.host+tc.path, func(t *testing.T) {
			req := rig.request(t, tc.method, tc.path)
			req.Host = tc.host
			resp := rig.do(t, req)
			if resp.StatusCode != http.StatusPermanentRedirect || resp.Header.Get("Location") != tc.want {
				t.Fatalf("status %d Location %q, want 308 to %q", resp.StatusCode, resp.Header.Get("Location"), tc.want)
			}
			if resp.Close || resp.Header.Get("Strict-Transport-Security") != "" {
				t.Errorf("close %v, HSTS %q; want the connection kept and no HSTS", resp.Close, resp.Header.Get("Strict-Transport-Security"))
			}
			wantBaseline(t, resp)
			if m := rig.metric(t); m.Refusal != "" {
				t.Errorf("metric refusal %q on a redirect", m.Refusal)
			}
		})
	}
	// A request line names the 308's path and query only in origin or
	// absolute form; any other target is refused, so a Location never
	// carries text that could name another host.
	for _, tc := range []struct{ name, target, want string }{
		{name: "an opaque target naming a host", target: "x:@evil.example/p"},
		{name: "an opaque target", target: "a:b"},
		{name: "an asterisk target", target: "*"},
		{name: "an absolute target", target: "http://app.example/items/1?q=1", want: "https://app.example:8443/items/1?q=1"},
		{name: "an absolute target with an empty path", target: "http://app.example", want: "https://app.example:8443/"},
		{name: "an empty query", target: "/items/1?", want: "https://app.example:8443/items/1?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := plainExchange(t, rig.addr, "GET "+tc.target+" HTTP/1.1\r\nHost: app.example", "")
			rig.metric(t)
			if tc.want != "" {
				if resp.StatusCode != http.StatusPermanentRedirect || resp.Header.Get("Location") != tc.want {
					t.Fatalf("status %d Location %q, want 308 to %q", resp.StatusCode, resp.Header.Get("Location"), tc.want)
				}
				return
			}
			if resp.StatusCode != http.StatusForbidden || errorCode(t, resp) != "auth_https_required" || resp.Header.Get("Location") != "" {
				t.Fatalf("status %d Location %q, want 403 auth_https_required", resp.StatusCode, resp.Header.Get("Location"))
			}
			if n := rig.reached.Load(); n != 0 {
				t.Errorf("%d requests reached a route", n)
			}
		})
	}
	t.Run("the HTTPS port 443 is left out", func(t *testing.T) {
		rig := newHTTPGateRig(t, httpRigConfig{publicURLs: []string{"https://app.example"}, httpsPort: 443})
		req := rig.request(t, http.MethodGet, "/items/1")
		req.Host = "app.example:8080"
		if resp := rig.do(t, req); resp.Header.Get("Location") != "https://app.example/items/1" {
			t.Errorf("Location %q, want https://app.example/items/1", resp.Header.Get("Location"))
		}
	})
	t.Run("a Host off the list is refused, never redirected", func(t *testing.T) {
		req := rig.request(t, http.MethodGet, "/items/1")
		req.Host = "evil.example"
		resp := rig.do(t, req)
		if resp.StatusCode != http.StatusForbidden || errorCode(t, resp) != "host_not_allowed" || resp.Header.Get("Location") != "" {
			t.Errorf("status %d Location %q, want 403 host_not_allowed", resp.StatusCode, resp.Header.Get("Location"))
		}
		rig.metric(t)
	})
}

func TestHTTPGateRefusesADirectPeersOtherRequests(t *testing.T) {
	rig := newHTTPGateRig(t, httpRigConfig{})
	for _, tc := range []struct {
		edit   func(*http.Request)
		name   string
		method string
		path   string
	}{
		{name: "a POST", method: http.MethodPost, path: "/items"},
		{name: "a PUT", method: http.MethodPut, path: "/items"},
		{name: "an OPTIONS", method: http.MethodOptions, path: "/items"},
		{name: "an Authorization header", method: http.MethodGet, path: "/items/1", edit: func(r *http.Request) { r.Header.Set("Authorization", "Basic x") }},
		{name: "a credential cookie", method: http.MethodGet, path: "/items/1", edit: func(r *http.Request) { r.Header.Set("Cookie", "sid=1") }},
		{name: "a cookie part with no =", method: http.MethodGet, path: "/items/1", edit: func(r *http.Request) { r.Header.Set("Cookie", "sid") }},
		{name: "a credential query parameter", method: http.MethodGet, path: "/items/1?token=t"},
		{name: "an encoded credential name", method: http.MethodGet, path: "/items/1?%61pikey=k"},
		{name: "a surface credential off the surface", method: http.MethodGet, path: "/items/1?apikey=k"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := rig.request(t, tc.method, tc.path)
			if tc.edit != nil {
				tc.edit(req)
			}
			resp := rig.do(t, req)
			if resp.StatusCode != http.StatusForbidden || errorCode(t, resp) != "auth_https_required" {
				t.Fatalf("status %d, want 403 auth_https_required", resp.StatusCode)
			}
			if !resp.Close || resp.Header.Get("Strict-Transport-Security") != "" || resp.Header.Get("Location") != "" {
				t.Errorf("close %v, HSTS %q, Location %q; want the connection ended, no HSTS and no redirect",
					resp.Close, resp.Header.Get("Strict-Transport-Security"), resp.Header.Get("Location"))
			}
			wantBaseline(t, resp)
			if m := rig.metric(t); m.Refusal != "auth_https_required" || m.Status != http.StatusForbidden {
				t.Errorf("metric = %+v, want refusal auth_https_required with 403", m)
			}
			if n := rig.reached.Load(); n != 0 {
				t.Errorf("%d requests reached a route", n)
			}
		})
	}
}

func TestHTTPGateTrustedPeers(t *testing.T) {
	rig := newHTTPGateRig(t, httpRigConfig{trusted: []string{"127.0.0.1"}, publicURLs: []string{"https://app.example"}})
	t.Run("forwarded HTTPS is served with HSTS", func(t *testing.T) {
		req := rig.request(t, http.MethodPost, "/items")
		req.Host = "app.example"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("Cookie", "sid=1")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		resp := rig.do(t, req)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Strict-Transport-Security") != "max-age=31536000" {
			t.Errorf("status %d HSTS %q, want 200 with HSTS", resp.StatusCode, resp.Header.Get("Strict-Transport-Security"))
		}
		if resp.Header.Get("X-Entry") != "app.example" || resp.Header.Get("X-Https") != "true" {
			t.Errorf("MatchedAuthority %q, CountsAsHTTPS %s; want app.example and true", resp.Header.Get("X-Entry"), resp.Header.Get("X-Https"))
		}
		if m := rig.metric(t); m.Refusal != "" {
			t.Errorf("metric refusal %q on a served request", m.Refusal)
		}
	})
	for _, tc := range []struct {
		edit   func(*http.Request)
		name   string
		method string
		path   string
		code   errcode.Code
		status int
	}{
		{name: "a credentialed GET", method: http.MethodGet, path: "/items/1?apikey=k", status: http.StatusForbidden, code: "auth_https_required"},
		{name: "a write", method: http.MethodPost, path: "/items", status: http.StatusForbidden, code: "auth_https_required"},
		{name: "a credential-free GET", method: http.MethodGet, path: "/items/1", status: http.StatusBadRequest, code: "forwarded_proto_required"},
		{name: "a credential-free GET to a surface", method: http.MethodGet, path: "/torznab/api", status: http.StatusBadRequest, code: "forwarded_proto_required"},
	} {
		t.Run("plain: "+tc.name, func(t *testing.T) {
			resp := rig.do(t, rig.request(t, tc.method, tc.path))
			if resp.StatusCode != tc.status || errorCode(t, resp) != tc.code || !resp.Close || resp.Header.Get("Location") != "" {
				t.Errorf("status %d close %v Location %q, want %d %s, the connection ended and no redirect",
					resp.StatusCode, resp.Close, resp.Header.Get("Location"), tc.status, tc.code)
			}
			if m := rig.metric(t); m.Refusal != tc.code {
				t.Errorf("metric refusal %q, want %q", m.Refusal, tc.code)
			}
		})
	}
}
