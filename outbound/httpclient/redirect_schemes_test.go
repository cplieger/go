package httpclient_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient"
)

// TestWithSchemes pins the scheme rule on hand-built hops: a listed scheme is
// followed whatever its case, any other is refused with RedirectScheme, the
// hop cap still refuses first and the downgrade rule still applies.
func TestWithSchemes(t *testing.T) {
	t.Parallel()
	httpsOnly := httpclient.RedirectPolicy(httpclient.WithSameHost(true), httpclient.WithSchemes("HTTPS"))
	both := httpclient.RedirectPolicy(httpclient.WithSameHost(true), httpclient.WithSchemes("https", "http"))
	tests := []struct {
		name   string
		policy httpclient.CheckRedirect
		target string
		via    []*http.Request
		reason httpclient.RedirectReason // zero: followed
		origin string
	}{
		{name: "listed scheme folds case", policy: httpsOnly, target: "HTTPS://arr.example/b", via: viaWithOrigin(t, "https://arr.example/a")},
		{name: "unlisted scheme", policy: httpsOnly, target: "http://arr.example/b", via: viaWithOrigin(t, "http://arr.example/a"), reason: httpclient.RedirectScheme, origin: "http://arr.example"},
		{name: "unlisted non-http scheme", policy: httpsOnly, target: "ftp://arr.example/b", via: viaWithOrigin(t, "https://arr.example/a"), reason: httpclient.RedirectScheme, origin: "ftp://arr.example"},
		{name: "scheme refused before target", policy: httpsOnly, target: "http://evil.example/b", via: viaWithOrigin(t, "https://arr.example/a"), reason: httpclient.RedirectScheme, origin: "http://evil.example"},
		{name: "hop cap refuses before scheme", policy: httpsOnly, target: "http://arr.example/b", via: append(viaWithOrigin(t, "https://arr.example/a"), redirectVia(5)...), reason: httpclient.RedirectTooMany, origin: "http://arr.example"},
		{name: "listed schemes keep the downgrade rule", policy: both, target: "http://arr.example/b", via: viaWithOrigin(t, "https://arr.example/a"), reason: httpclient.RedirectDowngrade, origin: "http://arr.example"},
		{name: "listed upgrade followed", policy: both, target: "https://arr.example/b", via: viaWithOrigin(t, "http://arr.example/a")},
		{name: "no scheme listed refuses every hop", policy: httpclient.RedirectPolicy(httpclient.WithSameHost(true), httpclient.WithSchemes("")), target: "https://arr.example/b", via: viaWithOrigin(t, "https://arr.example/a"), reason: httpclient.RedirectScheme, origin: "https://arr.example"},
		{name: "last call wins", policy: httpclient.RedirectPolicy(httpclient.WithSameHost(true), httpclient.WithSchemes("http"), httpclient.WithSchemes("https")), target: "https://arr.example/b", via: viaWithOrigin(t, "https://arr.example/a")},
		{name: "without the option any scheme reaches the target rule", policy: httpclient.RedirectPolicy(httpclient.WithSameHost(true)), target: "ftp://arr.example/b", via: viaWithOrigin(t, "https://arr.example/a")},
		{name: "nil target URL fails closed", policy: httpsOnly, via: viaWithOrigin(t, "https://arr.example/a"), reason: httpclient.RedirectScheme},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req := &http.Request{}
			if tt.target != "" {
				req = reqTo(t, tt.target)
			}
			err := tt.policy(req, tt.via)
			if tt.reason == 0 {
				if err != nil {
					t.Errorf("policy = %v, want the hop followed", err)
				}
				return
			}
			refusal(t, err, tt.reason, tt.origin)
		})
	}
}

// TestWithSchemesEndToEnd follows an https-only policy through net/http: the
// refused http hop never reaches its target and the error renders no URL.
func TestWithSchemesEndToEnd(t *testing.T) {
	var plainHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { plainHits.Add(1) }))
	t.Cleanup(plain.Close)
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/b?token=secret", http.StatusFound)
	}))
	t.Cleanup(tlsSrv.Close)

	client := tlsSrv.Client()
	client.Timeout = 5 * time.Second
	client.CheckRedirect = httpclient.RedirectPolicy(httpclient.WithAllowedHosts("127.0.0.1"), httpclient.WithSchemes("https"))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, tlsSrv.URL+"/a", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := client.Do(req)
	if err == nil {
		httpclient.Drain(resp.Body)
		resp.Body.Close()
		t.Fatal("Do followed an http hop, want it refused")
	}
	refusalFromPeer(t, err, httpclient.RedirectScheme, plain.URL)
	if got := plainHits.Load(); got != 0 {
		t.Errorf("the refused target was reached %d times, want 0", got)
	}
	if msg := httpclient.LogSafeError(err).Error(); strings.Contains(msg, "token") || strings.Contains(msg, "127.0.0.1") {
		t.Errorf("LogSafeError(err) = %q, want no URL", msg)
	}
}
