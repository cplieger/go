package httpserver_test

import (
	"net/http"
	"strings"
	"testing"
)

// wantSurfaceHeaders checks the two headers every answer under a surface
// carries.
func wantSurfaceHeaders(t *testing.T, resp *gateAnswer) {
	t.Helper()
	if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("status %d: Referrer-Policy %q, want no-referrer", resp.StatusCode, got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "private, no-store" {
		t.Errorf("status %d: Cache-Control %q, want private, no-store", resp.StatusCode, got)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("status %d: nosniff %q", resp.StatusCode, got)
	}
}

// surfaceGet sends a GET on the rig claiming peer as its socket peer ("" for
// the loopback it dials from).
func (g *httpRig) surfaceGet(t *testing.T, path, peer string, fields ...string) *gateAnswer {
	t.Helper()
	req := g.request(t, http.MethodGet, path)
	if peer != "" {
		req.Header.Set(testPeerHeader, peer)
	}
	for i := 0; i+1 < len(fields); i += 2 {
		req.Header.Add(fields[i], fields[i+1])
	}
	return g.do(t, req)
}

func TestHTTPGateServesTheSurfaceToAnAdmittedPeer(t *testing.T) {
	for _, peer := range []string{"", "192.168.1.5", "10.0.0.5", "fd00::5", "::ffff:192.168.1.5"} {
		t.Run("peer "+peer, func(t *testing.T) {
			rig := newHTTPGateRig(t, httpRigConfig{gateways: []string{"192.168.1.1"}})
			for _, path := range []string{"/torznab/api?t=caps&apikey=k", "/torznab/api?t=caps"} {
				resp := rig.surfaceGet(t, path, peer)
				if resp.StatusCode != http.StatusOK || rig.refused.Load() != 0 {
					t.Fatalf("%s: status %d, Refuse calls %d; want served", path, resp.StatusCode, rig.refused.Load())
				}
				wantSurfaceHeaders(t, resp)
				if resp.Header.Get("Strict-Transport-Security") != "" || resp.Header.Get("X-Https") != "false" || resp.Header.Get("X-Entry-Ok") != "true" {
					t.Errorf("%s: HSTS %q, CountsAsHTTPS %s, MatchedAuthority ok %s; want none, false, true", path,
						resp.Header.Get("Strict-Transport-Security"), resp.Header.Get("X-Https"), resp.Header.Get("X-Entry-Ok"))
				}
				if m := rig.metric(t); m.Refusal != "" || m.Path != "/torznab/{op}" {
					t.Errorf("%s: metric = %+v, want no refusal on /torznab/{op}", path, m)
				}
			}
		})
	}
}

func TestHTTPGateRefusesTheSurfaceThroughRefuse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		peer   string
		fields []string
		cfg    httpRigConfig
	}{
		{name: "a gateway address", peer: "192.168.1.1", cfg: httpRigConfig{gateways: []string{"192.168.1.1"}}},
		{name: "a gateway address, mapped", peer: "::ffff:192.168.1.1", cfg: httpRigConfig{gateways: []string{"192.168.1.1"}}},
		{name: "a public address", peer: "203.0.113.5"},
		{name: "loopback while the gateways are unreadable", cfg: httpRigConfig{unreadable: true}},
		{name: "a session cookie", fields: []string{"Cookie", "sid=1"}},
		{name: "an Authorization header", fields: []string{"Authorization", "Bearer x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newHTTPGateRig(t, tc.cfg)
			resp := rig.surfaceGet(t, "/torznab/api?t=search&apikey=k", tc.peer, tc.fields...)
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(resp.Body), "auth_https_required") || rig.refused.Load() != 1 {
				t.Fatalf("status %d body %q, Refuse calls %d; want Refuse's 200 naming auth_https_required", resp.StatusCode, resp.Body, rig.refused.Load())
			}
			wantSurfaceHeaders(t, resp)
			if m := rig.metric(t); m.Refusal != "auth_https_required" || m.Status != http.StatusOK {
				t.Errorf("metric = %+v, want refusal auth_https_required with Refuse's 200", m)
			}
			if n := rig.reached.Load(); n != 0 {
				t.Errorf("%d requests reached the surface's route", n)
			}
		})
	}
	t.Run("a second credential", func(t *testing.T) {
		rig := newHTTPGateRig(t, httpRigConfig{})
		resp := rig.surfaceGet(t, "/torznab/api?apikey=k&token=t", "")
		if rig.refused.Load() != 1 || rig.reached.Load() != 0 {
			t.Errorf("status %d, Refuse calls %d, routes reached %d; want refused through Refuse", resp.StatusCode, rig.refused.Load(), rig.reached.Load())
		}
		wantSurfaceHeaders(t, resp)
		rig.metric(t)
	})
}

