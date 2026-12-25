package serve

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/api"
	"github.com/cplieger/go/httpserver/v3"
)

// What a reader of the front door found on 24 December 2026.

const short = 400 * time.Millisecond

// Whoever never reads does not hold a request, and with it the end of the
// app; whoever makes an answer may take their time.
func TestNobodyHoldsAnAnswer(t *testing.T) {
	ended := make(chan string, 4)
	r := servingCalls(t, atHome, func(c *Config) {
		c.still = short
		c.Page = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/big":
				for range 800 {
					if _, err := w.Write(make([]byte, 100_000)); err != nil {
						break
					}
				}
				ended <- r.Proto
			case "/slow":
				_, _ = io.WriteString(w, "one ")
				_ = http.NewResponseController(w).Flush()
				_, _ = io.WriteString(w, "two ") // stays in the buffer meanwhile
				time.Sleep(3 * short)
				_, _ = io.WriteString(w, "three")
			}
		})
	}, nil, api.Call{Name: "x.slow", Method: "GET", Path: "/api/slow", Needs: api.SignedIn, About: "x", Handle: api.Do(func(context.Context, none) (me, error) {
		time.Sleep(3 * short)
		return me{"done"}, nil
	})})
	tr, _ := r.client.Transport.(*http.Transport)
	tr.ForceAttemptHTTP2 = true
	enc := "https://" + r.s.HTTPS.String()
	res, err := r.client.Get(enc + "/big") // and never read
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	one := tr.Clone()
	one.ForceAttemptHTTP2 = false
	one.TLSNextProto = nil
	one.TLSClientConfig.NextProtos = []string{"http/1.1"}
	defer one.CloseIdleConnections()
	res1, err := (&http.Client{Transport: one}).Get(enc + "/big")
	if err != nil {
		t.Fatal(err)
	}
	defer res1.Body.Close()
	began := time.Now()
	seen := map[string]bool{}
	for range 2 {
		select {
		case proto := <-ended:
			seen[proto] = true
		case <-time.After(10 * time.Second):
			t.Fatal("still held; ended so far:", seen)
		}
	}
	t.Log("both ended after", time.Since(began))
	if !seen["HTTP/2.0"] || !seen["HTTP/1.1"] {
		t.Error("not both protocols were tried:", seen)
	}
	for path, want := range map[string]string{"/slow": "one two three", "/api/slow": `{"name":"done"}`} {
		if _, _, body, _ := r.ask(t, "GET", enc+path, small); body != want {
			t.Errorf("%s: %q", path, body)
		}
	}
	stopping := time.Now()
	if err := r.stop(); err != nil || time.Since(stopping) > 3*time.Second {
		t.Error("the end of the app was held up:", err, time.Since(stopping))
	}
}

// A page of somebody else's that reaches this address under its own name gets
// nothing with a key it stole.
func TestKeysOnlyUnderNamesNobodyElseOwns(t *testing.T) {
	r := serving(t, atHome, func(c *Config) {
		c.PublicURLs, c.Aliases = []string{"https://app.example.org"}, []string{"https://other.example.org:8443"}
	})
	plain := "http://" + r.s.Plain.String()
	for host, status := range map[string]int{
		"evil.example:8080": 403, "evil.example": 403, "app.example.org.evil.example": 403,
		"subflux:8080": 200, "localhost:8080": 200, "192.168.77.20:8080": 200, "[fd00::4]:8080": 200, "app.example.org": 200, "APP.example.org.:80": 200, "other.example.org:8080": 200, "trial.internal": 200,
	} {
		if got, code, _, _ := r.ask(t, "GET", plain+"/api/me", small, "Host: "+host); got != status || status == 403 && code != "host_not_allowed" {
			t.Errorf("%s: %d %s, want %d", host, got, code, status)
		}
	}
}

// With NoHomeKeys a feed comes only encrypted too.
func TestNoHomeKeysClosesFeeds(t *testing.T) {
	r := serving(t, atHome, func(c *Config) { feed(c); c.NoHomeKeys = true })
	const ask = "/nyaa/api?apikey=feedsecret"
	if _, _, body, _ := r.ask(t, "GET", "http://"+r.s.Plain.String()+ask); !strings.Contains(body, "encryption_needed") {
		t.Error("plain:", body)
	}
	if _, _, body, _ := r.ask(t, "GET", "https://"+r.s.HTTPS.String()+ask); !strings.Contains(body, "<rss") {
		t.Error("encrypted:", body)
	}
}

type invited struct {
	Code string `path:"code"`
}

