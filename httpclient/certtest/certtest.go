// Package certtest makes throwaway certificates for tests: a CA, an intermediate one
// and the leaves they sign. Only _test.go files import it, so its code never reaches a
// production binary.
//
// A certificate is valid from an hour before it is made until an hour after, so a
// clock that is a little off does not refuse it. Every call makes a new key, so two
// CAs never trust each other. A fault ends the test.
package certtest

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// CA signs certificates. Its fields are for reading.
type CA struct {
	Cert *x509.Certificate
	Key  crypto.Signer
	// above holds the intermediates between Cert and the root, Cert first; it is
	// empty for a root.
	above []*x509.Certificate
}

// Leaf is a certificate a [CA] signed for a server or a client.
type Leaf struct {
	Cert *x509.Certificate
	Key  crypto.Signer
	// Chain holds the intermediates a peer needs beside its root, the issuer first.
	// It is empty for a leaf a root signed.
	Chain []*x509.Certificate
}

// KeyKind is the kind of key a certificate is made for.
type KeyKind int

// The kinds [WithKey] takes.
const (
	ECDSA KeyKind = iota // P-256
	RSA                  // 2048 bits
	Ed25519
)

// Option changes how a certificate is made.
type Option func(*options)

type options struct{ key KeyKind }

// WithKey selects the kind of the new key. The default is [ECDSA].
func WithKey(kind KeyKind) Option { return func(o *options) { o.key = kind } }

// NewCA makes a root that signed itself.
func NewCA(tb testing.TB, opts ...Option) *CA {
	tb.Helper()
	key := newKey(tb, opts)
	return &CA{Cert: sign(tb, caTemplate("certtest root"), nil, key.Public(), key), Key: key}
}

// Sub makes an intermediate CA that ca signed.
func (ca *CA) Sub(tb testing.TB, opts ...Option) *CA {
	tb.Helper()
	key := newKey(tb, opts)
	cert := sign(tb, caTemplate("certtest intermediate"), ca.Cert, key.Public(), ca.Key)
	return &CA{Cert: cert, Key: key, above: append([]*x509.Certificate{cert}, ca.above...)}
}

// Issue signs a leaf for tmpl, which stays as it is. A nil tmpl is a server at
// localhost, 127.0.0.1 and ::1. What tmpl leaves at zero is filled in: the serial
// number, NotBefore, NotAfter, KeyUsage, and ExtKeyUsage for a server and a client.
// So a leaf that has expired is a tmpl with a NotAfter of its own.
func (ca *CA) Issue(tb testing.TB, tmpl *x509.Certificate, opts ...Option) *Leaf {
	tb.Helper()
	if tmpl == nil {
		tmpl = &x509.Certificate{
			Subject:     pkix.Name{CommonName: "certtest leaf"},
			DNSNames:    []string{"localhost"},
			IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
		}
	}
	full := *tmpl
	if full.KeyUsage == 0 {
		full.KeyUsage = x509.KeyUsageDigitalSignature
	}
	if full.ExtKeyUsage == nil {
		full.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}
	}
	key := newKey(tb, opts)
	return &Leaf{Cert: sign(tb, &full, ca.Cert, key.Public(), ca.Key), Key: key, Chain: slices.Clone(ca.above)}
}

// PEM is the CA's own certificate, for httpclient.CATransport or a CA file.
func (ca *CA) PEM() []byte { return CertPEM(ca.Cert) }

// Pool is a new pool that trusts the CA alone.
func (ca *CA) Pool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(ca.Cert)
	return pool
}

// TLSCertificate is the leaf with its chain and key, for a tls.Config.
func (l *Leaf) TLSCertificate() tls.Certificate {
	c := tls.Certificate{Certificate: [][]byte{l.Cert.Raw}, PrivateKey: l.Key, Leaf: l.Cert}
	for _, above := range l.Chain {
		c.Certificate = append(c.Certificate, above.Raw)
	}
	return c
}

