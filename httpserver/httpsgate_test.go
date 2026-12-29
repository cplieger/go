package httpserver_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// gateYear is the shortest HSTS max-age a gate is built with.
const gateYear = 365 * 24 * time.Hour

// gateRigConfig is what a test varies about a gate under test.
type gateRigConfig struct {
	names      func() httpserver.CredentialNames
	edit       func(*httpserver.GateConfig)
	routes     func(*http.ServeMux)
	trusted    []string
	publicURLs []string
}

// gateRig is HTTPSGate below Logging and Recoverer, served by ListenTLS.
type gateRig struct {
	certs   *testCerts
	metrics chan httpserver.RequestMetric
	logs    *captureHandler
	tlsCfg  *tls.Config
	reached atomic.Int32
	addr    string
}

// newHTTPSGateRig serves the gate over a real TLS listener, with routes
// "/items/{id}" (200, its context readers in headers), "POST /items" (reads
// the body), "/boom/{id}" (panics) and "/torznab/" (200).
func newHTTPSGateRig(t *testing.T, o gateRigConfig) *gateRig {
	t.Helper()
	c := newTestCerts(t, o.publicURLs...)
	rig := &gateRig{certs: c, metrics: make(chan httpserver.RequestMetric, 64), logs: &captureHandler{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		rig.reached.Add(1)
		entry, ok := httpserver.MatchedAuthority(r.Context())
		w.Header().Set("X-Entry", entry)
		w.Header().Set("X-Entry-Ok", strconv.FormatBool(ok))
		w.Header().Set("X-Https", strconv.FormatBool(httpserver.CountsAsHTTPS(r.Context())))
	})
	mux.HandleFunc("POST /items", func(w http.ResponseWriter, r *http.Request) {
		rig.reached.Add(1)
		buf := make([]byte, 1<<20)
		for {
			if _, err := r.Body.Read(buf); err != nil {
				break
			}
		}
	})
	mux.HandleFunc("GET /boom/{id}", func(http.ResponseWriter, *http.Request) {
		rig.reached.Add(1)
		panic("boom")
	})
	mux.HandleFunc("/torznab/", func(http.ResponseWriter, *http.Request) { rig.reached.Add(1) })
	if o.routes != nil {
		o.routes(mux)
	}
	names := o.names
	if names == nil {
		names = func() httpserver.CredentialNames {
			return httpserver.CredentialNames{Cookies: []string{"sid"}, QueryParams: []string{"apikey"}}
		}
	}
	cfg := httpserver.GateConfig{
		Certs:           c.Certs,
		Trusted:         httpserver.NewTrustedProxiesStatic(o.trusted, nil),
		CredentialNames: names,
		HSTS:            httpserver.HSTS{MaxAge: gateYear, IncludeSubdomains: true},
		Logger:          discardLogger(),
	}
	if o.edit != nil {
		o.edit(&cfg)
	}
	gate, err := httpserver.HTTPSGate(cfg)
	if err != nil {
		t.Fatalf("HTTPSGate: %v", err)
	}
	h := httpserver.Chain(mux,
		httpserver.Logging(
			httpserver.WithLogger(slog.New(rig.logs)),
			httpserver.WithTemplatePathsUnder("/items", "/boom"),
			httpserver.WithRecordRouteMetric(func(m httpserver.RequestMetric) { rig.metrics <- m }),
		),
		httpserver.Recoverer(httpserver.WithRecoverLogger(discardLogger())),
		gate,
	)
	ln, err := httpserver.ListenTLS(t.Context(), httpserver.ListenSetting{Name: "LISTEN_ADDR", Addr: "127.0.0.1:0"}, c.Certs)
	if err != nil {
		t.Fatalf("ListenTLS: %v", err)
	}
	serveUntilCleanup(t, ln, h)
	rig.addr = ln.Addr().String()
	rig.tlsCfg = &tls.Config{RootCAs: c.pool(t), ServerName: "localhost", MinVersion: tls.VersionTLS12}
	return rig
}

// serveUntilCleanup runs h on ln until the test's cleanup.
func serveUntilCleanup(t *testing.T, ln net.Listener, h http.Handler) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- httpserver.Run(ctx, httpserver.New(h), ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
}

// gateAnswer is a response read whole.
type gateAnswer struct {
	Header     http.Header
	Body       []byte
	StatusCode int
	Close      bool
}

func readAnswer(t *testing.T, resp *http.Response) *gateAnswer {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the body: %v", err)
	}
	return &gateAnswer{Header: resp.Header, Body: body, StatusCode: resp.StatusCode, Close: resp.Close}
}