// A feed may ask to be served to whom only the gateway is seen of. Keys never
// are, nor is whoever a proxy passed on, and NoHomeKeys closes it as ever.
func TestUnseenCallers(t *testing.T) {
	const ask = "/nyaa/api?apikey=feedsecret"
	unseen := func(c *Config) { feed(c); c.Foreign[0].Unseen = true }
	r := serving(t, cannotSee, unseen)
	plain := "http://" + r.s.Plain.String()
	if _, _, body, _ := r.ask(t, "GET", plain+ask); !strings.Contains(body, "<rss") {
		t.Error("the feed:", body)
	}
	for what, heads := range map[string][]string{"home_unproven": {"X-Forwarded-For: 203.0.113.9"}, "key_not_here": {small}} {
		if _, _, body, _ := r.ask(t, "GET", plain+ask, heads...); !strings.Contains(body, what) {
			t.Error(heads, body)
		}
	}
	if _, code, _, _ := r.ask(t, "GET", plain+"/api/me", small); code != "home_unproven" {
		t.Error("a key:", code)
	}
	r = serving(t, cannotSee, func(c *Config) { unseen(c); c.NoHomeKeys = true })
	if _, _, body, _ := r.ask(t, "GET", "http://"+r.s.Plain.String()+ask); !strings.Contains(body, "encryption_needed") {
		t.Error("closed:", body)
	}
}

func TestLogHoldsNoPart(t *testing.T) {
	join := api.Do(func(context.Context, invited) (api.None, error) { return api.None{}, nil })
	r := servingCalls(t, atHome, feed, nil, api.Call{Name: "x.join", Method: "GET", Path: "/api/invites/{code}", Needs: api.Public, About: "x", Handle: join})
	enc := "https://" + r.s.HTTPS.String()
	for _, path := range []string{"/api/invites/hunter2", "/api/typo/hunter2", "/NYAA/api/hunter2", "/prefix/nyaa/hunter2", "//nyaa/hunter2", "/nyaa/hunter2"} {
		r.ask(t, "GET", enc+path)
	}
	if !r.log.holds("path=/api/invites/{code}") || strings.Contains(r.log.String(), "hunter2") {
		t.Error(r.log)
	}
}

// A second Docker network counts once it is named, but never its gateway.
func TestNamedNetwork(t *testing.T) {
	trusted, _ := httpserver.NewTrustedProxies(t.Context(), nil, slog.New(slog.DiscardHandler))
	defer trusted.Close()
	homes, err := networks([]string{"172.20.0.0/16", "100.64.0.0/10", "2001:db8:7::/48"})
	if err != nil {
		t.Fatal(err)
	}
	f := &front{trusted: trusted, forwarder: cannotSee, homes: homes}
	for addr, want := range map[string]homeAnswer{"172.20.0.7": homeYes, "172.20.0.1": homeUnknown, "172.21.0.7": homeUnknown, "100.90.1.2": homeYes, "[2001:db8:7::9]": homeYes, "100.128.0.1": homeNo, "[2001:db8:8::9]": homeNo} {
		r, _ := http.NewRequest(http.MethodGet, "/api/me", http.NoBody)
		r.Header.Set("Authorization", "Bearer x")
		r.RemoteAddr = addr + ":5"
		if got := f.fromHome(r); got != want {
			t.Errorf("%s: %v, want %v", addr, got, want)
		}
		if got := f.client(r); want != homeNo && got.IsValid() != (want == homeYes) {
			t.Errorf("%s: its address is %v", addr, got)
		}
	}
	for _, bad := range []string{"172.20.0.7/16", "0.0.0.0/0", "::/0", "2000::/3", "172.20.0.0", "x"} {
		if _, err := networks([]string{bad}); err == nil {
			t.Error("accepted:", bad)
		}
	}
	// Whoever passed it on without saying for whom is nobody's address.
	f.forwarder = atHome
	for _, head := range []string{"Via", "X-Forwarded-Proto", "X-Forwarded-Host", "X-Real-Ip"} {
		r, _ := http.NewRequest(http.MethodGet, "/", http.NoBody)
		r.RemoteAddr = "192.168.77.20:5"
		r.Header.Set(head, "x")
		if got := f.client(r); got != (netip.Addr{}) {
			t.Errorf("%s: %v", head, got)
		}
	}
}

func TestPageCannotDropItsRules(t *testing.T) {
	loose := func(c *Config) {
		c.Page = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Security-Policy", "default-src *")
			w.Header().Del("X-Frame-Options")
			w.Header().Set("Location", "https://evil.example")
			http.SetCookie(w, &http.Cookie{Name: "a", Value: "b"})
			if r.URL.Path == "/broken" {
				panic("a fault of the page")
			}
			_, _ = io.WriteString(w, "x")
		})
	}
	r := serving(t, atHome, loose)
	for path, status := range map[string]int{"/": 200, "/broken": 500} {
		got, _, _, head := r.ask(t, "GET", "https://"+r.s.HTTPS.String()+path)
		if got != status || head.Get("Content-Security-Policy") != strict || head.Get("X-Frame-Options") != "DENY" {
			t.Error(path, got, head)
		}
		if path == "/broken" && head.Get("Location")+head.Get("Set-Cookie") != "" {
			t.Error("of the page that broke:", head)
		}
	}
	r = serving(t, atHome, func(c *Config) { loose(c); c.PageRules = "default-src 'self'" })
	if _, _, _, head := r.ask(t, "GET", "https://"+r.s.HTTPS.String()+"/"); head.Get("Content-Security-Policy") != "default-src 'self'" {
		t.Error("the app's own rules:", head)
	}
}

