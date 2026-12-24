package serve

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/api"
)

// feed is a feed as Sonarr reads it: XML, refusals with status 200.
func feed(c *Config) {
	c.Foreign = []Foreign{{
		Path: "/nyaa",
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/broken"):
				panic("a fault of the feed")
			case r.URL.Query().Get("apikey") != "feedsecret":
				_, _ = io.WriteString(w, "<error code=100/>")
			default:
				_, _ = fmt.Fprintf(w, "<rss cookies=%d/>", len(r.Cookies()))
			}
		}),
		Refuse: func(w http.ResponseWriter, _ *http.Request, code api.Code) {
			_, _ = fmt.Fprintf(w, "<error code=%q/>", code.Name)
		},
	}}
}

func TestForeign(t *testing.T) {
	r := serving(t, atHome, feed)
	enc, plain := "https://"+r.s.HTTPS.String(), "http://"+r.s.Plain.String()
	const ask = "/nyaa/api?apikey=feedsecret"
	for _, c := range []struct {
		what, method, url string
		heads             []string
		says              string
	}{
		{"by the container's name, plain", "GET", plain + ask, []string{"Host: seadex-scout:9118"}, "<rss cookies=0/>"},
		{"encrypted", "GET", enc + ask, nil, "<rss cookies=0/>"},
		{"somebody signed in tries it", "GET", enc + ask, []string{ann}, "<rss cookies=0/>"},
		{"without the secret", "GET", plain + "/nyaa/api", nil, "<error code=100/>"},
		{"with a key of the app", "GET", plain + ask, []string{small}, `"key_not_here"`},
		{"with a key of the app, encrypted", "GET", enc + ask, []string{small}, `"key_not_here"`},
		{"a write", "POST", plain + ask, nil, `"wrong_method"`},
		{"through a proxy nobody named", "GET", plain + ask, []string{"X-Forwarded-For: 203.0.113.9"}, `"home_unproven"`},
		{"a crooked address", "GET", plain + "/nyaa/%2e%2e/api/me", nil, `"non_canonical_path"`},
		{"a fault", "GET", plain + "/nyaa/broken", nil, `"internal_error"`},
	} {
		status, _, body, head := r.ask(t, c.method, c.url, c.heads...)
		if status != 200 || !strings.Contains(body, c.says) || head.Get("Referrer-Policy") != "no-referrer" || head.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: %d %s %v, want %s", c.what, status, body, head, c.says)
		}
	}
	r.ask(t, "GET", plain+"//nyaa/api/feedsecret") // mistyped, and refused before it is anybody's
	// Its neighbours are not foreign.
	if status, _, _, _ := r.ask(t, "GET", plain+"/nyaaaa"); status != 308 {
		t.Error("/nyaaaa:", status)
	}
	if !r.log.holds("refused=key_not_here") || !r.log.holds("path=/nyaa ") || strings.Contains(r.log.String(), "feedsecret") || strings.Contains(r.log.String(), "/nyaa/") {
		t.Error(r.log.String())
	}
}

// Where nobody can tell who asks, a feed is for the encrypted port only.
func TestForeignUnproven(t *testing.T) {
	r := serving(t, cannotSee, feed)
	if _, _, body, _ := r.ask(t, "GET", "http://"+r.s.Plain.String()+"/nyaa/api?apikey=feedsecret"); !strings.Contains(body, `"home_unproven"`) {
		t.Error(body)
	}
}

func TestForeignMistakes(t *testing.T) {
	var c Config
	feed(&c)
	good := c.Foreign[0]
	with := func(path string) Foreign { x := good; x.Path = path; return x }
	for _, all := range [][]Foreign{
		{with("/")},
		{with("nyaa")},
		{with("/api")},
		{with("/api/nyaa")},
		{with("/nyaa/")},
		{with("/a/../b")},
		{with("/%6eyaa")},
		{with("/.well-known")},
		{with(api.Catalog)},
		{good, good},
		{good, with("/nyaa/more")},
		{{Path: "/nyaa", Handler: good.Handler}},
		{{Path: "/nyaa", Refuse: good.Refuse}},
	} {
		if checkAddresses(all, nil) == nil {
			t.Errorf("accepted: %q", all[len(all)-1].Path)
		}
	}
	if err := checkAddresses([]Foreign{good, with("/ab"), with("/apis")}, []Retired{{Path: "/v1", Status: 410, Type: "text/plain"}}); err != nil {
		t.Error(err)
	}
}

