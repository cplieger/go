package httpclient_test

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/outbound/httpclient"
)

// TestRedirectPolicyDropsReferer drives each shipped following policy through
// net/http, which sets Referer on a hop before CheckRedirect runs: the hop
// must arrive without it, same origin, other origin and a caller-set Referer
// included.
func TestRedirectPolicyDropsReferer(t *testing.T) {
	var hopReferer atomic.Pointer[string]
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ref := r.Header.Get("Referer")
		hopReferer.Store(&ref)
	}))
	t.Cleanup(target.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/end?token=secret", http.StatusFound)
		case "/other":
			http.Redirect(w, r, target.URL+"/end", http.StatusFound)
		default:
			ref := r.Header.Get("Referer")
			hopReferer.Store(&ref)
		}
	}))
	t.Cleanup(origin.Close)

	tests := []struct {
		name, path, callerReferer string
		policy                    httpclient.CheckRedirect
	}{
		{"same origin", "/same?token=secret", "", httpclient.RedirectPolicy(httpclient.WithSameOrigin(true))},
		{"same host default policy", "/same?token=secret", "", httpclient.DefaultRedirectPolicy},
		{"other origin", "/other?token=secret", "", httpclient.RedirectPolicy(httpclient.WithAllowedHosts("127.0.0.1"))},
		{"caller referer", "/same", "https://caller.example/private", httpclient.RedirectPolicy(httpclient.WithSameHost(true))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hopReferer.Store(nil)
			client := &http.Client{CheckRedirect: tt.policy}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin.URL+tt.path, http.NoBody)
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			if tt.callerReferer != "" {
				req.Header.Set("Referer", tt.callerReferer)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("Do: %v, want the hop followed", err)
			}
			httpclient.Drain(resp.Body)
			resp.Body.Close()
			got := hopReferer.Load()
			if got == nil {
				t.Fatal("the redirect target was never reached")
			}
			if *got != "" {
				t.Errorf("hop Referer = %q, want none", *got)
			}
		})
	}
}

// TestDefaultRedirectPolicyEmptyViaDropsReferer covers the empty-via allow,
// which does not reach the compiled policy.
func TestDefaultRedirectPolicyEmptyViaDropsReferer(t *testing.T) {
	t.Parallel()
	req := redirectReq("example.com")
	req.Header = http.Header{"Referer": {"https://example.com/a?token=secret"}}
	if err := httpclient.DefaultRedirectPolicy(req, nil); err != nil {
		t.Fatalf("DefaultRedirectPolicy(empty via) = %v, want nil", err)
	}
	if got := req.Header.Get("Referer"); got != "" {
		t.Errorf("Referer = %q, want deleted", got)
	}
}
