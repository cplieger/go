package httpserver_test

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

func TestPreRouteCodesListsEachDefaultGateCodeOnce(t *testing.T) {
	want := []errcode.Code{
		"auth_https_required", "cross_origin_refused", "forwarded_proto_required",
		"host_not_allowed", "loopback_only", "non_canonical_path",
	}
	got := httpserver.PreRouteCodes()
	if sorted := slices.Sorted(slices.Values(got)); !slices.Equal(sorted, want) {
		t.Fatalf("PreRouteCodes() = %v, want %v in any order", got, want)
	}
	specs := httpserver.CodeSpecs()
	for _, code := range got {
		if spec, ok := specs[code]; !ok || !spec.NoEffect {
			t.Errorf("CodeSpecs()[%s] = %+v, %v; want a NoEffect entry", code, spec, ok)
		}
	}
	first := got[0]
	got[0] = "changed"
	if again := httpserver.PreRouteCodes(); again[0] != first {
		t.Errorf("PreRouteCodes()[0] = %s after the caller changed its copy, want %s", again[0], first)
	}
}

// gateCase is one request a whole-listener gate refuses before its handler.
type gateCase struct {
	h                          http.Handler
	header                     map[string]string
	method, target, host, peer string
	want                       errcode.Code
	tls                        bool
}

// Each whole-listener gate, at its defaults, refuses every request below
// with a code on the list and never runs the handler, and together they
// write every code on it.
func TestPreRouteCodesHoldsWhatTheGatesWrite(t *testing.T) {
	reached := 0
	served := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached++ })
	var surfaceCodes []errcode.Code
	cfg := httpserver.GateConfig{
		Certs:   newTestCerts(t).Certs,
		Trusted: httpserver.NewTrustedProxiesStatic([]string{"192.0.2.10"}, nil),
		CredentialNames: func() httpserver.CredentialNames {
			return httpserver.CredentialNames{Cookies: []string{"sid"}}
		},
		HSTS:   httpserver.HSTS{MaxAge: gateYear, IncludeSubdomains: true},
		Logger: discardLogger(),
		Surfaces: []httpserver.ProtocolSurface{{
			Prefix: "/torznab",
			Refuse: func(w http.ResponseWriter, r *http.Request, code errcode.Code) {
				surfaceCodes = append(surfaceCodes, code)
				httpserver.WriteError(w, r, http.StatusForbidden, code, "refused")
			},
		}},
	}
	httpsGate, err := httpserver.HTTPSGate(cfg)
	if err != nil {
		t.Fatalf("HTTPSGate: %v", err)
	}
	httpGate, err := httpserver.HTTPGate(cfg, 8443)
	if err != nil {
		t.Fatalf("HTTPGate: %v", err)
	}
	policy, refusals := httpserver.ParseHostSetting("ALLOWED_HOSTS", []string{"app.example"},
		httpserver.WithHostAllowlistLogger(discardLogger()))
	if len(refusals.Setting) != 0 {
		t.Fatalf("ParseHostSetting refused entries %v", refusals.Setting)
	}
	const public, proxy = "198.51.100.1:1", "192.0.2.10:1"
	plainProxy := map[string]string{"X-Forwarded-Proto": "http"}
	crossSite := map[string]string{"Cookie": "sid=1", "Origin": "https://evil.example"}
	cases := map[string]gateCase{
		"HTTPSGate, a Host off the list":               {h: httpsGate(served), method: "GET", target: "/", host: "evil.example", peer: public, tls: true, want: "host_not_allowed"},
		"HTTPSGate, a non-canonical path":              {h: httpsGate(served), method: "GET", target: "/a%2Fb", host: "localhost", peer: public, tls: true, want: "non_canonical_path"},
		"HTTPSGate, a cross-origin write":              {h: httpsGate(served), method: "POST", target: "/", host: "localhost", peer: public, tls: true, header: crossSite, want: "cross_origin_refused"},
		"HTTPSGate, a trusted proxy's plain write":     {h: httpsGate(served), method: "POST", target: "/", host: "localhost", peer: proxy, header: plainProxy, want: "auth_https_required"},
		"HTTPSGate, a trusted proxy's plain read":      {h: httpsGate(served), method: "GET", target: "/", host: "localhost", peer: proxy, header: plainProxy, want: "forwarded_proto_required"},
		"HTTPGate, a Host off the list":                {h: httpGate(served), method: "GET", target: "/", host: "evil.example", peer: public, want: "host_not_allowed"},
		"HTTPGate, a direct plain write":               {h: httpGate(served), method: "POST", target: "/", host: "localhost", peer: public, want: "auth_https_required"},
		"HTTPGate, a non-canonical path":               {h: httpGate(served), method: "GET", target: "/a%2Fb", host: "localhost", peer: public, want: "non_canonical_path"},
		"HTTPGate, a trusted proxy's plain read":       {h: httpGate(served), method: "GET", target: "/", host: "localhost", peer: proxy, header: plainProxy, want: "forwarded_proto_required"},
		"HTTPGate, a proxied HTTPS cross-origin write": {h: httpGate(served), method: "POST", target: "/", host: "localhost", peer: proxy, header: map[string]string{"X-Forwarded-Proto": "https", "Cookie": "sid=1", "Origin": "https://evil.example"}, want: "cross_origin_refused"},
		"HTTPGate, a public peer on a surface":         {h: httpGate(served), method: "GET", target: "/torznab/api", host: "localhost", peer: public, want: "auth_https_required"},
		"HostPolicy":                                   {h: policy.Middleware(nil)(served), method: "GET", target: "/", host: "evil.example", peer: public, want: "host_not_allowed"},
		"LoopbackOnly":                                 {h: httpserver.LoopbackOnly()(served), method: "GET", target: "/", host: "localhost", peer: public, want: "loopback_only"},
		"CanonicalPaths":                               {h: httpserver.CanonicalPaths(nil)(served), method: "GET", target: "/a/%2e%2e/b", host: "localhost", peer: public, want: "non_canonical_path"},
	}
	list := httpserver.PreRouteCodes()
	written := map[errcode.Code]bool{}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			reached, surfaceCodes = 0, nil
			got := refusalCode(t, tc)
			if got != tc.want {
				t.Fatalf("answered %s, want %s", got, tc.want)
			}
			if reached != 0 {
				t.Errorf("the handler ran %d times, want 0", reached)
			}
			if tc.target == "/torznab/api" && !slices.Equal(surfaceCodes, []errcode.Code{tc.want}) {
				t.Errorf("the surface's Refuse got %v, want [%s]", surfaceCodes, tc.want)
			}
			if !slices.Contains(list, got) {
				t.Errorf("%s is not in PreRouteCodes() %v", got, list)
			}
			written[got] = true
		})
	}
	for _, code := range list {
		if !written[code] {
			t.Errorf("no gate wrote %s", code)
		}
	}
}

// refusalCode serves tc's request and returns the envelope code of the 4xx
// answer it gets.
func refusalCode(t *testing.T, tc gateCase) errcode.Code {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), tc.method, tc.target, http.NoBody)
	r.Host, r.RemoteAddr = tc.host, tc.peer
	if tc.tls {
		r.TLS = &tls.ConnectionState{}
	}
	for k, v := range tc.header {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	tc.h.ServeHTTP(rec, r)
	if rec.Code < 400 || rec.Code > 499 {
		t.Fatalf("status %d, want a 4xx refusal", rec.Code)
	}
	var env httpserver.ErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode the envelope %q: %v", rec.Body.String(), err)
	}
	return env.Code
}