// do sends req over HTTP/1.1 on a fresh connection, never following a
// redirect.
func (g *gateRig) do(t *testing.T, req *http.Request) *gateAnswer {
	t.Helper()
	tr := &http.Transport{
		TLSClientConfig: g.tlsCfg.Clone(),
		TLSNextProto:    map[string]func(string, *tls.Conn) http.RoundTripper{},
	}
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	return readAnswer(t, resp)
}

// request builds a request for path on the rig, Host defaulting to the
// listener's address.
func (g *gateRig) request(t *testing.T, method, path string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "https://"+g.addr+path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// metric waits for the next RequestMetric Logging records.
func (g *gateRig) metric(t *testing.T) httpserver.RequestMetric {
	t.Helper()
	select {
	case m := <-g.metrics:
		return m
	case <-time.After(10 * time.Second):
		t.Fatal("no RequestMetric recorded")
		return httpserver.RequestMetric{}
	}
}

// errorCode decodes the envelope's code.
func errorCode(t *testing.T, resp *gateAnswer) errcode.Code {
	t.Helper()
	return strictEnvelopeFrom(t, resp).Code
}

// wantBaseline checks the headers the gate's SecurityHeaders step writes on
// every answer.
func wantBaseline(t *testing.T, resp *gateAnswer) {
	t.Helper()
	for k, v := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "strict-origin-when-cross-origin",
	} {
		if got := resp.Header.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

func TestHTTPSGateRefusesItsWiringErrors(t *testing.T) {
	c := newTestCerts(t)
	trusted := httpserver.NewTrustedProxiesStatic(nil, nil)
	names := func() httpserver.CredentialNames { return httpserver.CredentialNames{} }
	good := func() httpserver.GateConfig {
		return httpserver.GateConfig{
			Certs: c.Certs, Trusted: trusted, CredentialNames: names,
			HSTS: httpserver.HSTS{MaxAge: gateYear}, Logger: discardLogger(),
		}
	}
	for _, tc := range []struct {
		edit func(*httpserver.GateConfig)
		name string
		want []string
		hide string
	}{
		{name: "a nil Certs", edit: func(g *httpserver.GateConfig) { g.Certs = nil }, want: []string{"GateConfig.Certs"}},
		{name: "a nil Trusted", edit: func(g *httpserver.GateConfig) { g.Trusted = nil }, want: []string{"GateConfig.Trusted"}},
		{name: "a nil CredentialNames", edit: func(g *httpserver.GateConfig) { g.CredentialNames = nil }, want: []string{"GateConfig.CredentialNames"}},
		{name: "an HSTS policy under one year", edit: func(g *httpserver.GateConfig) { g.HSTS.MaxAge = gateYear - time.Second }, want: []string{"GateConfig.HSTS"}},
		{name: "the zero HSTS policy", edit: func(g *httpserver.GateConfig) { g.HSTS = httpserver.HSTS{} }, want: []string{"GateConfig.HSTS"}},
		{name: "an empty surface prefix", edit: func(g *httpserver.GateConfig) {
			g.Surfaces = []httpserver.ProtocolSurface{{Prefix: ""}}
		}, want: []string{"GateConfig.Surfaces[0]"}},
		{name: "a non-token cookie name", edit: func(g *httpserver.GateConfig) {
			g.CredentialNames = func() httpserver.CredentialNames {
				return httpserver.CredentialNames{Cookies: []string{"sid", "bad name"}}
			}
		}, want: []string{"Cookies[1]"}, hide: "bad name"},
		{name: "every refusal at once", edit: func(g *httpserver.GateConfig) {
			g.Trusted, g.HSTS = nil, httpserver.HSTS{}
		}, want: []string{"GateConfig.Trusted", "GateConfig.HSTS"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := good()
			tc.edit(&cfg)
			mw, err := httpserver.HTTPSGate(cfg)
			if err == nil || mw != nil {
				t.Fatalf("HTTPSGate = %v, %v; want no gate and an error", mw != nil, err)
			}
			for _, w := range append(tc.want, "httpserver: HTTPSGate") {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not name %q", err, w)
				}
			}
			if tc.hide != "" && strings.Contains(err.Error(), tc.hide) {
				t.Errorf("error %q carries the name itself", err)
			}
		})
	}
	t.Run("a good config builds", func(t *testing.T) {
		if mw, err := httpserver.HTTPSGate(good()); err != nil || mw == nil {
			t.Fatalf("HTTPSGate = %v, %v; want a gate", mw != nil, err)
		}
	})
}

func TestHTTPSGateWarnsOfADroppedPreload(t *testing.T) {
	c := newTestCerts(t)
	logs := &captureHandler{}
	_, err := httpserver.HTTPSGate(httpserver.GateConfig{
		Certs: c.Certs, Trusted: httpserver.NewTrustedProxiesStatic(nil, nil),
		CredentialNames: func() httpserver.CredentialNames { return httpserver.CredentialNames{} },
		HSTS:            httpserver.HSTS{MaxAge: gateYear, Preload: true},
		Logger:          slog.New(logs),
	})
	if err != nil {
		t.Fatalf("HTTPSGate: %v", err)
	}
	recs := logs.snapshot()
	if len(recs) != 1 || recs[0].Level != slog.LevelWarn || !strings.Contains(recs[0].Message, "preload") {
		t.Fatalf("records = %v, want one Warn naming the dropped preload", recs)
	}
}

func TestHTTPSGateSendsHSTSOnlyWhenTheRequestCountsAsHTTPS(t *testing.T) {
	const want = "max-age=31536000; includeSubDomains"
	t.Run("a direct TLS request", func(t *testing.T) {
		rig := newHTTPSGateRig(t, gateRigConfig{})
		resp := rig.do(t, rig.request(t, http.MethodGet, "/items/1"))
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Strict-Transport-Security") != want {
			t.Errorf("status %d, HSTS %q; want 200 and %q", resp.StatusCode, resp.Header.Get("Strict-Transport-Security"), want)
		}
		if resp.Header.Get("X-Https") != "true" {
			t.Errorf("CountsAsHTTPS = %s, want true", resp.Header.Get("X-Https"))
		}
		wantBaseline(t, resp)
	})
	t.Run("a trusted peer forwarding one X-Forwarded-Proto: https", func(t *testing.T) {
		rig := newHTTPSGateRig(t, gateRigConfig{trusted: []string{"127.0.0.1"}})
		req := rig.request(t, http.MethodGet, "/items/1")
		req.Header.Set("X-Forwarded-Proto", "https")
		resp := rig.do(t, req)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Strict-Transport-Security") != want {
			t.Errorf("status %d, HSTS %q; want 200 and %q", resp.StatusCode, resp.Header.Get("Strict-Transport-Security"), want)
		}
		if resp.Header.Get("X-Https") != "true" {
			t.Errorf("CountsAsHTTPS = %s, want true", resp.Header.Get("X-Https"))
		}
	})
}

