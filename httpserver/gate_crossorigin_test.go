package httpserver_test

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
)

// crossOriginRig is HTTPSGate with names read from n, its Errors marking
// each refusal it writes with X-Gate-Errors.
func crossOriginRig(t *testing.T, n *atomic.Pointer[httpserver.CredentialNames]) *gateRig {
	t.Helper()
	return newHTTPSGateRig(t, gateRigConfig{
		publicURLs: []string{"https://app.example"},
		names:      func() httpserver.CredentialNames { return *n.Load() },
		edit: func(g *httpserver.GateConfig) {
			g.Errors = func(w http.ResponseWriter, r *http.Request, status int, code errcode.Code, msg string) {
				w.Header().Set("X-Gate-Errors", "1")
				httpserver.WriteError(w, r, status, code, msg)
			}
		},
	})
}

func namesOf(cookies []string, everyWrite bool) *atomic.Pointer[httpserver.CredentialNames] {
	var p atomic.Pointer[httpserver.CredentialNames]
	p.Store(&httpserver.CredentialNames{Cookies: cookies, EveryWrite: everyWrite})
	return &p
}

// post sends a write to the rig with the given header fields.
func (g *gateRig) post(t *testing.T, fields ...string) *gateAnswer {
	t.Helper()
	req := g.request(t, http.MethodPost, "/items")
	for i := 0; i+1 < len(fields); i += 2 {
		req.Header.Add(fields[i], fields[i+1])
	}
	return g.do(t, req)
}

// socket asks the rig for a WebSocket with the given header fields.
func (g *gateRig) socket(t *testing.T, fields ...string) *gateAnswer {
	t.Helper()
	req := g.request(t, http.MethodGet, "/items/1")
	for i, all := 0, append([]string{"Connection", "Upgrade", "Upgrade", "websocket"}, fields...); i+1 < len(all); i += 2 {
		req.Header.Add(all[i], all[i+1])
	}
	return g.do(t, req)
}

// wantCrossOriginRefused checks a 403 cross_origin_refused written through
// GateConfig.Errors and recorded as the request's refusal.
func wantCrossOriginRefused(t *testing.T, g *gateRig, resp *gateAnswer) {
	t.Helper()
	if resp.StatusCode != http.StatusForbidden || errorCode(t, resp) != "cross_origin_refused" || resp.Header.Get("X-Gate-Errors") != "1" {
		t.Errorf("status %d, errors %q; want 403 cross_origin_refused through GateConfig.Errors", resp.StatusCode, resp.Header.Get("X-Gate-Errors"))
	}
	if m := g.metric(t); m.Refusal != "cross_origin_refused" {
		t.Errorf("metric refusal %q, want cross_origin_refused", m.Refusal)
	}
}

func wantServed(t *testing.T, g *gateRig, resp *gateAnswer) {
	t.Helper()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status %d, want 200", resp.StatusCode)
	}
	if m := g.metric(t); m.Refusal != "" {
		t.Errorf("metric refusal %q on a served request", m.Refusal)
	}
}

