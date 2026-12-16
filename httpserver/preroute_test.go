package httpserver_test

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// The list is the one the PreRouteCodes ballot decided, as corrected
// before the build: every code a whole-listener gate writes, and only those.
func TestPreRouteCodesIsTheDecidedList(t *testing.T) {
	want := []errcode.Code{
		"host_not_allowed", "loopback_only", "non_canonical_path",
		"auth_https_required", "forwarded_proto_required", "cross_origin_refused",
	}
	got := httpserver.PreRouteCodes()
	if !slices.Equal(got, want) {
		t.Fatalf("PreRouteCodes() = %v, want %v", got, want)
	}
	specs := httpserver.CodeSpecs()
	for _, code := range got {
		if spec, ok := specs[code]; !ok || !spec.NoEffect {
			t.Errorf("CodeSpecs()[%s] = %+v, %v; want a NoEffect entry", code, spec, ok)
		}
	}
	got[0] = "changed"
	if again := httpserver.PreRouteCodes(); again[0] != want[0] {
		t.Errorf("PreRouteCodes()[0] = %s after the caller changed its copy, want %s", again[0], want[0])
	}
}

// Each whole-listener gate, at its defaults, answers every refusal below with
// a code on the list, and together they write every code on it.
func TestPreRouteCodesHoldsWhatTheGatesWrite(t *testing.T) {
	var written []errcode.Code
	record := func(w http.ResponseWriter, r *http.Request, status int, code errcode.Code, msg string) {
		written = append(written, code)
		httpserver.WriteError(w, r, status, code, msg)
	}
	certs := newTestCerts(t)
	cfg := httpserver.GateConfig{
		Certs:   certs.Certs,
		Trusted: httpserver.NewTrustedProxiesStatic([]string{"192.0.2.10"}, nil),
		CredentialNames: func() httpserver.CredentialNames {
			return httpserver.CredentialNames{Cookies: []string{"sid"}}
		},
		HSTS:   httpserver.HSTS{MaxAge: gateYear, IncludeSubdomains: true},
		Errors: record,
		Logger: discardLogger(),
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
		httpserver.WithHostResponder(record), httpserver.WithHostAllowlistLogger(discardLogger()))
	if len(refusals.Setting) != 0 {
		t.Fatalf("ParseHostSetting refused entries %v", refusals.Setting)
	}
	served := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	type request struct {
		method, target, host, peer string
		tls                        bool
		header                     map[string]string
	}
	cases := []struct {
		name string
		h    http.Handler
		req  request
		want errcode.Code
	}{
		{"HTTPSGate, a Host off the list", httpsGate(served), request{method: "GET", target: "/", host: "evil.example", peer: "198.51.100.1:1", tls: true}, "host_not_allowed"},
		{"HTTPSGate, a non-canonical path", httpsGate(served), request{method: "GET", target: "/a%2Fb", host: "localhost", peer: "198.51.100.1:1", tls: true}, "non_canonical_path"},
		{"HTTPSGate, a cross-origin write", httpsGate(served), request{method: "POST", target: "/", host: "localhost", peer: "198.51.100.1:1", tls: true, header: map[string]string{"Cookie": "sid=1", "Origin": "https://evil.example"}}, "cross_origin_refused"},
		{"HTTPSGate, a trusted proxy's plain write", httpsGate(served), request{method: "POST", target: "/", host: "localhost", peer: "192.0.2.10:1", header: map[string]string{"X-Forwarded-Proto": "http"}}, "auth_https_required"},
		{"HTTPSGate, a trusted proxy's plain read", httpsGate(served), request{method: "GET", target: "/", host: "localhost", peer: "192.0.2.10:1", header: map[string]string{"X-Forwarded-Proto": "http"}}, "forwarded_proto_required"},
		{"HTTPGate, a Host off the list", httpGate(served), request{method: "GET", target: "/", host: "evil.example", peer: "198.51.100.1:1"}, "host_not_allowed"},
		{"HTTPGate, a direct plain write", httpGate(served), request{method: "POST", target: "/", host: "localhost", peer: "198.51.100.1:1"}, "auth_https_required"},
		{"HTTPGate, a non-canonical path", httpGate(served), request{method: "GET", target: "/a%2Fb", host: "localhost", peer: "198.51.100.1:1"}, "non_canonical_path"},
		{"HTTPGate, a trusted proxy's plain read", httpGate(served), request{method: "GET", target: "/", host: "localhost", peer: "192.0.2.10:1", header: map[string]string{"X-Forwarded-Proto": "http"}}, "forwarded_proto_required"},
		{"HostPolicy", policy.Middleware()(served), request{method: "GET", target: "/", host: "evil.example", peer: "198.51.100.1:1"}, "host_not_allowed"},
		{"LoopbackOnly", httpserver.LoopbackOnly(httpserver.WithLoopbackResponder(record))(served), request{method: "GET", target: "/", host: "localhost", peer: "198.51.100.1:1"}, "loopback_only"},
		{"CanonicalPaths", httpserver.CanonicalPaths(record)(served), request{method: "GET", target: "/a/%2e%2e/b", host: "localhost", peer: "198.51.100.1:1"}, "non_canonical_path"},
	}
	list := httpserver.PreRouteCodes()
	seen := map[errcode.Code]bool{}
	for _, tc := range cases {
		written = nil
		r := httptest.NewRequestWithContext(t.Context(), tc.req.method, tc.req.target, http.NoBody)
		r.Host, r.RemoteAddr = tc.req.host, tc.req.peer
		if tc.req.tls {
			r.TLS = &tls.ConnectionState{}
		}
		for k, v := range tc.req.header {
			r.Header.Set(k, v)
		}
		tc.h.ServeHTTP(httptest.NewRecorder(), r)
		if !slices.Equal(written, []errcode.Code{tc.want}) {
			t.Errorf("%s: wrote %v, want [%s]", tc.name, written, tc.want)
			continue
		}
		if !slices.Contains(list, tc.want) {
			t.Errorf("%s: %s is not in PreRouteCodes() %v", tc.name, tc.want, list)
		}
		seen[tc.want] = true
	}
	for _, code := range list {
		if !seen[code] {
			t.Errorf("no gate wrote %s", code)
		}
	}
}