// Every page and every refusal carries the page rules, an answer of a call
// stricter ones.
func TestPageRules(t *testing.T) {
	r := serving(t, atHome, func(c *Config) {
		page := c.Page
		c.Page = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/broken" {
				panic("a fault of the page")
			}
			page.ServeHTTP(w, r)
		})
	})
	enc, plain := "https://"+r.s.HTTPS.String(), "http://"+r.s.Plain.String()
	for _, c := range []struct {
		url    string
		heads  []string
		status int
	}{
		{enc + "/titles", nil, 200},
		{enc + "/broken", nil, 500},
		{plain + "/titles", nil, 308},
		{enc + "/titles", []string{"Host: evil.example"}, 403},
		{plain + "/titles", []string{small}, 403},
		{enc + "/a//b", nil, 400},
	} {
		status, _, _, head := r.ask(t, "GET", c.url, c.heads...)
		rules := head.Get("Content-Security-Policy")
		if status != c.status || head.Get("X-Frame-Options") != "DENY" || head.Get("Referrer-Policy") != "same-origin" || head.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s %v: %d %v", c.url, c.heads, status, head)
		}
		for _, want := range []string{"default-src 'none'", "script-src 'self'", "form-action 'self'", "frame-ancestors 'none'", "base-uri 'none'"} {
			if !strings.Contains(rules, want) {
				t.Errorf("%s %v: %q lacks %s", c.url, c.heads, rules, want)
			}
		}
	}
	for _, base := range []string{enc, plain} {
		if _, _, _, head := r.ask(t, "GET", base+"/api/me", small); head.Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
			t.Error(head)
		}
	}
}

func TestCount(t *testing.T) {
	var mu sync.Mutex
	var got []string
	r := serving(t, atHome, func(c *Config) {
		feed(c)
		c.Count = func(method, route string, status int, _ time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, fmt.Sprint(method, " ", route, " ", status))
		}
	})
	enc, plain := "https://"+r.s.HTTPS.String(), "http://"+r.s.Plain.String()
	r.ask(t, "GET", enc+"/api/me", small)
	r.ask(t, "GET", plain+"/api/me", small)
	r.ask(t, "GET", enc+"/api/typed/by/anybody")
	r.ask(t, "GET", plain+"/nyaa/api?apikey=x")
	want := []string{"GET /api/me 200", "GET /api/me 200", "GET unmatched 404", "GET /nyaa 200"}
	for range 100 {
		mu.Lock()
		same := slices.Equal(got, want)
		mu.Unlock()
		if same {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("%q, want %q", got, want)
}

// An old client hears what to install, whatever it sends and wherever, and
// its key stays out of the log.
func TestRetired(t *testing.T) {
	r := serving(t, cannotSee, func(c *Config) {
		c.Retired = []Retired{{Path: "/v1", Status: 410, Type: "application/json", Body: `{"error":"install version 2"}`}}
	})
	for _, base := range []string{"https://" + r.s.HTTPS.String(), "http://" + r.s.Plain.String()} {
		for _, method := range []string{"GET", "POST", "DELETE"} {
			req, _ := http.NewRequest(method, base+"/v1/posts/secret", strings.NewReader("a body"))
			req.Host = "old-name:9000"
			req.Header.Set("Authorization", "Bearer secret")
			res, err := r.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode != http.StatusGone || string(b) != `{"error":"install version 2"}` || res.Header.Get("Content-Type") != "application/json" {
				t.Error(method, base, res.StatusCode, string(b))
			}
		}
	}
	if !r.log.holds("path=/v1 ") || strings.Contains(r.log.String(), "secret") {
		t.Error(r.log)
	}
	for _, x := range []Retired{{Path: "/v1", Status: 200, Type: "text/plain"}, {Path: "/api/v1", Status: 410, Type: "text/plain"}, {Path: "/v1", Status: 410}} {
		if checkAddresses(nil, []Retired{x}) == nil {
			t.Errorf("accepted: %+v", x)
		}
	}
}
