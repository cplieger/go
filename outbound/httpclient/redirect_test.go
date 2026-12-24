package httpclient_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient"
)

func TestNew_wires_timeout_and_redirect_policy(t *testing.T) {
	c := httpclient.New(42 * time.Second)
	if c.Timeout != 42*time.Second {
		t.Errorf("Timeout = %v, want 42s", c.Timeout)
	}
	if c.CheckRedirect == nil {
		t.Fatal("CheckRedirect is nil")
	}
	// DefaultRedirectPolicy denies cross-host redirects.
	origURL, _ := url.Parse("https://example.com/start")
	redirURL, _ := url.Parse("https://evil.com/x")
	via := []*http.Request{{URL: origURL}}
	if err := c.CheckRedirect(&http.Request{URL: redirURL}, via); err == nil {
		t.Error("CheckRedirect(evil.com) = nil, want error")
	}
	// Same-host redirect is allowed.
	sameURL, _ := url.Parse("https://example.com/other")
	if err := c.CheckRedirect(&http.Request{URL: sameURL}, via); err != nil {
		t.Errorf("CheckRedirect(same host) = %v, want nil", err)
	}
}

// TestRefuseAllRedirects_surfaced_3xx_is_a_CheckStatus_error closes the
// loop the v4 strict window exists for: the response RefuseAllRedirects hands
// back carries a nil error, so the caller's status handling is the only thing
// standing between an unfollowed redirect and a "success". Since v4
// CheckStatus reports it as *StatusError; under the old 200-399 window
// it returned nil and the redirect stub passed as a completed request.
func TestRefuseAllRedirects_surfaced_3xx_is_a_CheckStatus_error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/hop", http.StatusFound)
	}))
	defer srv.Close()

	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: httpclient.RefuseAllRedirects}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()

	statusErr := httpclient.CheckStatus(resp)
	var se *httpclient.StatusError
	if !errors.As(statusErr, &se) || se.Code != http.StatusFound {
		t.Fatalf("CheckStatus(surfaced 302) = %v, want *StatusError{302}", statusErr)
	}
	if httpclient.IsTransient(statusErr) {
		t.Error("IsTransient(surfaced 302) = true, want false")
	}
}

// preserveMethodChain starts an httptest server that redirects /start to /hop
// with the given status and records the method /hop was reached with. The
// returned pointer is nil-safe to read after the request completes.
func preserveMethodChain(t *testing.T, status int) (srv *httptest.Server, hopMethod *atomic.Pointer[string]) {
	t.Helper()
	hopMethod = &atomic.Pointer[string]{}
	mux := http.NewServeMux()
	mux.HandleFunc("/hop", func(w http.ResponseWriter, r *http.Request) {
		m := r.Method
		hopMethod.Store(&m)
		_, _ = w.Write([]byte("hop reached"))
	})
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/hop", status)
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, hopMethod
}

// TestWithPreserveMethod_end_to_end drives the option through the real net/http
// redirect machinery, which is what actually rewrites the method: a POST is
// downgraded to GET across 301/302/303 (RFC 9110 §15.4 / Go issue 18570) and
// carried across 307/308. The refused hop must surface the 3xx itself with a
// nil error (never a rewritten method, never a followed hop), and a GET chain
// must be unaffected.
func TestWithPreserveMethod_end_to_end(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		status     int
		wantHop    bool
		wantStatus int
	}{
		{"POST through 301 refused", http.MethodPost, http.StatusMovedPermanently, false, http.StatusMovedPermanently},
		{"POST through 302 refused", http.MethodPost, http.StatusFound, false, http.StatusFound},
		{"POST through 303 refused", http.MethodPost, http.StatusSeeOther, false, http.StatusSeeOther},
		{"POST through 307 followed", http.MethodPost, http.StatusTemporaryRedirect, true, http.StatusOK},
		{"POST through 308 followed", http.MethodPost, http.StatusPermanentRedirect, true, http.StatusOK},
		{"GET through 302 followed", http.MethodGet, http.StatusFound, true, http.StatusOK},
		{"GET through 307 followed", http.MethodGet, http.StatusTemporaryRedirect, true, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, hopMethod := preserveMethodChain(t, tt.status)
			client := srv.Client()
			client.CheckRedirect = httpclient.RedirectPolicy(httpclient.WithSameOrigin(true), httpclient.WithPreserveMethod(true))

			var body io.Reader = http.NoBody
			if tt.method == http.MethodPost {
				// A *strings.Reader gives NewRequest a GetBody, so a 307/308
				// can replay the body (without it net/http declines the hop
				// itself and this test would pass for the wrong reason).
				body = strings.NewReader("payload")
			}
			req, err := http.NewRequestWithContext(t.Context(), tt.method, srv.URL+"/start", body)
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("Do: %v (a refused method-changing hop must surface the 3xx, not fail the request)", err)
			}
			defer resp.Body.Close()
			httpclient.Drain(resp.Body)

			if resp.StatusCode != tt.wantStatus {
				t.Errorf("status = %d, want %d", resp.StatusCode, tt.wantStatus)
			}
			got := hopMethod.Load()
			if !tt.wantHop {
				if got != nil {
					t.Errorf("hop was reached with %s; the method-changing hop must not be followed", *got)
				}
				if loc := resp.Header.Get("Location"); loc == "" {
					t.Error("Location header missing from the surfaced redirect response")
				}
				return
			}
			if got == nil {
				t.Fatal("hop was never reached, want the redirect followed")
			}
			if *got != tt.method {
				t.Errorf("hop method = %s, want %s (the option never rewrites the method)", *got, tt.method)
			}
		})
	}
}

