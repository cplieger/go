package certtest_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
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
	here := []net.IP{net.IPv4(127, 0, 0, 1)}
	expired := &x509.Certificate{IPAddresses: here, NotAfter: time.Now().Add(-24 * time.Hour)}
	for name, c := range map[string]struct {
		leaf    *certtest.Leaf
		refused func(error) bool
	}{
		"by the root":          {leaf: root.Issue(t, nil)},
		"by an intermediate":   {leaf: root.Sub(t).Issue(t, nil)},
		"by one below another": {leaf: root.Sub(t).Sub(t, certtest.WithKey(certtest.RSA)).Issue(t, nil)},
		"with an RSA key":      {leaf: root.Issue(t, nil, certtest.WithKey(certtest.RSA))},
		"with an Ed25519 key":  {leaf: root.Issue(t, nil, certtest.WithKey(certtest.Ed25519))},
		"by a CA nobody trusts": {leaf: certtest.NewCA(t).Issue(t, nil), refused: func(err error) bool {
			_, ok := errors.AsType[x509.UnknownAuthorityError](err)
			return ok
		}},
		"that has expired": {leaf: root.Issue(t, expired), refused: func(err error) bool {
			invalid, ok := errors.AsType[x509.CertificateInvalidError](err)
			return ok && invalid.Reason == x509.Expired
		}},
		"for another name": {leaf: root.Issue(t, &x509.Certificate{DNSNames: []string{"other.example"}}), refused: func(err error) bool {
			_, ok := errors.AsType[x509.HostnameError](err)
			return ok
		}},
	} {
		if err := ask(t, c.leaf, root); c.refused == nil && err != nil || c.refused != nil && !c.refused(err) {
			t.Errorf("a leaf %s: %v", name, err)
		}
	}
	if expired.SerialNumber != nil || expired.KeyUsage != 0 || !expired.NotBefore.IsZero() {
		t.Error("Issue changed the caller's template")
	}
	later := root.Issue(t, &x509.Certificate{IPAddresses: here, NotBefore: time.Now().Add(24 * time.Hour)})
	for name, cert := range map[string]*x509.Certificate{"expired": root.Issue(t, expired).Cert, "not yet valid": later.Cert} {
		if !cert.NotBefore.Before(cert.NotAfter) {
			t.Errorf("the certificate that is %s runs from %v to %v", name, cert.NotBefore, cert.NotAfter)
		}
	}
}

func TestSub_namesItsIssuer(t *testing.T) {
	t.Parallel()
	upper := certtest.NewCA(t).Sub(t)
	lower := upper.Sub(t)
	if !bytes.Equal(lower.Cert.AuthorityKeyId, upper.Cert.SubjectKeyId) || len(upper.Cert.SubjectKeyId) == 0 {
		t.Errorf("the lower CA names the key %x, its issuer has %x", lower.Cert.AuthorityKeyId, upper.Cert.SubjectKeyId)
	}
	first, second := lower.Issue(t, nil), lower.Issue(t, nil)
	first.Chain[0] = nil
	if len(second.Chain) != 2 || second.Chain[0] == nil {
		t.Error("two leaves share one chain")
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
		if block, _ := pem.Decode(certtest.KeyPEM(t, leaf.Key, certtest.PKCS8)); block == nil || block.Type != "PRIVATE KEY" {
			t.Errorf("kind %d is no PKCS #8 block", kind)
		}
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