// CertPEM encodes certs one after another, as a certificate file holds them.
func CertPEM(certs ...*x509.Certificate) []byte {
	var out bytes.Buffer
	for _, c := range certs {
		_ = pem.Encode(&out, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
	}
	return out.Bytes()
}

// KeyForm is how [KeyPEM] writes a key.
type KeyForm int

// The forms a key file can have.
const (
	// PKCS8 is "PRIVATE KEY", which every kind of key has.
	PKCS8 KeyForm = iota
	// Traditional is "RSA PRIVATE KEY" (PKCS #1) or "EC PRIVATE KEY" (SEC 1), as
	// OpenSSL calls it. Ed25519 has none.
	Traditional
)

// KeyPEM encodes key as a key file holds it.
func KeyPEM(tb testing.TB, key crypto.Signer, form KeyForm) []byte {
	tb.Helper()
	block := &pem.Block{Type: "PRIVATE KEY"}
	var err error
	switch k := key.(type) {
	case *rsa.PrivateKey:
		if form == Traditional {
			block.Type, block.Bytes = "RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(k)
		}
	case *ecdsa.PrivateKey:
		if form == Traditional {
			block.Type = "EC PRIVATE KEY"
			block.Bytes, err = x509.MarshalECPrivateKey(k)
		}
	default:
		if form == Traditional {
			tb.Fatalf("certtest: a %T has no traditional form", key)
		}
	}
	if block.Bytes == nil && err == nil {
		block.Bytes, err = x509.MarshalPKCS8PrivateKey(key)
	}
	if err != nil {
		tb.Fatalf("certtest: encode key: %v", err)
	}
	return pem.EncodeToMemory(block)
}

// SelfSignedCA is the certificate of a new CA, PEM-encoded, for a test that needs a CA
// and nothing it signed.
func SelfSignedCA(tb testing.TB) []byte {
	tb.Helper()
	return NewCA(tb).PEM()
}

// WriteSelfSignedCA writes a [SelfSignedCA] to ca.pem under tb.TempDir and returns its
// path, for code that reads a CA file.
func WriteSelfSignedCA(tb testing.TB) string {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "ca.pem")
	if err := os.WriteFile(path, SelfSignedCA(tb), 0o600); err != nil {
		tb.Fatalf("certtest: write CA file: %v", err)
	}
	return path
}

func caTemplate(name string) *x509.Certificate {
	return &x509.Certificate{
		Subject:               pkix.Name{CommonName: name + " " + rand.Text()}, // a CA named like its issuer would seem to have signed itself
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
}

func newKey(tb testing.TB, opts []Option) crypto.Signer {
	tb.Helper()
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	var key crypto.Signer
	var err error
	switch o.key {
	case RSA:
		key, err = rsa.GenerateKey(rand.Reader, 2048)
	case Ed25519:
		_, key, err = ed25519.GenerateKey(rand.Reader)
	case ECDSA:
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	default:
		tb.Fatalf("certtest: no key kind %d", o.key)
	}
	if err != nil {
		tb.Fatalf("certtest: generate key: %v", err)
	}
	return key
}

// sign makes the certificate for tmpl, by itself where parent is nil. crypto/x509
// draws the serial number tmpl leaves out.
func sign(tb testing.TB, tmpl, parent *x509.Certificate, public crypto.PublicKey, signer crypto.Signer) *x509.Certificate {
	tb.Helper()
	from, until := tmpl.NotBefore, tmpl.NotAfter
	if from.IsZero() {
		if from = time.Now(); !until.IsZero() && until.Before(from) {
			from = until
		}
		tmpl.NotBefore = from.Add(-time.Hour)
	}
	if until.IsZero() {
		if until = time.Now(); tmpl.NotBefore.After(until) {
			until = tmpl.NotBefore
		}
		tmpl.NotAfter = until.Add(time.Hour)
	}
	if parent == nil {
		parent = tmpl
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, public, signer)
	if err != nil {
		tb.Fatalf("certtest: create certificate: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		tb.Fatalf("certtest: parse certificate: %v", err)
	}
	return cert
}
