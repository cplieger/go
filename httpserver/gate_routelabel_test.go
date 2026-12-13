package httpserver_test

import (
	"net/http"
	"testing"
	"time"
)

// accessPath waits for the access line and returns its path.
func (g *gateRig) accessPath(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, r := range g.logs.snapshot() {
			if p, ok := attrsOf(r)["path"].(string); ok {
				return p
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no access line")
	return ""
}

// Logging above the gate records the route the mux matched below it, for a
// route that returns and for one that panics.
func TestHTTPSGateKeepsTheRouteLabel(t *testing.T) {
	for _, arm := range []struct {
		name    string
		trusted []string
	}{
		{name: "a direct TLS peer"},
		{name: "a trusted peer forwarding HTTPS", trusted: []string{"127.0.0.1"}},
	} {
		t.Run(arm.name, func(t *testing.T) {
			for _, tc := range []struct {
				path, template string
				status         int
			}{
				{path: "/items/7", template: "/items/{id}", status: http.StatusOK},
				{path: "/boom/7", template: "/boom/{id}", status: http.StatusInternalServerError},
			} {
				t.Run(tc.path, func(t *testing.T) {
					rig := newHTTPSGateRig(t, gateRigConfig{trusted: arm.trusted})
					req := rig.request(t, http.MethodGet, tc.path)
					req.Header.Set("X-Forwarded-Proto", "https")
					resp := rig.do(t, req)
					if resp.StatusCode != tc.status {
						t.Fatalf("status %d, want %d", resp.StatusCode, tc.status)
					}
					if m := rig.metric(t); m.Path != tc.template || m.Status != tc.status {
						t.Errorf("metric path %q status %d, want %q and %d", m.Path, m.Status, tc.template, tc.status)
					}
					if p := rig.accessPath(t); p != tc.template {
						t.Errorf("access line path %q, want %q", p, tc.template)
					}
				})
			}
		})
	}
}
