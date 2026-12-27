package httpclient_test

import (
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/httpclient/v2/certtest"
	"github.com/cplieger/go/proxyrule"
)

func TestCleartextCredentialRisk(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]bool{
		"http://nas.example:8989":           true,
		"HTTP://nas.example":                true,
		"http://192.0.2.1:32400":            true,
		"http://[2001:db8::1]:32400":        true,
		"http://localhost.example":          true,
		"http://127.0.0.1.nas.example":      true,
		"https://nas.example":               false,
		"http://localhost:32400":            false,
		"http://127.0.0.2":                  false,
		"http://[::1]:80":                   false,
		"http://[::ffff:127.0.0.1]:80":      false,
		"http://localhost.:32400":           false,
		"http://0.0.0.0:32400":              false,
		"http://[::]:32400":                 false,
		"http://Host.Docker.Internal:32400": false,
		"http://host.containers.internal":   false,
		"http://nas.internal":               true,
		"http://plex:32400":                 false,
		"http:///path":                      false,
		"unix:///run/app.sock":              false,
		"":                                  false,
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := httpclient.CleartextCredentialRisk(u); got != want {
			t.Errorf("CleartextCredentialRisk(%q) = %v, want %v", raw, got, want)
		}
	}
	if httpclient.CleartextCredentialRisk(nil) {
		t.Error("CleartextCredentialRisk(nil) = true, want false")
	}
}

func isProxyRefusal(err error) bool {
	_, ok := errors.AsType[*proxyrule.Error](err)
	return ok
}

// keyServer answers over TLS with HTTP/2 on offer, and tells what it was asked with.
func keyServer(t *testing.T) (srv *httptest.Server, ca []byte) {
	t.Helper()
	srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Seen", r.Proto+" "+r.Header.Get("X-Api-Key"))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}

// askWithKey sends a key through tr and returns what the server saw.
func askWithKey(t *testing.T, tr http.RoundTripper, target string) (string, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Api-Key", "k3y-of-the-test")
	resp, err := tr.RoundTrip(req) //nolint:bodyclose // DrainClose below closes it
	if err != nil {
		return "", err
	}
	defer httpclient.DrainClose(resp.Body)
	return resp.Header.Get("Seen"), nil
}

func TestCredentialTransport(t *testing.T) {
	t.Parallel()
	srv, ca := keyServer(t)
	tr, err := httpclient.CredentialTransport(httpclient.CredentialConfig{CAPEM: ca, HeaderTimeout: time.Minute, MaxIdlePerHost: 7})
	if err != nil {
		t.Fatal(err)
	}
	defer tr.CloseIdleConnections()
	want := "HTTP/2.0 k3y-of-the-test"
	if strings.Contains(os.Getenv("GODEBUG"), "http2debug=") {
		want = "HTTP/1.1 k3y-of-the-test"
	}
	if seen, err := askWithKey(t, tr, srv.URL); err != nil || seen != want {
		t.Errorf("the server saw %q, %v; want %q", seen, err, want)
	}
	if tr.ResponseHeaderTimeout != time.Minute || tr.MaxIdleConnsPerHost != 7 || tr.Proxy != nil {
		t.Errorf("HeaderTimeout %v, MaxIdlePerHost %d, a proxy %v", tr.ResponseHeaderTimeout, tr.MaxIdleConnsPerHost, tr.Proxy != nil)
	}
	for name, pemBytes := range map[string][]byte{"the system's certificates": nil, "another CA": certtest.SelfSignedCA(t)} {
		tr, err := httpclient.CredentialTransport(httpclient.CredentialConfig{CAPEM: pemBytes})
		if err != nil {
			t.Fatal(err)
		}
		if seen, err := askWithKey(t, tr, srv.URL); err == nil {
			t.Errorf("with %s the server saw %q, want its certificate refused", name, seen)
		}
	}
	if _, err := httpclient.CredentialTransport(httpclient.CredentialConfig{CAPEM: []byte{}}); !errors.Is(err, httpclient.ErrNoCertsInPEM) {
		t.Errorf("an empty CAPEM = %v, want ErrNoCertsInPEM", err)
	}
	proxied, err := httpclient.CredentialTransport(httpclient.CredentialConfig{CAPEM: ca, Proxy: func(*http.Request) (*url.URL, error) {
		return url.Parse("ftp://proxy.example")
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := askWithKey(t, proxied, srv.URL); !isProxyRefusal(err) {
		t.Errorf("with a proxy that is refused = %v, want its refusal", err)
	}
}

// Go's HTTP/2 debug log prints a request's headers. It is decided when a process
// starts, so the test starts one, and unsets GODEBUG in it as a program could.
func TestCredentialTransport_debugLog(t *testing.T) {
	if os.Getenv("HTTPCLIENT_TEST_CHILD") != "" {
		if os.Getenv("HTTPCLIENT_TEST_CHILD") == "unset" {
			if err := os.Unsetenv("GODEBUG"); err != nil {
				t.Fatal(err)
			}
		}
		srv, ca := keyServer(t)
		tr, err := httpclient.CredentialTransport(httpclient.CredentialConfig{CAPEM: ca})
		if err != nil {
			t.Fatal(err)
		}
		if seen, err := askWithKey(t, tr, srv.URL); err != nil || !strings.HasPrefix(seen, "HTTP/1.1 k3y") {
			t.Errorf("the server saw %.8q, %v; want HTTP/1.1", seen, err)
		}
		return
	}
	t.Parallel()
	for _, c := range []struct{ godebug, child string }{{"http2debug=1", "as it is"}, {"http2debug=2", "as it is"}, {"http2debug=1", "unset"}} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCredentialTransport_debugLog$", "-test.count=1")
		cmd.Env = append(os.Environ(), "GODEBUG="+c.godebug, "HTTPCLIENT_TEST_CHILD="+c.child)
		out, err := cmd.CombinedOutput()
		if err != nil || strings.Contains(string(out), "k3y-of-the-test") {
			t.Errorf("GODEBUG=%s, %s: %v, the key is in the log: %v\n%s", c.godebug, c.child, err, strings.Contains(string(out), "k3y-of-the-test"), out)
		}
	}
}
