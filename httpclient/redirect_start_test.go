package httpclient_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

// A hook may rewrite the hop, but a hop the start allows stays at the start:
// the hook can neither move the start nor send another place's Host there.
func TestWithNextKeepsTheStart(t *testing.T) {
	t.Parallel()
	other := &url.URL{Scheme: "https", Host: "other.example", Path: "/c"}
	tests := []struct {
		name    string
		hook    func(req, first *http.Request)
		refused bool
	}{
		{"moves the start and the hop with it", func(req, first *http.Request) { first.URL, req.URL = other, other }, true},
		{"changes the path of the start", func(_, first *http.Request) { first.URL.Path = "/c" }, true},
		{"moves the start inside its URL", func(_, first *http.Request) { first.URL.Host = "other.example" }, true},
		{"moves the start to another port", func(_, first *http.Request) { first.URL.Host = "arr.example:8443" }, true},
		{"clears the start's URL", func(_, first *http.Request) { first.URL = nil }, true},
		{"changes the start's Host", func(_, first *http.Request) { first.Host = "other.example" }, true},
		{"sends another Host", func(req, _ *http.Request) { req.Host = "other.example" }, true},
		{"names another place in Opaque", func(req, _ *http.Request) { req.URL.Opaque = "//other.example/c" }, true},
		{"sends another port in Host", func(req, _ *http.Request) { req.Host = "arr.example:8443" }, true},
		{"sends a Host nobody can read", func(req, _ *http.Request) { req.Host = "arr.example:port" }, true},

		{"writes the same Host another way", func(req, _ *http.Request) { req.Host = "ARR.example:443" }, false},
		{"changes the path of the hop", func(req, _ *http.Request) { req.URL.Path = "/c" }, false},
	}
	for _, tt := range tests {
		for name, permission := range map[string]httpclient.RedirectOption{"same origin": httpclient.WithSameOrigin(true), "same host": httpclient.WithSameHost(true)} {
			if name == "same host" && tt.name == "sends another port in Host" {
				continue // WithSameHost allows every port of the host
			}
			t.Run(tt.name+" under "+name, func(t *testing.T) {
				t.Parallel()
				policy := httpclient.RedirectPolicy(permission, httpclient.WithNext(func(req *http.Request, via []*http.Request) error {
					tt.hook(req, via[0])
					return nil
				}))
				err := policy(reqTo(t, "https://arr.example/b"), viaWithOrigin(t, "https://arr.example/a"))
				if !tt.refused {
					if err != nil {
						t.Errorf("policy = %v, want the hop followed", err)
					}
					return
				}
				if r, ok := errors.AsType[*httpclient.RedirectRefusedError](err); !ok || r.Reason != httpclient.RedirectOtherOrigin {
					t.Errorf("policy = %v, want a RedirectOtherOrigin refusal", err)
				}
			})
		}
	}
}

// One address can serve several names, so a client that reaches a server by
// address and names it in Host is followed only while the hop keeps that name:
// net/http keeps it on a relative Location and drops it on an absolute one.
func TestAHopKeepsTheNameTheStartAskedFor(t *testing.T) {
	var got atomic.Pointer[string]
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/relative":
			http.Redirect(w, r, "/end", http.StatusFound)
		case "/absolute":
			http.Redirect(w, r, srv.URL+"/end", http.StatusFound)
		default:
			got.Store(&r.Host)
		}
	}))
	t.Cleanup(srv.Close)
	recase := httpclient.WithNext(func(req *http.Request, _ []*http.Request) error {
		req.Host = strings.ToUpper(req.Host)
		return nil
	})
	tests := []struct {
		name, path, host, want string // want "" is a refusal
		opts                   []httpclient.RedirectOption
	}{
		{"own name, relative", "/relative", "arr.example", "arr.example", nil},
		{"own name, relative, written another way by a hook", "/relative", "arr.example", "ARR.EXAMPLE", []httpclient.RedirectOption{recase}},
		{"own name, absolute", "/absolute", "arr.example", "", nil},
		{"no own name, absolute", "/absolute", "", srv.Listener.Addr().String(), nil},
	}
	for _, tt := range tests {
		for name, permission := range map[string]httpclient.RedirectOption{"same origin": httpclient.WithSameOrigin(true), "same host": httpclient.WithSameHost(true)} {
			t.Run(tt.name+" under "+name, func(t *testing.T) {
				got.Store(nil)
				client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: httpclient.RedirectPolicy(append(tt.opts, permission)...)}
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+tt.path, http.NoBody)
				if err != nil {
					t.Fatal(err)
				}
				req.Host = tt.host
				resp, err := client.Do(req)
				if err == nil {
					resp.Body.Close()
				}
				host := ""
				if h := got.Load(); h != nil {
					host = *h
				}
				if host != tt.want || (err == nil) != (tt.want != "") {
					t.Errorf("the hop arrived with Host %q, error %v; want %q", host, err, tt.want)
				}
			})
		}
	}
}

// The previous URL can hold a key, so a hook neither sees it in Referer nor
// sends it on, however it spells the header.
func TestWithNextNeverMeetsReferer(t *testing.T) {
	t.Parallel()
	const leak = "https://arr.example/a?token=secret"
	for spelling, answer := range map[string]error{"Referer": nil, "referer": nil, "REFERER": http.ErrUseLastResponse} {
		req := reqTo(t, "https://arr.example/b")
		req.Header = http.Header{spelling: {leak}, "X-Kept": {"1"}}
		policy := httpclient.RedirectPolicy(httpclient.WithSameOrigin(true), httpclient.WithNext(func(req *http.Request, _ []*http.Request) error {
			if len(req.Header) != 1 {
				t.Errorf("the hook sees %v, want X-Kept alone", req.Header)
			}
			req.Header[spelling] = []string{leak}
			return answer
		}))
		if err := policy(req, viaWithOrigin(t, "https://arr.example/a")); !errors.Is(err, answer) {
			t.Fatalf("policy = %v, want the hook's answer %v", err, answer)
		}
		if len(req.Header) != 1 || req.Header.Get("X-Kept") != "1" {
			t.Errorf("after the hook answered %v the hop holds %v, want X-Kept alone", answer, req.Header)
		}
	}
}

// A start that is hard to read does not hand its own host to the allowlist,
// which would follow it to every port.
func TestSameOriginHoldsForAnOddStart(t *testing.T) {
	t.Parallel()
	policy := httpclient.RedirectPolicy(httpclient.WithSameOrigin(true), httpclient.WithAllowedHosts("arr.example"))
	for name, change := range map[string]func(*http.Request){
		"an unreadable Host": func(first *http.Request) { first.Host = ":" },
		"a path in Opaque":   func(first *http.Request) { first.URL.Opaque = "/a%2Fb" },
	} {
		via := viaWithOrigin(t, "https://arr.example/a")
		change(via[0])
		if err := policy(reqTo(t, "https://arr.example:8443/b"), via); err == nil {
			t.Errorf("after a start with %s, a hop to another port is followed, want it refused", name)
		}
	}
}