func TestHTTPSGateRefusesAHostOffTheList(t *testing.T) {
	rig := newHTTPSGateRig(t, gateRigConfig{publicURLs: []string{"https://app.example"}})
	req := rig.request(t, http.MethodGet, "/items/1")
	req.Host = "evil.example"
	resp := rig.do(t, req)
	if resp.StatusCode != http.StatusForbidden || errorCode(t, resp) != "host_not_allowed" {
		t.Fatalf("status %d, want 403 host_not_allowed", resp.StatusCode)
	}
	wantBaseline(t, resp)
	if resp.Header.Get("Strict-Transport-Security") == "" {
		t.Error("the Host refusal of a request that counts as HTTPS carries no HSTS")
	}
	if m := rig.metric(t); m.Refusal != "host_not_allowed" || m.Status != http.StatusForbidden {
		t.Errorf("metric = %+v, want refusal host_not_allowed with 403", m)
	}
	if rig.reached.Load() != 0 {
		t.Error("a refused Host reached a route")
	}
}

func TestHTTPSGateRefusalsGoThroughErrors(t *testing.T) {
	var calls atomic.Int32
	rig := newHTTPSGateRig(t, gateRigConfig{edit: func(g *httpserver.GateConfig) {
		g.Errors = func(w http.ResponseWriter, r *http.Request, status int, code errcode.Code, msg string) {
			calls.Add(1)
			httpserver.WriteError(w, r, status, code, msg)
		}
	}})
	req := rig.request(t, http.MethodGet, "/items/1")
	req.Host = "evil.example"
	if resp := rig.do(t, req); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403", resp.StatusCode)
	}
	if calls.Load() != 1 {
		t.Errorf("GateConfig.Errors called %d times, want 1", calls.Load())
	}
}