// TestWithPreserveMethod_end_to_end_307_then_302 is the chained case through
// real net/http: the 307 keeps POST (followed), the following 302 downgrades it
// to GET (refused), so the caller receives the second hop's 302 and the final
// target is never contacted.
func TestWithPreserveMethod_end_to_end_307_then_302(t *testing.T) {
	var endHit atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/end", func(http.ResponseWriter, *http.Request) { endHit.Store(true) })
	mux.HandleFunc("/mid", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/end", http.StatusFound)
	})
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/mid", http.StatusTemporaryRedirect)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := srv.Client()
	client.CheckRedirect = httpclient.RedirectPolicy(httpclient.WithSameOrigin(true), httpclient.WithPreserveMethod(true))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/start", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	httpclient.Drain(resp.Body)

	if resp.StatusCode != http.StatusFound {
		t.Errorf("status = %d, want 302 (the second hop's response, surfaced)", resp.StatusCode)
	}
	if endHit.Load() {
		t.Error("final target was contacted; the method-changing second hop must not be followed")
	}
}

// TestRefuseAllRedirects_surfaces_3xx_and_never_follows is the end-to-end
// contract: a client configured with the policy hands back the 302 itself
// (nil error), and the redirect target — which would have received the
// token-bearing headers — is never contacted.
func TestRefuseAllRedirects_surfaces_3xx_and_never_follows(t *testing.T) {
	var targetHit atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/hop", func(http.ResponseWriter, *http.Request) { targetHit.Store(true) })
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/hop", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: httpclient.RefuseAllRedirects}
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/start", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("X-Api-Token", "supersecret")

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do: %v (the refused redirect must surface as a response, not an error)", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusFound {
		t.Errorf("status = %d, want %d (the redirect response itself)", resp.StatusCode, http.StatusFound)
	}
	if loc := resp.Header.Get("Location"); loc == "" {
		t.Error("Location header missing from the surfaced redirect response")
	}
	if targetHit.Load() {
		t.Error("redirect target was contacted; the hop must never be followed")
	}
}