func TestOptionsStar(t *testing.T) {
	r := serving(t, atHome, nil)
	c, err := net.Dial("tcp", r.s.Plain.String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(c, "OPTIONS * HTTP/1.1\r\nHost: evil.example\r\n\r\n")
	if line, _ := bufio.NewReader(c).ReadString('\n'); !strings.HasPrefix(line, "HTTP/1.1 4") {
		t.Errorf("%q", line)
	}
}

func TestRunOnceOrClose(t *testing.T) {
	r := serving(t, atHome, nil)
	r.ask(t, "GET", "https://"+r.s.HTTPS.String()+"/")
	if err := r.s.Run(); err == nil {
		t.Error("it runs twice")
	}
	if status, _, _, _ := r.ask(t, "GET", "https://"+r.s.HTTPS.String()+"/"); status != 200 {
		t.Error("the second Run ended the first:", status)
	}
	h, err := api.New(api.Config{Title: "t", Version: "1.0"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := open(t.Context(), h, Config{Name: "t", Data: t.TempDir(), HTTPS: "127.0.0.1:0", Plain: "127.0.0.1:0", Ops: "127.0.0.1:0", Log: slog.New(slog.DiscardHandler)}, atHome)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	for _, a := range []net.Addr{s.HTTPS, s.Plain, s.Ops} {
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) { // the third closes in the background
			c, err := net.DialTimeout("tcp", a.String(), time.Second)
			if err != nil {
				break
			}
			c.Close()
			if time.Now().After(end) {
				t.Fatal("still open:", a)
			}
		}
	}
	if s.Run() == nil || s.Close() != nil {
		t.Error("closed, it runs, or closes a second time")
	}
}

func TestNumbersFromAnotherContainer(t *testing.T) {
	r := serving(t, atHome, func(c *Config) { c.OpsHosts = []string{"trial"} })
	for host, status := range map[string]int{"trial:9090": 200, "evil.example:9090": 403} {
		req, _ := http.NewRequest(http.MethodGet, "http://"+r.s.Ops.String()+"/metrics", http.NoBody)
		req.Host = host
		res, err := r.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != status {
			t.Error(host, res.StatusCode)
		}
	}
}

// The app answers to the name its certificate always has, so a program or a
// proxy need not switch the check off; and a refusal says where this app
// repairs it.
func TestOwnNameAndHelp(t *testing.T) {
	r := serving(t, atHome, func(c *Config) {
		feed(c)
		c.PublicURLs = []string{"https://app.example.org"}
		c.Help = map[string]string{"host_not_allowed": "Set TRIAL_URL.", "encryption_needed": "Ask at TRIAL_URL."}
	})
	to := r.s.HTTPS.String()
	transport := r.client.Transport.(*http.Transport)
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", to)
	}
	if status, _, body, _ := r.ask(t, "GET", "https://trial.internal/api/me", small); status != 200 {
		t.Error("under its own name, with its certificate checked:", status, body)
	}
	transport.TLSClientConfig.ServerName = "trial.internal"
	if status, _, body, _ := r.ask(t, "GET", "https://10.0.0.7/api/me", small, "Host: app.example.org"); status != 200 {
		t.Error("as a proxy asks that checks it:", status, body)
	}
	if status, _, body, _ := r.ask(t, "GET", "https://10.0.0.7/api/me", small, "Host: evil.example"); status != 403 || !strings.Contains(body, "Add the name to its settings. Set TRIAL_URL.") {
		t.Error("another name:", status, body)
	}
	if e := (&front{cfg: Config{Help: map[string]string{"encryption_needed": "Ask at TRIAL_URL."}}}).helped(api.EncryptionNeeded); !strings.HasSuffix(e.About, "Ask at TRIAL_URL.") || strings.Contains(api.EncryptionNeeded.About, "TRIAL_URL") {
		t.Error("for a feed:", e.About)
	}
	h, err := api.New(api.Config{Title: "t", Version: "1.0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := check(h, &Config{Name: "t", Data: t.TempDir(), Help: map[string]string{"nobody_says_this": "x"}}); err == nil || !strings.Contains(err.Error(), "host_not_allowed") {
		t.Error("a word nobody ever says:", err)
	}
}
