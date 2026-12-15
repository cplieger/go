package httpserver_test

import (
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

// coversRig is HTTPSGate with names read from gateNames and a route,
// GET /covers, answering CrossOriginCovers for the table names in X-Covers.
func coversRig(t *testing.T, gateNames *atomic.Pointer[httpserver.CredentialNames], table httpserver.CredentialNames) *gateRig {
	t.Helper()
	return newHTTPSGateRig(t, gateRigConfig{
		publicURLs: []string{"https://app.example"},
		names:      func() httpserver.CredentialNames { return *gateNames.Load() },
		routes: func(mux *http.ServeMux) {
			mux.HandleFunc("GET /covers", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Covers", strconv.FormatBool(httpserver.CrossOriginCovers(r, table)))
			})
		},
	})
}

func (g *gateRig) covers(t *testing.T) string {
	t.Helper()
	resp := g.do(t, g.request(t, http.MethodGet, "/covers"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /covers: status %d, want 200", resp.StatusCode)
	}
	return resp.Header.Get("X-Covers")
}

func TestCrossOriginCoversBelowAGate(t *testing.T) {
	sid := httpserver.CredentialNames{Cookies: []string{"sid"}}
	everyWrite := httpserver.CredentialNames{EveryWrite: true}
	for _, tc := range []struct {
		name        string
		gate, table httpserver.CredentialNames
		want        string
	}{
		{"the gate checks the table's cookie", sid, sid, "true"},
		{"the gate checks the table's cookie in another case", httpserver.CredentialNames{Cookies: []string{"SID"}}, sid, "true"},
		{"the gate checks more cookies than the table names", httpserver.CredentialNames{Cookies: []string{"sid", "tok"}}, sid, "true"},
		{"the gate leaves out one of the table's cookies", sid, httpserver.CredentialNames{Cookies: []string{"sid", "tok"}}, "false"},
		{"the gate names no cookie and mounts no check", httpserver.CredentialNames{}, sid, "false"},
		{"the gate names only query parameters", httpserver.CredentialNames{QueryParams: []string{"apikey"}}, sid, "false"},
		{"the gate checks cookies, the table every write", sid, everyWrite, "false"},
		{"the gate checks every write", everyWrite, httpserver.CredentialNames{Cookies: []string{"sid"}, EveryWrite: true}, "true"},
		{"the gate checks every write, the table only a cookie", everyWrite, sid, "true"},
		{"the table names no cookie and no EveryWrite", httpserver.CredentialNames{}, httpserver.CredentialNames{QueryParams: []string{"apikey"}}, "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p atomic.Pointer[httpserver.CredentialNames]
			p.Store(&tc.gate)
			if got := coversRig(t, &p, tc.table).covers(t); got != tc.want {
				t.Errorf("CrossOriginCovers = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestCrossOriginCoversFollowsTheSaves(t *testing.T) {
	table := httpserver.CredentialNames{Cookies: []string{"sid", "tok"}}
	n := namesOf([]string{"sid"}, false)
	rig := coversRig(t, n, table)
	n.Store(&table)
	if got := rig.covers(t); got != "false" {
		t.Errorf("before the Save: CrossOriginCovers = %s, want false", got)
	}
	if err := rig.certs.Save(rig.certs.Authorities(), func() error { return nil }); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if got := rig.covers(t); got != "true" {
		t.Errorf("after the Save: CrossOriginCovers = %s, want true", got)
	}
}

func TestCrossOriginCoversKeepsTheNamesItWasBuiltFrom(t *testing.T) {
	cookies := []string{"sid"}
	n := namesOf(cookies, false)
	sid := coversRig(t, n, httpserver.CredentialNames{Cookies: []string{"sid"}})
	tok := coversRig(t, n, httpserver.CredentialNames{Cookies: []string{"tok"}})
	cookies[0] = "tok"
	if got := sid.covers(t); got != "true" {
		t.Errorf("CrossOriginCovers(sid) after the caller's overwrite = %s, want true", got)
	}
	if got := tok.covers(t); got != "false" {
		t.Errorf("CrossOriginCovers(tok) before a Save = %s, want false", got)
	}
}

func TestCrossOriginCoversOutsideAGate(t *testing.T) {
	r, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://app.example/items", http.NoBody)
	if httpserver.CrossOriginCovers(r, httpserver.CredentialNames{}) {
		t.Error("CrossOriginCovers = true with no gate, want false")
	}
}

func TestWithTestAuthorityCovering(t *testing.T) {
	sid := httpserver.CredentialNames{Cookies: []string{"sid"}}
	request := func(t *testing.T, mark func(*http.Request) *http.Request) *http.Request {
		t.Helper()
		r, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://app.example/items", http.NoBody)
		return mark(r)
	}
	t.Run("the plain form covers no cookie", func(t *testing.T) {
		r := request(t, func(r *http.Request) *http.Request {
			return r.WithContext(httpserver.WithTestAuthority(r.Context(), "app.example"))
		})
		if httpserver.CrossOriginCovers(r, sid) {
			t.Error("CrossOriginCovers(sid) = true, want false")
		}
		if !httpserver.CrossOriginCovers(r, httpserver.CredentialNames{}) {
			t.Error("CrossOriginCovers(no names) = false, want true")
		}
	})
	t.Run("the covering form covers its names and no more", func(t *testing.T) {
		gate := httpserver.CredentialNames{Cookies: []string{"sid"}}
		r := request(t, func(r *http.Request) *http.Request {
			return r.WithContext(httpserver.WithTestAuthorityCovering(r.Context(), "app.example:8443", gate))
		})
		gate.Cookies[0] = "tok"
		if entry, ok := httpserver.MatchedAuthority(r.Context()); entry != "app.example:8443" || !ok {
			t.Errorf("MatchedAuthority = %q, %v; want app.example:8443, true", entry, ok)
		}
		if httpserver.CountsAsHTTPS(r.Context()) {
			t.Error("CountsAsHTTPS = true, want false")
		}
		if !httpserver.CrossOriginCovers(r, sid) {
			t.Error("CrossOriginCovers(sid) = false, want true")
		}
		for _, n := range []httpserver.CredentialNames{
			{Cookies: []string{"tok"}},
			{Cookies: []string{"sid"}, EveryWrite: true},
		} {
			if httpserver.CrossOriginCovers(r, n) {
				t.Errorf("CrossOriginCovers(%v) = true, want false", n)
			}
		}
	})
	t.Run("the covering form with EveryWrite covers every write", func(t *testing.T) {
		r := request(t, func(r *http.Request) *http.Request {
			return r.WithContext(httpserver.WithTestAuthorityCovering(r.Context(), "app.example", httpserver.CredentialNames{EveryWrite: true}))
		})
		for _, n := range []httpserver.CredentialNames{
			{Cookies: []string{"sid"}, EveryWrite: true},
			{Cookies: []string{"other"}},
		} {
			if !httpserver.CrossOriginCovers(r, n) {
				t.Errorf("CrossOriginCovers(%v) = false, want true", n)
			}
		}
	})
}
