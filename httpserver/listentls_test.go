package httpserver_test

import (
	"context"
	"crypto/tls"
	"net/http"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

func TestListenTLSNegotiatesHTTP2(t *testing.T) {
	c := newTestCerts(t)
	ln, err := httpserver.ListenTLS(t.Context(), httpserver.ListenSetting{Name: "LISTEN_ADDR", Addr: "127.0.0.1:0"}, c.Certs)
	if err != nil {
		t.Fatalf("ListenTLS: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- httpserver.Run(ctx, httpserver.New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Proto", r.Proto)
		})), ln)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	url := "https://" + ln.Addr().String() + "/"
	tlsCfg := &tls.Config{RootCAs: c.pool(t), ServerName: "localhost", MinVersion: tls.VersionTLS12}
	for _, tc := range []struct {
		transport *http.Transport
		name      string
		major     int
	}{
		{name: "h2 and http/1.1 offered", major: 2, transport: &http.Transport{TLSClientConfig: tlsCfg.Clone(), ForceAttemptHTTP2: true}},
		{name: "http/1.1 alone offered", major: 1, transport: &http.Transport{
			TLSClientConfig: tlsCfg.Clone(),
			// A non-nil empty map turns the client's HTTP/2 off.
			TLSNextProto: map[string]func(string, *tls.Conn) http.RoundTripper{},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer tc.transport.CloseIdleConnections()
			resp, err := (&http.Client{Transport: tc.transport}).Get(url)
			if err != nil {
				t.Fatalf("GET: %v", err)
			}
			_ = resp.Body.Close()
			if resp.ProtoMajor != tc.major || resp.Header.Get("X-Proto") != resp.Proto {
				t.Errorf("served %s (handler saw %s), want HTTP/%d", resp.Proto, resp.Header.Get("X-Proto"), tc.major)
			}
		})
	}
}

func TestListenTLSReturnsListensError(t *testing.T) {
	c := newTestCerts(t)
	ln, err := httpserver.ListenTLS(t.Context(), httpserver.ListenSetting{Name: "LISTEN_ADDR"}, c.Certs)
	if err == nil {
		_ = ln.Close()
		t.Fatal("ListenTLS bound an empty address")
	}
	_, want := httpserver.Listen(t.Context(), httpserver.ListenSetting{Name: "LISTEN_ADDR"})
	if !strings.Contains(err.Error(), "LISTEN_ADDR") || err.Error() != want.Error() {
		t.Errorf("ListenTLS: %q, want Listen's %q", err, want)
	}
}

func TestListenTLSRefusesANilStore(t *testing.T) {
	ln, err := httpserver.ListenTLS(t.Context(), httpserver.ListenSetting{Name: "LISTEN_ADDR", Addr: "127.0.0.1:0"}, nil)
	if err == nil {
		_ = ln.Close()
		t.Fatal("ListenTLS bound with no certificate store")
	}
}