func TestMatchedAuthorityAndCountsAsHTTPS(t *testing.T) {
	rig := newHTTPSGateRig(t, gateRigConfig{publicURLs: []string{"https://app.example", "https://other.example:8443"}, trusted: []string{"127.0.0.1"}})
	for _, tc := range []struct {
		host, entry string
	}{
		{host: "app.example", entry: "app.example"},
		{host: "APP.example:443", entry: "app.example"},
		{host: "other.example:8443", entry: "other.example:8443"},
		{host: "localhost", entry: "localhost"},
		{host: "", entry: "127.0.0.1"},
	} {
		t.Run("Host "+tc.host, func(t *testing.T) {
			req := rig.request(t, http.MethodGet, "/items/1")
			if tc.host != "" {
				req.Host = tc.host
			}
			req.Header.Set("X-Forwarded-Proto", "https")
			resp := rig.do(t, req)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status %d, want 200", resp.StatusCode)
			}
			if got := resp.Header.Get("X-Entry"); got != tc.entry || resp.Header.Get("X-Entry-Ok") != "true" || resp.Header.Get("X-Https") != "true" {
				t.Errorf("MatchedAuthority = %q, %s; CountsAsHTTPS = %s; want %q, true, true",
					got, resp.Header.Get("X-Entry-Ok"), resp.Header.Get("X-Https"), tc.entry)
			}
		})
	}
	t.Run("with no gate", func(t *testing.T) {
		var entry string
		var ok, https bool
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		serveUntilCleanup(t, ln, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			entry, ok = httpserver.MatchedAuthority(r.Context())
			https = httpserver.CountsAsHTTPS(r.Context())
		}))
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+ln.Addr().String()+"/", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if entry != "" || ok || https {
			t.Errorf("MatchedAuthority = %q, %v; CountsAsHTTPS = %v; want \"\", false, false", entry, ok, https)
		}
	})
}

func TestHTTPSGateSetsTheSurfaceHeadersOnEveryForm(t *testing.T) {
	surfaces := func(g *httpserver.GateConfig) {
		g.Surfaces = []httpserver.ProtocolSurface{{Prefix: "/torznab", Credentials: []string{"apikey"}}}
	}
	for _, trusted := range []bool{false, true} {
		name := "a direct peer"
		var entries []string
		if trusted {
			name, entries = "a trusted peer forwarding HTTPS", []string{"127.0.0.1"}
		}
		t.Run(name, func(t *testing.T) {
			rig := newHTTPSGateRig(t, gateRigConfig{edit: surfaces, trusted: entries})
			for _, p := range []string{"/torznab/api?t=caps&apikey=k", "/torznab/%2e%2e/api", "/torznab/%2E%2E/api", "/x/../torznab/api"} {
				t.Run(p, func(t *testing.T) {
					req := rig.request(t, http.MethodGet, p)
					req.Header.Set("X-Forwarded-Proto", "https")
					resp := rig.do(t, req)
					if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" {
						t.Errorf("status %d: Referrer-Policy = %q, want no-referrer", resp.StatusCode, got)
					}
					if got := resp.Header.Get("Cache-Control"); got != "private, no-store" {
						t.Errorf("status %d: Cache-Control = %q, want private, no-store", resp.StatusCode, got)
					}
					if resp.Header.Get("Strict-Transport-Security") == "" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
						t.Errorf("status %d: HSTS %q, nosniff %q; want both", resp.StatusCode,
							resp.Header.Get("Strict-Transport-Security"), resp.Header.Get("X-Content-Type-Options"))
					}
				})
			}
			t.Run("a path under no surface", func(t *testing.T) {
				resp := rig.do(t, rig.request(t, http.MethodGet, "/items/1"))
				wantBaseline(t, resp)
				if got := resp.Header.Get("Cache-Control"); got != "" {
					t.Errorf("Cache-Control = %q, want none", got)
				}
			})
		})
	}
}

// strictEnvelopeFrom decodes resp's error envelope.
func strictEnvelopeFrom(t *testing.T, resp *gateAnswer) httpserver.ErrorResponse {
	t.Helper()
	var env httpserver.ErrorResponse
	if err := json.Unmarshal(resp.Body, &env); err != nil {
		t.Fatalf("decode the envelope: %v", err)
	}
	return env
}

// A neighbour in a trusted network has its own encrypted connection. The same
// machine entered by itself is a proxy, whose own hop says nothing about its
// client's.
func TestHTTPSGateTakesANeighboursConnectionForItsOwn(t *testing.T) {
	for _, tc := range []struct {
		name, entry string
		header      string
		status      int
	}{
		{"a neighbour", "127.0.0.0/8", "", http.StatusOK},
		{"the network's proxy with a plain client", "127.0.0.0/8", "X-Forwarded-For", http.StatusBadRequest},
		{"a proxy entered by itself", "127.0.0.1", "", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newHTTPSGateRig(t, gateRigConfig{trusted: []string{tc.entry}})
			req := rig.request(t, http.MethodGet, "/items/1")
			if tc.header != "" {
				req.Header.Set(tc.header, "198.51.100.7")
			}
			if resp := rig.do(t, req); resp.StatusCode != tc.status {
				t.Errorf("status %d, want %d", resp.StatusCode, tc.status)
			}
		})
	}
}
