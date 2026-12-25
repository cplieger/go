package serve

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/api"
	"github.com/cplieger/go/httpserver/v3"
)

var secret = strings.Repeat("test", 8) // the shortest that is taken

// Behind Docker every caller looks like the gateway. A proxy with the secret
// is believed all the same, and nobody else is.
func TestProxySecret(t *testing.T) {
	var blind atomic.Int32
	r := serving(t, func(a netip.Addr) bool { return a.IsLoopback() }, func(c *Config) {
		c.ProxySecret, c.Blind = secret, func() { blind.Add(1) }
		c.PublicURLs = []string{"https://app.example.org"}
		c.Page = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "page "+r.Header.Get(secretHeader))
		})
		c.Foreign = []Foreign{{Path: "/feed", Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "feed "+r.Header.Get(secretHeader))
		}), Refuse: func(w http.ResponseWriter, _ *http.Request, code api.Code) {
			_, _ = io.WriteString(w, "refused "+code.Name)
		}}}
	})
	plain, https := "http://"+r.s.Plain.String(), "https://"+r.s.HTTPS.String()
	const ann, host, from, tls = "Cookie: session=ann", "Host: app.example.org", "X-Forwarded-For: 192.168.77.20", "X-Forwarded-Proto: https"
	right, wrong := secretHeader+": "+secret, secretHeader+": "+strings.Repeat("Test", 8)
	for _, c := range []struct {
		name, url, want string
		heads           []string
	}{
		{"the plain port", plain + "/api/me", `"ann from 192.168.77.20"`, []string{right, from, tls, ann}},
		{"the encrypted port", https + "/api/me", `"ann from 192.168.77.20"`, []string{right, from, tls, ann}},
		{"what the caller claimed", plain + "/api/me", `"ann from 192.168.77.20"`, []string{right, "X-Forwarded-For: 10.1.1.1, 192.168.77.20", tls, ann}},
		{"a page", plain + "/", "page ", []string{right, from, tls}},
		{"a feed", plain + "/feed", "feed ", []string{right, from, tls}},
		{"a key that came in the clear", plain + "/api/me", "encryption_needed", []string{right, from, "X-Forwarded-Proto: http", "Authorization: Bearer small"}},
		{"a proxy that says too little", plain + "/api/me", "forwarded_proto_required", []string{right, from}},
		{"another secret", plain + "/api/me", "proxy_secret_wrong", []string{wrong, from, tls, ann}},
		{"another secret, encrypted", https + "/", "proxy_secret_wrong", []string{wrong, from, tls}},
		{"another secret, for a feed", plain + "/feed", "refused proxy_secret_wrong", []string{wrong, from, tls}},
		{"the caller's beside the proxy's", plain + "/api/me", "proxy_secret_wrong", []string{wrong, right, from, tls, ann}},
		{"an empty one", plain + "/api/me", "proxy_secret_wrong", []string{secretHeader + ": ", from, tls, ann}},
	} {
		if _, _, body, _ := r.ask(t, "GET", c.url, append(c.heads, host)...); !strings.Contains(body, c.want) || strings.Contains(body, secret) {
			t.Errorf("%s: %s, want %s", c.name, body, c.want)
		}
	}
	if n := blind.Load(); n != 0 {
		t.Errorf("blind %d times although every address was known", n)
	}

	// Without it nobody is believed, and the app says that it cannot see.
	if _, _, body, _ := r.ask(t, "GET", https+"/api/me", host, from, tls); !strings.Contains(body, "sign_in_needed") || blind.Load() != 0 {
		t.Errorf("a visitor nobody can see: %s, blind %d times", body, blind.Load())
	}
	for range 2 {
		if _, _, body, _ := r.ask(t, "GET", https+"/api/me", host, from, tls, ann); !strings.Contains(body, `"ann"`) {
			t.Error("without the secret:", body)
		}
	}
	if n := blind.Load(); n != 1 || !r.log.holds("cannot see where people come from") {
		t.Errorf("blind %d times, want once and in the log", n)
	}
	if r.log.holds(secret) {
		t.Error("the secret is in the log")
	}
}

// A short secret can be guessed, and a gateway among the proxies is said at
// once, not only when somebody comes.
func TestProxySettings(t *testing.T) {
	h, err := api.New(api.Config{Title: "t", Version: "1.0", Guard: func(*http.Request, string) (*api.Who, error) { return nil, api.Refuse(api.SignInNeeded, "") }})
	if err != nil {
		t.Fatal(err)
	}
	blind := 0
	c := Config{Name: "t", Data: t.TempDir(), HTTPS: "127.0.0.1:0", Plain: "127.0.0.1:0", Ops: "127.0.0.1:0", Log: slog.New(slog.DiscardHandler), Blind: func() { blind++ }}
	c.ProxySecret = secret[1:]
	if s, err := open(t.Context(), h, c, atHome); err == nil {
		_ = s.Close()
		t.Error("a secret of 31 characters is taken")
	}
	c.ProxySecret, c.Proxies = "", []string{"172.16.0.0/12"}
	s, err := open(t.Context(), h, c, atHome)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil || blind != 1 {
		t.Errorf("closing: %v; blind %d times, want once", err, blind)
	}
}

// The address that stands for a proven proxy proves nothing by itself, and
// only somebody from inside makes the app say that it is blind.
func TestIntroduced(t *testing.T) {
	trusted, _ := httpserver.NewTrustedProxies(t.Context(), []string{proven}, slog.New(slog.DiscardHandler))
	defer trusted.Close()
	blind := 0
	f := &front{cfg: Config{ProxySecret: secret, Cookies: []string{"session"}}, trusted: trusted, forwarder: atHome, blind: func() { blind++ }}
	for _, c := range []struct {
		name, peer string
		heads      map[string]string
		blind      int
		from       string
	}{
		{"somebody with the address, no secret", "[100::1]:5", map[string]string{"X-Forwarded-For": "192.168.77.20", "Cookie": "session=x"}, 0, ""},
		{"the proxy", "172.17.0.1:5", map[string]string{"X-Forwarded-For": "192.168.77.20", "Cookie": "session=x", secretHeader: secret}, 0, "192.168.77.20"},
		{"a stranger who pretends a proxy", "203.0.113.9:5", map[string]string{"X-Forwarded-For": "192.168.77.20", "Cookie": "session=x"}, 0, ""},
		{"a proxy nobody named", "172.17.0.9:5", map[string]string{"X-Forwarded-For": "192.168.77.20", "Cookie": "session=x"}, 1, ""},
		{"the same without a sign-in", "172.17.0.9:5", map[string]string{"X-Forwarded-For": "192.168.77.20"}, 0, ""},
		{"straight from home", "192.168.77.20:5", map[string]string{"Cookie": "session=x"}, 0, "192.168.77.20"},
	} {
		blind = 0
		req := httptest.NewRequest(http.MethodGet, "/api/me", http.NoBody)
		req.RemoteAddr = c.peer
		for k, v := range c.heads {
			req.Header.Set(k, v)
		}
		var from netip.Addr
		f.introduced(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { from = f.client(r) })).ServeHTTP(httptest.NewRecorder(), req)
		want := netip.Addr{}
		if c.from != "" {
			want = netip.MustParseAddr(c.from)
		}
		if from != want || blind != c.blind {
			t.Errorf("%s: from %v, blind %d; want %v, %d", c.name, from, blind, want, c.blind)
		}
	}
}
