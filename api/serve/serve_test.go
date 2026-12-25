package serve

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/api"
	"github.com/cplieger/go/httpserver/v3"
)

type none struct{}

// tooStrong is a refusal of the sign-in's own, which no call lists.
var tooStrong = api.Code{Name: "key_too_strong_for_http", Status: 403, About: "Replace this key and use the https address."}

type me struct {
	Name string `json:"name"`
}

type running struct {
	s      *Server
	client *http.Client
	stop   func() error
	log    *lines
}

// lines is a log that many goroutines may write.
type lines struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lines) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(b)
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// holds waits a moment for text: a log line comes after its answer.
func (l *lines) holds(text string) bool {
	for range 100 {
		if strings.Contains(l.String(), text) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// serving starts an app with one person and two keys on this machine.
func serving(t *testing.T, forwarder func(netip.Addr) bool, change func(*Config)) *running {
	t.Helper()
	return servingCalls(t, forwarder, change, nil)
}

// servingCalls has more calls and may change who somebody is.
func servingCalls(t *testing.T, forwarder func(netip.Addr) bool, change func(*Config), known func(*api.Who), more ...api.Call) *running {
	t.Helper()
	guard := func(r *http.Request, _ string) (*api.Who, error) {
		who := map[string]string{"Bearer small": "small", "Bearer grave": "grave"}[r.Header.Get("Authorization")]
		if c, err := r.Cookie("session"); err == nil && c.Value == "ann" {
			who = "ann"
		}
		switch {
		case who == "":
			return nil, api.Refuse(api.SignInNeeded, "")
		case who == "grave" && api.Unencrypted(r): // access's rule: a powerful key never in the clear
			return nil, api.Refuse(tooStrong, "")
		}
		name := who
		if api.Unencrypted(r) {
			name += " in the clear"
		}
		if from, ok := api.ClientAddr(r); ok {
			name += " from " + from.String()
		}
		w := &api.Who{Context: r.Context(), ID: who, Name: name}
		if known != nil {
			known(w)
		}
		return w, nil
	}
	h, err := api.New(api.Config{
		Title: "t", Version: "1.0", Guard: guard, GuardCodes: []api.Code{tooStrong},
		Calls: append(more, []api.Call{
			{Name: "me.get", Method: "GET", Path: "/api/me", Needs: api.SignedIn, About: "Who am I.", Handle: api.Do(func(ctx context.Context, _ none) (me, error) {
				return me{Name: api.Caller(ctx).Name}, nil
			})},
			{Name: "me.poke", Method: "POST", Path: "/api/poke", Needs: api.SignedIn, About: "A write.", Handle: api.Do(func(context.Context, none) (api.None, error) { return api.None{}, nil })},
			{Name: "session.start", Method: "POST", Path: "/api/sign-in", Needs: api.Public, About: "Signs in.", Handle: api.Do(func(context.Context, none) (api.None, error) { return api.None{}, nil })},
			{Name: "me.wait", Method: "GET", Path: "/api/wait", Needs: api.SignedIn, About: "Waits.", Hold: time.Minute, Handle: api.Do(func(ctx context.Context, _ none) (api.None, error) {
				<-ctx.Done()
				return api.None{}, ctx.Err()
			})},
		}...),
	})
	if err != nil {
		t.Fatal(err)
	}
	dir, log := t.TempDir(), &lines{}
	cfg := Config{
		Name: "trial", Data: dir, HTTPS: "127.0.0.1:0", Plain: "127.0.0.1:0", Ops: "127.0.0.1:0", Cookies: []string{"session"},
		Page: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "the page") }),
		Log:  slog.New(slog.NewTextHandler(log, nil)),
	}
	if change != nil {
		change(&cfg)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s, err := open(ctx, h, cfg, forwarder)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Run() }()
	var ended bool
	stop := func() error {
		if ended {
			return nil
		}
		ended = true
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("it does not stop")
			return nil
		}
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error("stopping:", err)
		}
	})
	pem, err := os.ReadFile(filepath.Join(dir, "tls-public", "bundle.pem"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)
	return &running{s: s, stop: stop, log: log, client: &http.Client{
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func atHome(netip.Addr) bool    { return false }
func cannotSee(netip.Addr) bool { return true }

// ask sends one request and answers status, code and body.
func (r *running) ask(t *testing.T, method, url string, heads ...string) (int, string, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range heads {
		k, v, _ := strings.Cut(h, ": ")
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Add(k, v)
	}
	res, err := r.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	var e struct {
		Code      string `json:"code"`
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(b, &e)
	if res.StatusCode >= 400 && (e.Code == "" || e.RequestID == "" || !r.log.holds("request_id="+e.RequestID)) {
		t.Errorf("%s %s: not the one error form, or its id is not in the log: %d %s", method, url, res.StatusCode, b)
	}
	return res.StatusCode, e.Code, string(b), res.Header
}

const (
	small = "Authorization: Bearer small"
	grave = "Authorization: Bearer grave"
	ann   = "Cookie: session=ann"
)

func TestTwoPorts(t *testing.T) {
	r := serving(t, atHome, nil)
	enc, plain := "https://"+r.s.HTTPS.String(), "http://"+r.s.Plain.String()
	for _, c := range []struct {
		what, method, url string
		heads             []string
		status            int
		code, says        string
	}{
		{"a person, encrypted", "GET", enc + "/api/me", []string{ann}, 200, "", `"name":"ann from 127.0.0.1"`},
		{"a key, encrypted", "GET", enc + "/api/me", []string{small}, 200, "", `"name":"small from 127.0.0.1"`},
		{"a powerful key, encrypted", "GET", enc + "/api/me", []string{grave}, 200, "", `"name":"grave from 127.0.0.1"`},
		{"nobody", "GET", enc + "/api/me", nil, 401, "sign_in_needed", ""},
		{"the page", "GET", enc + "/titles", nil, 200, "", "the page"},
		{"another host name", "GET", enc + "/api/me", []string{ann, "Host: evil.example"}, 403, "host_not_allowed", ""},
		{"a write from another site", "POST", enc + "/api/poke", []string{ann, "Origin: https://evil.example", "Sec-Fetch-Site: cross-site"}, 403, "", ""},
		{"no call here", "GET", enc + "/api/nothing", nil, 404, "not_found", ""},

		{"a key from home, plain", "GET", plain + "/api/me", []string{small}, 200, "", "small in the clear from 127.0.0.1"},
		{"its write", "POST", plain + "/api/poke", []string{small}, 204, "", ""},
		{"a powerful key, plain", "GET", plain + "/api/me", []string{grave}, 403, "key_too_strong_for_http", ""},
		{"a person, plain", "GET", plain + "/api/me", []string{ann}, 403, "encryption_needed", ""},
		{"a person and a key, plain", "GET", plain + "/api/me", []string{ann, small}, 403, "encryption_needed", ""},
		{"two keys, plain", "GET", plain + "/api/me", []string{small, small}, 403, "encryption_needed", ""},
		{"a write without anything, plain", "POST", plain + "/api/poke", nil, 403, "encryption_needed", ""},
		{"a key for the page, plain", "GET", plain + "/titles", []string{small}, 403, "encryption_needed", ""},
		{"through an unknown proxy, plain", "GET", plain + "/api/me", []string{small, "X-Forwarded-For: 203.0.113.9"}, 403, "home_unproven", ""},
		{"a public call with any key, plain", "POST", plain + "/api/sign-in", []string{"Authorization: Bearer made-up"}, 403, "encryption_needed", ""},
		{"a public call, encrypted", "POST", enc + "/api/sign-in", nil, 204, "", ""},
		{"the same name without encryption", "POST", enc + "/api/sign-in", []string{"Origin: http://" + r.s.HTTPS.String()}, 403, "other_site", ""},
		{"a write to the page", "POST", enc + "/titles", nil, 405, "wrong_method", ""},
		{"a crooked address, plain", "GET", plain + "/api/%2e%2e/me", []string{small}, 400, "non_canonical_path", ""},
	} {
		status, code, body, _ := r.ask(t, c.method, c.url, c.heads...)
		if status != c.status || c.code != "" && code != c.code || !strings.Contains(body, c.says) {
			t.Errorf("%s: %d %s %s, want %d %s %s", c.what, status, code, body, c.status, c.code, c.says)
		}
	}
	status, _, _, head := r.ask(t, "GET", plain+"/titles?a=1")
	if status != 308 || head.Get("Location") != enc+"/titles?a=1" {
		t.Errorf("a page on the plain port: %d %q", status, head.Get("Location"))
	}
}

// What was sent stays out of the log: no key, no cookie, no query.
func TestLogHoldsNoSecret(t *testing.T) {
	r := serving(t, atHome, nil)
	for _, base := range []string{"https://" + r.s.HTTPS.String(), "http://" + r.s.Plain.String()} {
		r.ask(t, "GET", base+"/api/me?apikey=hunter2", "Authorization: Bearer hunter2")
		r.ask(t, "GET", base+"/titles?apikey=hunter2", "Cookie: session=hunter2")
	}
	if !r.log.holds("/api/me") || strings.Contains(r.log.String(), "hunter2") {
		t.Error(r.log.String())
	}
}

// In some Docker setups every caller seems to be the gateway. Then no key
// passes in the clear, and the answer says why.
func TestHomeUnproven(t *testing.T) {
	r := serving(t, cannotSee, nil)
	status, code, body, _ := r.ask(t, "GET", "http://"+r.s.Plain.String()+"/api/me", small)
	if port := fmt.Sprintf(`"port":%d`, r.s.HTTPS.(*net.TCPAddr).Port); status != 403 || code != "home_unproven" || !strings.Contains(body, "https address") || !strings.Contains(body, port) {
		t.Error(status, body)
	}
	if status, _, _, _ := r.ask(t, "GET", "https://"+r.s.HTTPS.String()+"/api/me", small); status != 200 {
		t.Error("encrypted it still works:", status)
	}
}

func TestHomeKeysOff(t *testing.T) {
	r := serving(t, atHome, func(c *Config) { c.NoHomeKeys = true })
	if status, code, _, _ := r.ask(t, "GET", "http://"+r.s.Plain.String()+"/api/me", small); status != 403 || code != "encryption_needed" {
		t.Error(status, code)
	}
}

// A call the page would answer for stops the start.
func TestCallOutsideItsPlace(t *testing.T) {
	h, err := api.New(api.Config{Title: "t", Version: "1.0", Calls: []api.Call{{Name: "x.get", Method: "GET", Path: "/old", Needs: api.Public, About: "x", Handle: api.Do(func(context.Context, none) (api.None, error) { return api.None{}, nil })}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), h, Config{Name: "t", Data: t.TempDir(), HTTPS: "127.0.0.1:0", Plain: "127.0.0.1:0", Ops: "127.0.0.1:0"}); err == nil || !strings.Contains(err.Error(), "/old") {
		t.Error(err)
	}
}

// Who counts as home, by address alone.
func TestFromHome(t *testing.T) {
	trusted, _ := httpserver.NewTrustedProxies(t.Context(), nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer trusted.Close()
	f := &front{trusted: trusted, forwarder: atHome}
	for addr, want := range map[string]homeAnswer{
		"192.168.77.20:5": homeYes, "10.0.0.4:5": homeYes, "[fd00::4]:5": homeYes, "[::ffff:192.168.77.20]:5": homeYes, "127.0.0.1:5": homeYes,
		"203.0.113.9:5": homeNo, "[2001:db8::1]:5": homeNo, "169.254.1.1:5": homeNo, "100.64.0.1:5": homeNo, "nonsense": homeNo,
	} {
		req, _ := http.NewRequest(http.MethodGet, "/api/me", nil)
		req.Header.Set("Authorization", "Bearer x")
		req.RemoteAddr = addr
		if got := f.fromHome(req); got != want {
			t.Errorf("%s: %v, want %v", addr, got, want)
		}
	}
}

// Where a request comes from, or nothing when somebody stands between.
func TestClient(t *testing.T) {
	proxies, refused := httpserver.NewTrustedProxies(t.Context(), []string{"10.9.9.9"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer proxies.Close()
	if len(refused) > 0 {
		t.Fatal(refused)
	}
	f := &front{trusted: proxies, forwarder: func(a netip.Addr) bool { return a == netip.MustParseAddr("172.17.0.1") }}
	for _, c := range []struct{ peer, forwarded, want string }{
		{"192.168.77.20", "", "192.168.77.20"},
		{"203.0.113.9", "", "203.0.113.9"},
		{"::ffff:192.168.77.20", "", "192.168.77.20"},
		{"10.9.9.9", "203.0.113.9", "203.0.113.9"},
		{"10.9.9.9", "198.51.100.1, 203.0.113.9", "203.0.113.9"}, // the first is what the client claims
		{"10.9.9.9", "", ""},
		{"10.9.9.9", "172.17.0.1", ""},
		{"192.168.77.20", "203.0.113.9", ""}, // a proxy nobody named, or a lie
		{"172.17.0.1", "", ""},
	} {
		r, _ := http.NewRequest(http.MethodGet, "/api/me", nil)
		r.RemoteAddr = net.JoinHostPort(c.peer, "5")
		if c.forwarded != "" {
			r.Header.Set("X-Forwarded-For", c.forwarded)
		}
		want := netip.Addr{}
		if c.want != "" {
			want = netip.MustParseAddr(c.want)
		}
		if got := f.client(r); got != want {
			t.Errorf("%s forwarding %q: %v, want %v", c.peer, c.forwarded, got, want)
		}
	}
}

// A refused caller that sends its body drop by drop is hung up on, in front of
// the calls, at a call, at a feed and at the page.
func TestSlowBodyIsNotWaitedFor(t *testing.T) {
	r := serving(t, atHome, feed)
	for _, head := range []string{
		"POST /api/poke HTTP/1.1\r\nHost: x\r\n",                             // the plain port's gate
		"POST /api/poke HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer no\r\n", // the call
		"GET /nyaa/api HTTP/1.1\r\nHost: x\r\n",                              // the feed
	} {
		t.Run(strings.Fields(head)[1], func(t *testing.T) {
			t.Parallel()
			c, err := net.Dial("tcp", r.s.Plain.String())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			began := time.Now()
			_ = c.SetDeadline(began.Add(8 * time.Second))
			_, _ = io.WriteString(c, head+"Content-Type: application/json\r\nContent-Length: 1000\r\n\r\n{")
			got, _ := io.ReadAll(c)
			if took := time.Since(began); took > 3*time.Second || !strings.HasPrefix(string(got), "HTTP/1.1 ") {
				t.Errorf("%q: %v, %.80q", head, took, got)
			}
		})
	}
}

func TestStopEndsHeldCalls(t *testing.T) {
	r := serving(t, atHome, nil)
	got := make(chan string, 1)
	go func() {
		_, code, _, _ := r.ask(t, "GET", "https://"+r.s.HTTPS.String()+"/api/wait", small)
		got <- code
	}()
	time.Sleep(300 * time.Millisecond)
	began := time.Now()
	if err := r.stop(); err != nil {
		t.Error(err)
	}
	if code := <-got; code != "stopping" || time.Since(began) > 3*time.Second {
		t.Errorf("%s after %v", code, time.Since(began))
	}
}

func TestOps(t *testing.T) {
	broken := make(chan struct{})
	var hangs atomic.Bool
	r := serving(t, atHome, func(c *Config) {
		c.Health = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if hangs.Load() {
				http.Error(w, "a job does not end", http.StatusServiceUnavailable)
			}
		})
		c.Ready = func() error {
			select {
			case <-broken:
				return io.EOF
			default:
				return nil
			}
		}
	})
	ops := "http://" + r.s.Ops.String()
	get := func(path string) int {
		res, err := r.client.Get(ops + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if get("/healthz") != 200 || get("/readyz") != 200 || get("/metrics") != 200 {
		t.Error("health, ready or metrics")
	}
	close(broken)
	if get("/healthz") != 200 || get("/readyz") != 503 {
		t.Error("ready must follow the app, healthy not")
	}
	hangs.Store(true)
	res, err := r.client.Get(ops + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, _ := io.ReadAll(res.Body); res.StatusCode != http.StatusServiceUnavailable || string(b) != "a job does not end\n" {
		t.Error("only a new start helps:", res.StatusCode, string(b))
	}
}
