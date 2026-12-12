package httpserver_test

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/httpserver/v3"
)

// serveCerts serves 200 "ok" through c's TLSConfig on a loopback socket and
// returns its address.
func serveCerts(t *testing.T, c *testCerts) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }),
		ReadHeaderTimeout: 5 * time.Second,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(tls.NewListener(ln, c.TLSConfig())) }()
	t.Cleanup(func() {
		_ = srv.Close()
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("Serve: %v", err)
		}
	})
	return ln.Addr().String()
}

// countingCache is a session cache that counts the sessions offered to it.
type countingCache struct {
	tls.ClientSessionCache
	puts int
	mu   sync.Mutex
}

func (c *countingCache) Put(key string, cs *tls.ClientSessionState) {
	if cs != nil {
		c.mu.Lock()
		c.puts++
		c.mu.Unlock()
	}
	c.ClientSessionCache.Put(key, cs)
}

// handshake makes one request over a fresh connection and returns its state.
func handshake(t *testing.T, addr string, cfg *tls.Config) tls.ConnectionState {
	t.Helper()
	conn, err := tls.Dial("tcp", addr, cfg)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(conn); err != nil {
		t.Fatal(err)
	}
	return conn.ConnectionState()
}

func TestCertsTLSConfig(t *testing.T) {
	c := newTestCerts(t)
	cfg := c.TLSConfig()
	if !slices.Equal(cfg.NextProtos, []string{"h2", "http/1.1"}) {
		t.Errorf("NextProtos %v, want h2 then http/1.1", cfg.NextProtos)
	}
	if len(cfg.Certificates) != 0 || cfg.GetCertificate == nil {
		t.Error("the config must carry no Certificates and a GetCertificate")
	}
	if !cfg.SessionTicketsDisabled {
		t.Error("session tickets are enabled")
	}
	cfg.NextProtos[0] = "changed"
	if c.TLSConfig().NextProtos[0] != "h2" {
		t.Error("a caller's edit reached the store's config")
	}
}

func TestCertsNeverResumeASession(t *testing.T) {
	for _, v := range []struct {
		name string
		ver  uint16
	}{{"TLS 1.2", tls.VersionTLS12}, {"TLS 1.3", tls.VersionTLS13}} {
		t.Run(v.name, func(t *testing.T) {
			c := newTestCerts(t)
			addr := serveCerts(t, c)
			cache := &countingCache{ClientSessionCache: tls.NewLRUClientSessionCache(4)}
			cfg := &tls.Config{
				RootCAs: c.pool(t), ServerName: "localhost", ClientSessionCache: cache,
				MinVersion: v.ver, MaxVersion: v.ver,
			}
			first := handshake(t, addr, cfg)
			if first.Version != v.ver {
				t.Fatalf("negotiated %#x", first.Version)
			}
			if cache.puts != 0 {
				t.Errorf("the server offered %d sessions", cache.puts)
			}
			if handshake(t, addr, cfg).DidResume {
				t.Error("the second connection resumed")
			}
			old := c.ServingFingerprint()
			a, _ := httpserver.NewAuthorities([]string{"https://new.example"}, nil)
			if err := c.Save(a, func() error { return nil }); err != nil {
				t.Fatalf("Save: %v", err)
			}
			leaf := handshake(t, addr, cfg).PeerCertificates[0]
			if fp := sha256.Sum256(leaf.Raw); fp != c.ServingFingerprint() || fp == old {
				t.Error("the reconnect after the Save was not served the new leaf")
			}
			if !slices.Contains(leaf.DNSNames, "new.example") {
				t.Errorf("the new leaf names %v", leaf.DNSNames)
			}
		})
	}
}

func TestCertsSendTheLeafThenTheRoot(t *testing.T) {
	c := newTestCerts(t)
	addr := serveCerts(t, c)
	for _, name := range []string{"localhost", "app.test", "127.0.0.1"} {
		t.Run(name, func(t *testing.T) {
			st := handshake(t, addr, &tls.Config{RootCAs: c.pool(t), ServerName: name, MinVersion: tls.VersionTLS12})
			if len(st.PeerCertificates) != 2 {
				t.Fatalf("%d certificates sent, want 2", len(st.PeerCertificates))
			}
			if sha256.Sum256(st.PeerCertificates[0].Raw) != c.ServingFingerprint() {
				t.Error("the first certificate is not the serving leaf")
			}
			if sha256.Sum256(st.PeerCertificates[1].Raw) != c.RootFingerprint() {
				t.Error("the second certificate is not the live root")
			}
		})
	}
}

func TestCertsLeafNamesOnlyTheList(t *testing.T) {
	c := newTestCerts(t, "https://app.example:8443")
	addr := serveCerts(t, c)
	st := handshake(t, addr, &tls.Config{RootCAs: c.pool(t), ServerName: "localhost", MinVersion: tls.VersionTLS12})
	leaf := st.PeerCertificates[0]
	opts := x509.VerifyOptions{Roots: c.pool(t), DNSName: "app.example"}
	if _, err := leaf.Verify(opts); err != nil {
		t.Errorf("the leaf does not verify for a listed name: %v", err)
	}
	opts.DNSName = "unlisted.example"
	if _, err := leaf.Verify(opts); err == nil {
		t.Error("the leaf verifies for an unlisted name")
	}
}