func TestHTTPSGateMountsCrossOrigin(t *testing.T) {
	t.Run("a cookie write with neither header", func(t *testing.T) {
		rig := crossOriginRig(t, namesOf([]string{"sid"}, false))
		wantCrossOriginRefused(t, rig, rig.post(t, "Cookie", "sid=1"))
	})
	t.Run("a cookie write with Sec-Fetch-Site: none", func(t *testing.T) {
		rig := crossOriginRig(t, namesOf([]string{"sid"}, false))
		wantCrossOriginRefused(t, rig, rig.post(t, "Cookie", "sid=1", "Sec-Fetch-Site", "none"))
	})
	t.Run("a cookie write from a configured origin", func(t *testing.T) {
		rig := crossOriginRig(t, namesOf([]string{"sid"}, false))
		wantServed(t, rig, rig.post(t, "Cookie", "sid=1", "Origin", "https://app.example"))
	})
	t.Run("a write carrying no listed cookie", func(t *testing.T) {
		rig := crossOriginRig(t, namesOf([]string{"sid"}, false))
		wantServed(t, rig, rig.post(t, "Cookie", "theme=dark"))
	})
	t.Run("no cookie and no EveryWrite checks no write", func(t *testing.T) {
		rig := crossOriginRig(t, namesOf(nil, false))
		wantServed(t, rig, rig.post(t, "Cookie", "sid=1", "Origin", "https://evil.example"))
	})
	t.Run("no cookie and no EveryWrite still checks a page's WebSocket", func(t *testing.T) {
		rig := crossOriginRig(t, namesOf(nil, false))
		wantCrossOriginRefused(t, rig, rig.socket(t, "Origin", "https://evil.example"))
		wantServed(t, rig, rig.socket(t, "Origin", "https://app.example"))
		wantServed(t, rig, rig.socket(t))
	})
	t.Run("EveryWrite refuses a cookie-free write with neither header", func(t *testing.T) {
		rig := crossOriginRig(t, namesOf(nil, true))
		wantCrossOriginRefused(t, rig, rig.post(t))
		wantServed(t, rig, rig.post(t, "Sec-Fetch-Site", "same-origin"))
	})
}

func TestHTTPSGateCrossOriginFollowsTheSaves(t *testing.T) {
	t.Run("an alias added by a Save", func(t *testing.T) {
		rig := crossOriginRig(t, namesOf([]string{"sid"}, false))
		wantCrossOriginRefused(t, rig, rig.post(t, "Cookie", "sid=1", "Origin", "https://alias.example"))
		a, _ := httpserver.NewAuthorities([]string{"https://app.example"}, []string{"https://alias.example"})
		if err := rig.certs.Save(a, func() error { return nil }); err != nil {
			t.Fatalf("Save: %v", err)
		}
		wantServed(t, rig, rig.post(t, "Cookie", "sid=1", "Origin", "https://alias.example"))
	})
	t.Run("a cookie name returned between saves", func(t *testing.T) {
		n := namesOf([]string{"sid"}, false)
		rig := crossOriginRig(t, n)
		n.Store(&httpserver.CredentialNames{Cookies: []string{"sid", "tok"}})
		wantServed(t, rig, rig.post(t, "Cookie", "tok=1"))
		if err := rig.certs.Save(rig.certs.Authorities(), func() error { return nil }); err != nil {
			t.Fatalf("Save: %v", err)
		}
		wantCrossOriginRefused(t, rig, rig.post(t, "Cookie", "tok=1"))
	})
	t.Run("a non-token cookie name fails the Save", func(t *testing.T) {
		n := namesOf([]string{"sid"}, false)
		rig := crossOriginRig(t, n)
		before, fp := rig.certs.Authorities(), rig.certs.ServingFingerprint()
		n.Store(&httpserver.CredentialNames{Cookies: []string{"sid", "bad name"}})
		a, _ := httpserver.NewAuthorities([]string{"https://app.example"}, []string{"https://alias.example"})
		persisted := false
		err := rig.certs.Save(a, func() error { persisted = true; return nil })
		if err == nil || !strings.Contains(err.Error(), "HTTPSGate") || !strings.Contains(err.Error(), "Cookies[1]") {
			t.Fatalf("Save = %v, want an error naming HTTPSGate and Cookies[1]", err)
		}
		if strings.Contains(err.Error(), "bad name") {
			t.Errorf("error %q carries the name itself", err)
		}
		if persisted || rig.certs.Authorities() != before || rig.certs.ServingFingerprint() != fp {
			t.Errorf("persisted %v, list kept %v, leaf kept %v; want nothing changed",
				persisted, rig.certs.Authorities() == before, rig.certs.ServingFingerprint() == fp)
		}
	})
}
