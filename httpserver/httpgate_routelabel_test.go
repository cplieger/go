package httpserver_test

import (
	"net/http"
	"testing"
)

// Logging above HTTPGate records the route matched below it, on the direct
// surface arm and on the passthrough, for a route that returns and for one
// that panics.
func TestHTTPGateKeepsTheRouteLabel(t *testing.T) {
	for _, arm := range []struct {
		name    string
		trusted []string
	}{
		{name: "the direct surface arm"},
		{name: "the trusted-HTTPS passthrough", trusted: []string{"127.0.0.1"}},
	} {
		t.Run(arm.name, func(t *testing.T) {
			for _, tc := range []struct {
				path, template string
				status         int
			}{
				{path: "/torznab/caps", template: "/torznab/{op}", status: http.StatusOK},
				{path: "/torznab/boom/7", template: "/torznab/boom/{id}", status: http.StatusInternalServerError},
			} {
				t.Run(tc.path, func(t *testing.T) {
					rig := newHTTPGateRig(t, httpRigConfig{trusted: arm.trusted})
					resp := rig.surfaceGet(t, tc.path, "", "X-Forwarded-Proto", "https")
					if resp.StatusCode != tc.status {
						t.Fatalf("status %d, want %d", resp.StatusCode, tc.status)
					}
					if m := rig.metric(t); m.Path != tc.template || m.Status != tc.status {
						t.Errorf("metric path %q status %d, want %q and %d", m.Path, m.Status, tc.template, tc.status)
					}
					if p := (&gateRig{logs: rig.logs}).accessPath(t); p != tc.template {
						t.Errorf("access line path %q, want %q", p, tc.template)
					}
				})
			}
		})
	}
}