// hop judges a redirect to target after the requests in via, each "METHOD URL"
// or a URL for a GET, the first request first.
func hop(t *testing.T, policy func(*http.Request, []*http.Request) error, target string, via ...string) error {
	t.Helper()
	request := func(s string) *http.Request {
		method, address, ok := strings.Cut(s, " ")
		if !ok {
			method, address = http.MethodGet, s
		}
		req, err := http.NewRequestWithContext(t.Context(), method, address, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		return req
	}
	var before []*http.Request
	for _, s := range via {
		before = append(before, request(s))
	}
	return policy(request(target), before)
}

func TestRedirectPolicies(t *testing.T) {
	t.Parallel()
	const (
		followed  = httpclient.RedirectReason(0)
		other     = httpclient.RedirectOtherOrigin
		downgrade = httpclient.RedirectDowngrade
		tooMany   = httpclient.RedirectTooMany
	)
	byDefault := httpclient.DefaultRedirectPolicy
	none := httpclient.RedirectPolicy()
	origin := httpclient.RedirectPolicy(httpclient.WithSameOrigin(true))
	hosts := httpclient.RedirectPolicy(httpclient.WithAllowedHosts("cdn.example", "2001:db8::a", ""))
	both := httpclient.RedirectPolicy(httpclient.WithSameOrigin(true), httpclient.WithAllowedHosts("app.example", "cdn.example"))
	six := []string{"http://app.example/", "http://app.example/2", "http://app.example/3", "http://app.example/4", "http://app.example/5", "http://app.example/6"}
	for name, tc := range map[string]struct {
		policy func(*http.Request, []*http.Request) error
		target string
		via    []string
		want   httpclient.RedirectReason
	}{
		"default, same host":                      {byDefault, "http://app.example/b", six[:1], followed},
		"default, same host in capitals":          {byDefault, "http://APP.example/b", six[:1], followed},
		"default, another port":                   {byDefault, "http://app.example:8080/b", six[:1], followed},
		"default, up to https":                    {byDefault, "https://app.example/b", six[:1], followed},
		"default, down to http":                   {byDefault, "http://app.example/b", []string{"https://app.example/"}, downgrade},
		"default, up and down again":              {byDefault, "http://app.example/c", []string{"http://app.example/", "https://app.example/b"}, downgrade},
		"default, another host":                   {byDefault, "http://cdn.example/b", six[:1], other},
		"default, a host below":                   {byDefault, "http://x.app.example/b", six[:1], other},
		"default, back from another host":         {byDefault, "http://app.example/b", []string{"http://app.example/", "http://app.example/2"}, followed},
		"default, the fifth":                      {byDefault, "http://app.example/b", six[:5], followed},
		"default, the sixth":                      {byDefault, "http://app.example/b", six, tooMany},
		"no option":                               {none, "http://app.example/b", six[:1], other},
		"origin, same":                            {origin, "http://app.example/b", six[:1], followed},
		"origin, the default port written out":    {origin, "http://app.example:80/b", six[:1], followed},
		"origin, another port":                    {origin, "http://app.example:8080/b", six[:1], other},
		"origin, up to https":                     {origin, "https://app.example/b", six[:1], other},
		"origin, an IPv6 host in another writing": {origin, "http://[2001:db8:0::A]/b", []string{"http://[2001:db8::a]/"}, followed},
		"origin, another zone":                    {origin, "http://[fe80::1%25ETH0]/b", []string{"http://[fe80::1%25eth0]/"}, other},
		"hosts, a listed one":                     {hosts, "https://CDN.example:8443/b", []string{"https://app.example/"}, followed},
		"hosts, a listed address":                 {hosts, "https://[2001:db8:0::a]/b", []string{"https://app.example/"}, followed},
		"hosts, the first one is not listed":      {hosts, "https://app.example/b", []string{"https://app.example/"}, other},
		"hosts, a listed one over http":           {hosts, "http://cdn.example/b", []string{"https://app.example/"}, downgrade},
		"both, the first host on another port":    {both, "http://app.example:8080/b", six[:1], other},
		"both, a listed host":                     {both, "http://cdn.example:8080/b", six[:1], followed},
	} {
		err := hop(t, tc.policy, tc.target, tc.via...)
		refused, typed := errors.AsType[*httpclient.RedirectRefusedError](err)
		switch {
		case tc.want == followed && err != nil:
			t.Errorf("%s: %v, want it followed", name, err)
		case tc.want != followed && (!typed || refused.Reason != tc.want):
			t.Errorf("%s: %v, want a refusal with reason %d", name, err, tc.want)
		case typed && strings.Contains(err.Error(), "example"):
			t.Errorf("%s: the refusal %q names the host", name, err)
		}
	}
}

// WithPreserveMethod only narrows: the other rules refuse first, with an error.
func TestWithPreserveMethodJudgesTheFirstRequest(t *testing.T) {
	t.Parallel()
	policy := httpclient.RedirectPolicy(httpclient.WithSameOrigin(true), httpclient.WithPreserveMethod(true))
	const app = "http://app.example/"
	for name, tc := range map[string]struct {
		target string
		via    []string
		want   error
	}{
		"kept":                        {"POST " + app + "b", []string{"POST " + app}, nil},
		"a GET":                       {app + "b", []string{app}, nil},
		"changed":                     {app + "b", []string{"POST " + app}, http.ErrUseLastResponse},
		"changed by a later redirect": {app + "c", []string{"POST " + app, "POST " + app + "b"}, http.ErrUseLastResponse},
	} {
		if err := hop(t, policy, tc.target, tc.via...); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if err := hop(t, policy, "http://other.example/", "POST "+app); errors.Is(err, http.ErrUseLastResponse) || err == nil {
		t.Errorf("another host: %v, want a refusal", err)
	}
}
