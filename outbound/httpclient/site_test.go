package httpclient

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/site"
)

// A site that refused the key, or asked for silence, is not asked again by the
// retry loop, and the error still says which site it was.
func TestRetryOverSite(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked++
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	s := site.New(site.Config{Name: "tracker"})
	client := NewRetry(s.Wrap(Transport()), RefuseAllRedirects, TransportConfig{BaseDelay: time.Millisecond})
	for i := range 3 {
		_, err := GetBytes(t.Context(), client, srv.URL+"/?key=geheim", WithBaseDelay(time.Millisecond))
		if i == 0 {
			if !errors.Is(err, ErrUnauthorized) {
				t.Errorf("the first answer: %v", err)
			}
			continue
		}
		held, ok := errors.AsType[*site.Error](err)
		if !ok || held.Code != site.Stopped || !strings.Contains(err.Error(), "tracker refused the key") || strings.Contains(err.Error(), "geheim") {
			t.Errorf("request %d: %v, want that the site is stopped", i+1, err)
		}
	}
	if asked != 1 {
		t.Errorf("the site was asked %d times, want once", asked)
	}
}

func TestProxyFromEnv(t *testing.T) {
	env := map[string]string{"HTTPS_PROXY": "http://capital:1", "https_proxy": "http://small:2", "HTTP_PROXY": "http://capital:3", "http_proxy": "", "no_proxy": "home.example"}
	lookup := func(name string) (string, bool) { v, ok := env[name]; return v, ok }
	proxy, err := ProxyFromEnv(lookup)
	if err != nil {
		t.Fatal(err)
	}
	for address, want := range map[string]string{"https://a.example/": "http://small:2", "http://a.example/": "http://capital:3", "https://home.example/": ""} {
		got := ""
		if u, err := proxy(httptest.NewRequest(http.MethodGet, address, http.NoBody)); err != nil {
			t.Error(err)
		} else if u != nil {
			got = u.String()
		}
		if got != want {
			t.Errorf("the proxy for %s = %q, want %q", address, got, want)
		}
	}
	env["https_proxy"] = "small:2"
	if _, err := ProxyFromEnv(lookup); err == nil || !strings.Contains(err.Error(), "HTTPS_PROXY") {
		t.Errorf("a proxy without a scheme: %v", err)
	}
}
