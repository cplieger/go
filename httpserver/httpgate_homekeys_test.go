package httpserver_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

func homeKeys(c *httpserver.GateConfig) { c.HomeKeys = true }

func TestHTTPGate_aKeyFromHome(t *testing.T) {
	type send struct {
		method, path, body, peer string
		fields                   []string
	}
	key := []string{"Authorization", "Bearer made-up"}
	for name, c := range map[string]struct {
		send
		cfg  httpRigConfig
		want int
		code string // "" for a request that reaches the app
	}{
		"a read":                       {send: send{fields: key}, want: 200},
		"a write with a body":          {send: send{method: "POST", path: "/items", body: "{}", fields: key}, want: 200},
		"another method":               {send: send{method: "DELETE", path: "/items", fields: key}, want: 200},
		"from the home network":        {send: send{peer: "192.168.1.5", fields: key}, want: 200},
		"from home by IPv6":            {send: send{peer: "fd00::5", fields: key}, want: 200},
		"bearer in lower case":         {send: send{fields: []string{"Authorization", "bearer made-up"}}, want: 200},
		"beside a cookie of no app":    {send: send{fields: append([]string{"Cookie", "theme=dark"}, key...)}, want: 200},
		"a public address":             {send: send{peer: "203.0.113.5", fields: key}, want: 403, code: "auth_https_required"},
		"a relay of the host":          {send: send{peer: "192.168.1.1", fields: key}, cfg: httpRigConfig{gateways: []string{"192.168.1.1"}}, want: 403, code: "auth_https_required"},
		"relays that nobody can read":  {send: send{fields: key}, cfg: httpRigConfig{unreadable: true}, want: 403, code: "auth_https_required"},
		"a write from outside":         {send: send{method: "POST", path: "/items", body: "{}", peer: "203.0.113.5", fields: key}, want: 403, code: "auth_https_required"},
		"with the session's cookie":    {send: send{fields: append([]string{"Cookie", "sid=1"}, key...)}, want: 403, code: "auth_https_required"},
		"with one in the address too":  {send: send{path: "/items/1?token=made-up", fields: key}, want: 403, code: "auth_https_required"},
		"two keys":                     {send: send{fields: append([]string{"Authorization", "Bearer another"}, key...)}, want: 403, code: "auth_https_required"},
		"a name and a password":        {send: send{fields: []string{"Authorization", "Basic made-up"}}, want: 403, code: "auth_https_required"},
		"no key after the word":        {send: send{fields: []string{"Authorization", "Bearer "}}, want: 403, code: "auth_https_required"},
		"a write without a key":        {send: send{method: "POST", path: "/items", body: "{}"}, want: 403, code: "auth_https_required"},
		"the question of a browser":    {send: send{method: "OPTIONS", path: "/items", fields: []string{"Origin", "http://elsewhere.test", "Access-Control-Request-Headers", "authorization"}}, want: 403, code: "auth_https_required"},
		"a path that is not canonical": {send: send{method: "POST", path: "//items", body: "{}", fields: key}, want: 400, code: "non_canonical_path"},
		"a Host that is not listed":    {send: send{fields: append([]string{"Host", "elsewhere.test"}, key...)}, want: 403, code: "host_not_allowed"},
		"through an unnamed proxy":     {send: send{peer: "192.168.1.5", fields: append([]string{"X-Forwarded-For", "203.0.113.5"}, key...)}, want: 403, code: "auth_https_required"},
		"where the app did not ask":    {send: send{fields: key}, cfg: httpRigConfig{edit: func(*httpserver.GateConfig) {}}, want: 403, code: "auth_https_required"},
	} {
		t.Run(name, func(t *testing.T) {
			if c.cfg.edit == nil {
				c.cfg.edit = homeKeys
			}
			rig := newHTTPGateRig(t, c.cfg)
			if c.method == "" {
				c.method = http.MethodGet
			}
			if c.path == "" {
				c.path = "/items/1"
			}
			req := rig.request(t, c.method, c.path)
			if c.body != "" {
				req.Body, req.ContentLength = io.NopCloser(strings.NewReader(c.body)), int64(len(c.body))
			}
			if c.peer != "" {
				req.Header.Set(testPeerHeader, c.peer)
			}
			for i := 0; i+1 < len(c.fields); i += 2 {
				if c.fields[i] == "Host" {
					req.Host = c.fields[i+1]
					continue
				}
				req.Header.Add(c.fields[i], c.fields[i+1])
			}
			resp := rig.do(t, req)
			if resp.StatusCode != c.want {
				t.Fatalf("status %d, want %d", resp.StatusCode, c.want)
			}
			if c.code != "" {
				if got := string(errorCode(t, resp)); got != c.code || rig.reached.Load() != 0 {
					t.Errorf("code %q, %d requests reached the app; want %q and none", got, rig.reached.Load(), c.code)
				}
				return
			}
			if rig.reached.Load() != 1 || resp.Header.Get("X-Https") != "false" || resp.Header.Get("X-Entry-Ok") != "true" || resp.Header.Get("Strict-Transport-Security") != "" {
				t.Errorf("reached %d, CountsAsHTTPS %s, MatchedAuthority %s, HSTS %q; want the app reached by a request that is not HTTPS",
					rig.reached.Load(), resp.Header.Get("X-Https"), resp.Header.Get("X-Entry-Ok"), resp.Header.Get("Strict-Transport-Security"))
			}
		})
	}
}

// A surface has a credential of its own, so a key on its path is refused in its words.
func TestHTTPGate_aKeyFromHomeOnASurface(t *testing.T) {
	rig := newHTTPGateRig(t, httpRigConfig{edit: homeKeys})
	resp := rig.surfaceGet(t, "/torznab/api?t=caps", "", "Authorization", "Bearer made-up")
	if rig.refused.Load() != 1 || rig.reached.Load() != 0 {
		t.Errorf("status %d, Refuse calls %d, reached %d; want the surface's Refuse", resp.StatusCode, rig.refused.Load(), rig.reached.Load())
	}
	// ServeMux routes this spelling to the surface too.
	if resp = rig.surfaceGet(t, "/%74orznab/api?t=caps", "", "Authorization", "Bearer made-up"); resp.StatusCode != http.StatusForbidden || rig.reached.Load() != 0 {
		t.Errorf("in another spelling: status %d, reached %d; want 403 and none", resp.StatusCode, rig.reached.Load())
	}
}

// An app on OpenPorts asks for it in one line, and the HTTPS port stays as it is.
func TestPorts_aKeyFromHome(t *testing.T) {
	c := portsOf(t)
	c.HomeKeys = true
	c.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if httpserver.CountsAsHTTPS(r.Context()) {
			w.WriteHeader(http.StatusAccepted)
		}
	})
	_, app, stop := openPorts(t, c)
	for url, want := range map[string]int{"http://" + c.Addrs.Plain + "/": http.StatusOK, app.https("/"): http.StatusAccepted} {
		resp := app.send(t, http.MethodPost, url, "", "Authorization", "Bearer made-up")
		if resp.StatusCode != want {
			t.Errorf("POST %s with a key = %d, want %d", url, resp.StatusCode, want)
		}
	}
	if err := stop(); err != nil {
		t.Errorf("Run = %v", err)
	}
}