func TestHTTPGateSurfaceNeverTakesATrustedPeerOrAWrite(t *testing.T) {
	t.Run("a trusted peer", func(t *testing.T) {
		rig := newHTTPGateRig(t, httpRigConfig{trusted: []string{"192.168.1.7"}})
		resp := rig.surfaceGet(t, "/torznab/api?apikey=k", "192.168.1.7")
		if resp.StatusCode != http.StatusForbidden || errorCode(t, resp) != "auth_https_required" || rig.refused.Load() != 0 {
			t.Errorf("status %d, Refuse calls %d; want the precedence's 403", resp.StatusCode, rig.refused.Load())
		}
		wantSurfaceHeaders(t, resp)
		rig.metric(t)
	})
	t.Run("a POST", func(t *testing.T) {
		rig := newHTTPGateRig(t, httpRigConfig{})
		resp := rig.do(t, rig.request(t, http.MethodPost, "/torznab/api?apikey=k"))
		if resp.StatusCode != http.StatusForbidden || rig.refused.Load() != 0 || rig.reached.Load() != 0 {
			t.Errorf("status %d, Refuse calls %d, routes reached %d; want 403 with neither", resp.StatusCode, rig.refused.Load(), rig.reached.Load())
		}
		wantSurfaceHeaders(t, resp)
		rig.metric(t)
	})
	t.Run("a chunked GET", func(t *testing.T) {
		rig := newHTTPGateRig(t, httpRigConfig{})
		resp := plainExchange(t, rig.addr, "GET /torznab/api?apikey=k HTTP/1.1\r\nHost: localhost\r\nTransfer-Encoding: chunked", "")
		if resp.StatusCode != http.StatusForbidden || rig.refused.Load() != 0 || rig.reached.Load() != 0 {
			t.Errorf("status %d, Refuse calls %d, routes reached %d; want 403 with neither", resp.StatusCode, rig.refused.Load(), rig.reached.Load())
		}
		rig.metric(t)
	})
}

// On the passthrough every surface path form carries the two headers and
// HSTS, served as on the HTTPS port.
func TestHTTPGatePassthroughSetsTheSurfaceHeaders(t *testing.T) {
	rig := newHTTPGateRig(t, httpRigConfig{trusted: []string{"127.0.0.1"}})
	for _, p := range []string{"/torznab/api?apikey=k", "/torznab/%2e%2e/api", "/torznab/%2E%2E/api", "/x/../torznab/api"} {
		t.Run(p, func(t *testing.T) {
			resp := rig.surfaceGet(t, p, "", "X-Forwarded-Proto", "https")
			wantSurfaceHeaders(t, resp)
			if resp.Header.Get("Strict-Transport-Security") == "" {
				t.Errorf("status %d: no HSTS on the passthrough", resp.StatusCode)
			}
			if rig.refused.Load() != 0 {
				t.Error("the passthrough called Refuse")
			}
			rig.metric(t)
		})
	}
}

// With a whole network trusted, the app's neighbours in it stay clients of their
// own: their surface requests are served, the proxy's are judged by its headers,
// and whoever comes in under a relay's address is a stranger.
func TestHTTPGateServesTheNeighboursOfATrustedNetwork(t *testing.T) {
	rig := newHTTPGateRig(t, httpRigConfig{trusted: []string{"172.18.0.0/16", "10.0.0.9"}, gateways: []string{"172.18.0.1", "172.18.0.5"}})
	for _, tc := range []struct {
		name, peer string
		fields     []string
		status     int
		reached    bool
	}{
		{"a neighbour", "172.18.0.7", nil, http.StatusOK, true},
		{"the proxy with an encrypted client", "172.18.0.9", []string{"X-Forwarded-For", "198.51.100.7", "X-Forwarded-Proto", "https"}, http.StatusOK, true},
		{"the proxy with a plain client", "172.18.0.9", []string{"X-Forwarded-For", "198.51.100.7"}, http.StatusForbidden, false},
		{"a proxy entered by itself without a header", "10.0.0.9", nil, http.StatusForbidden, false},
		{"the gateway", "172.18.0.1", nil, http.StatusOK, false},
		{"the gateway saying https", "172.18.0.1", []string{"X-Forwarded-For", "198.51.100.7", "X-Forwarded-Proto", "https"}, http.StatusOK, false},
		{"the app's own address saying https", "172.18.0.5", []string{"X-Forwarded-Proto", "https"}, http.StatusOK, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := rig.reached.Load()
			resp := rig.surfaceGet(t, "/torznab/api?t=search&apikey=k", tc.peer, tc.fields...)
			if reached := rig.reached.Load() > before; resp.StatusCode != tc.status || reached != tc.reached {
				t.Errorf("status %d, reached %v; want %d, %v", resp.StatusCode, reached, tc.status, tc.reached)
			}
		})
	}
}
