package certtest_test

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/httpclient/v2/certtest"
)

// ask makes one request over TLS to a server with leaf, trusting ca alone.
func ask(t *testing.T, leaf *certtest.Leaf, ca *certtest.CA) error {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{leaf.TLSCertificate()}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()
	tr, err := httpclient.CATransport(ca.PEM())
	if err != nil {
		t.Fatal(err)
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req) //nolint:bodyclose // DrainClose below closes it
	if err == nil {
		httpclient.DrainClose(resp.Body)
	}
	return err
}

func TestIssue(t *testing.T) {
	t.Parallel()
	root := certtest.NewCA(t)
	expired := &x509.Certificate{DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-2 * time.Hour), NotAfter: time.Now().Add(-time.Hour)}
	for name, c := range map[string]struct {
		leaf    *certtest.Leaf
		trusted *certtest.CA
		works   bool
	}{
		"by the root":             {root.Issue(t, nil), root, true},
		"by an intermediate":      {root.Sub(t).Issue(t, nil), root, true},
		"by one below another":    {root.Sub(t).Sub(t, certtest.WithKey(certtest.RSA)).Issue(t, nil), root, true},
		"an RSA key":              {root.Issue(t, nil, certtest.WithKey(certtest.RSA)), root, true},
		"an Ed25519 key":          {root.Issue(t, nil, certtest.WithKey(certtest.Ed25519)), root, true},
		"by a CA nobody trusts":   {certtest.NewCA(t).Issue(t, nil), root, false},
		"expired":                 {root.Issue(t, expired), root, false},
		"for a name that differs": {root.Issue(t, &x509.Certificate{DNSNames: []string{"other.example"}}), root, false},
	} {
		if err := ask(t, c.leaf, c.trusted); (err == nil) != c.works {
			t.Errorf("a leaf %s: %v, want it accepted: %v", name, err, c.works)
		}
	}
	if expired.SerialNumber != nil || expired.KeyUsage != 0 {
		t.Error("Issue changed the caller's template")
	}
}

func TestKeyPEM(t *testing.T) {
	t.Parallel()
	ca := certtest.NewCA(t)
	for kind, is := range map[certtest.KeyKind]func(any) bool{
		certtest.ECDSA:   func(k any) bool { _, ok := k.(*ecdsa.PrivateKey); return ok },
		certtest.RSA:     func(k any) bool { _, ok := k.(*rsa.PrivateKey); return ok },
		certtest.Ed25519: func(k any) bool { _, ok := k.(ed25519.PrivateKey); return ok },
	} {
		leaf := ca.Sub(t).Issue(t, nil, certtest.WithKey(kind))
		pair, err := tls.X509KeyPair(certtest.CertPEM(append([]*x509.Certificate{leaf.Cert}, leaf.Chain...)...), certtest.KeyPEM(t, leaf.Key, certtest.PKCS8))
		if err != nil || !is(pair.PrivateKey) || len(pair.Certificate) != 2 {
			t.Errorf("kind %d: %v, a %T with %d certificates", kind, err, pair.PrivateKey, len(pair.Certificate))
		}
		if _, err := leaf.Cert.Verify(x509.VerifyOptions{Roots: ca.Pool()}); err == nil {
			t.Errorf("kind %d: the leaf verifies without its intermediate", kind)
		}
	}
}

func TestKeyPEM_traditional(t *testing.T) {
	t.Parallel()
	ca := certtest.NewCA(t)
	for kind, want := range map[certtest.KeyKind]string{certtest.ECDSA: "EC PRIVATE KEY", certtest.RSA: "RSA PRIVATE KEY"} {
		leaf := ca.Issue(t, nil, certtest.WithKey(kind))
		key := certtest.KeyPEM(t, leaf.Key, certtest.Traditional)
		if block, _ := pem.Decode(key); block == nil || block.Type != want {
			t.Errorf("kind %d is no %q:\n%.40s", kind, want, key)
		}
		if _, err := tls.X509KeyPair(certtest.CertPEM(leaf.Cert), key); err != nil {
			t.Errorf("kind %d: %v", kind, err)
		}
	}
}
