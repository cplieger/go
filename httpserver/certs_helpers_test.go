package httpserver_test

import (
	"context"
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

// testCerts is a store in a temporary directory and its bundle's path.
type testCerts struct {
	*httpserver.Certs
	Bundle string
}

// newTestCerts opens a store for publicURLs and closes it at cleanup.
func newTestCerts(t *testing.T, publicURLs ...string) *testCerts {
	t.Helper()
	dir := t.TempDir()
	a, _ := httpserver.NewAuthorities(publicURLs, nil)
	cfg := httpserver.CertConfig{
		Dir: filepath.Join(dir, "keys"), TrustBundleFile: filepath.Join(dir, "bundle.pem"),
		FixedName: "app.test", Logger: discardLogger(),
	}
	// The renewal loop must outlive t.Context, which ends before cleanup.
	c, err := httpserver.OpenCerts(context.Background(), cfg, a)
	if err != nil {
		t.Fatalf("OpenCerts: %v", err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return &testCerts{Certs: c, Bundle: cfg.TrustBundleFile}
}

// pool is the bundle's certificates as a client's roots.
func (c *testCerts) pool(t *testing.T) *x509.CertPool {
	t.Helper()
	b, err := os.ReadFile(c.Bundle)
	if err != nil {
		t.Fatal(err)
	}
	p := x509.NewCertPool()
	if !p.AppendCertsFromPEM(b) {
		t.Fatal("the bundle holds no certificate")
	}
	return p
}
