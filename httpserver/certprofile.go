package httpserver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"slices"
	"time"
)

// The certificate lifetimes. A client clock behind by up to certSkew accepts
// a just-issued certificate, and a leaf is re-issued leafRenewWindow before
// its NotAfter, retried every reissueRetry after a failure. A root warns for
// its last rootFinalWindow; nothing replaces it automatically.
const (
	certSkew        = time.Hour
	leafLifetime    = 45 * 24 * time.Hour
	leafRenewWindow = 15 * 24 * time.Hour
	reissueRetry    = 10 * time.Minute
	rootLifetime    = 3650 * 24 * time.Hour
	rootFinalWindow = 90 * 24 * time.Hour
)

// pemCertificate is the PEM block type of a certificate.
const pemCertificate = "CERTIFICATE"

// maxFixedName is RFC 5280 Appendix A.1's ub-common-name and
// ub-organization-name, the two attributes the fixed name fills.
const maxFixedName = 64

// certPair is a private key and the certificate it pairs with, the content
// of one key file.
type certPair struct {
	key  *ecdsa.PrivateKey
	cert *x509.Certificate
}

// validFixedName reports whether name can be the certificate's fixed name:
// an ASCII LDH name of at most 64 octets.
func validFixedName(name string) bool {
	return len(name) <= maxFixedName && ldhName(lowerASCIIString(name))
}

// newRoot creates a self-signed P-384 root valid from now minus certSkew for
// rootLifetime. rand feeds the serial and the signature; production passes
// crypto/rand.Reader.
func newRoot(rand io.Reader, now time.Time, fixedName string) (*certPair, error) {
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand)
	if err != nil {
		return nil, fmt.Errorf("httpserver: generate the root key: %w", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("httpserver: encode the root key: %w", err)
	}
	point, err := key.PublicKey.Bytes()
	if err != nil {
		return nil, fmt.Errorf("httpserver: encode the root key: %w", err)
	}
	serial, err := certSerial(rand)
	if err != nil {
		return nil, err
	}
	spkiHash := sha256.Sum256(spki)
	skid := sha256.Sum256(point)
	now = now.Truncate(time.Second)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization: []string{fixedName},
			CommonName:   "local root " + hex.EncodeToString(spkiHash[:8]),
		},
		NotBefore:             now.Add(-certSkew),
		NotAfter:              now.Add(rootLifetime),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		// Set here, so CreateCertificate never reaches the x509sha256skid
		// GODEBUG that would make it SHA-1 (RFC 7093 section 2, method 1).
		SubjectKeyId: skid[:20],
	}
	return signPair(rand, tmpl, tmpl, key, key)
}

// newLeaf issues a P-256 serving certificate under root for the fixed name,
// localhost, the loopback addresses and every entry a names, valid from now
// minus certSkew for leafLifetime, past the root's own NotAfter if need be.
func newLeaf(rand io.Reader, now time.Time, root *certPair, fixedName string, a *Authorities) (*certPair, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand)
	if err != nil {
		return nil, fmt.Errorf("httpserver: generate the leaf key: %w", err)
	}
	serial, err := certSerial(rand)
	if err != nil {
		return nil, err
	}
	names, addrs := leafSANs(fixedName, a)
	now = now.Truncate(time.Second)
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: fixedName},
		NotBefore:             now.Add(-certSkew),
		NotAfter:              now.Add(leafLifetime),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              names,
	}
	for _, ip := range addrs {
		tmpl.IPAddresses = append(tmpl.IPAddresses, net.IP(ip.AsSlice()))
	}
	return signPair(rand, tmpl, root.cert, key, root.key)
}

// leafSANs are the names and addresses a leaf issued for a carries: the
// fixed name, localhost, the loopback addresses, then every entry a names.
func leafSANs(fixedName string, a *Authorities) ([]string, []netip.Addr) {
	names, ips := a.sanInputs()
	names = dedupe(slices.Concat([]string{lowerASCIIString(fixedName), "localhost"}, names))
	addrs := dedupe(slices.Concat([]netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.IPv6Loopback()}, ips))
	return names, addrs
}

// signPair signs tmpl for key under parent with signer and parses the result,
// so the pair holds the certificate as a client reads it, which is also the
// only parent a leaf may be issued under.
func signPair(rand io.Reader, tmpl, parent *x509.Certificate, key, signer *ecdsa.PrivateKey) (*certPair, error) {
	der, err := x509.CreateCertificate(rand, tmpl, parent, &key.PublicKey, signer)
	if err != nil {
		return nil, fmt.Errorf("httpserver: sign the certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("httpserver: parse the signed certificate: %w", err)
	}
	return &certPair{key: key, cert: cert}, nil
}

// certSerial is 20 octets from rand with the top bit cleared, Go's own
// default shape, and 1 for a draw of zero, since RFC 5280 section 4.1.2.2
// requires a positive serial.
func certSerial(rand io.Reader) (*big.Int, error) {
	var b [20]byte
	if _, err := io.ReadFull(rand, b[:]); err != nil {
		return nil, fmt.Errorf("httpserver: draw a certificate serial: %w", err)
	}
	b[0] &= 0x7f
	n := new(big.Int).SetBytes(b[:])
	if n.Sign() == 0 {
		n.SetInt64(1)
	}
	return n, nil
}

func dedupe[T comparable](s []T) []T {
	out := s[:0:0]
	for _, v := range s {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// encode is the pair as one PEM file, a PKCS#8 PRIVATE KEY then its
// CERTIFICATE, the form tls.X509KeyPair reads from one buffer.
func (p *certPair) encode() ([]byte, error) {
	key, err := x509.MarshalPKCS8PrivateKey(p.key)
	if err != nil {
		return nil, fmt.Errorf("httpserver: encode the key: %w", err)
	}
	out := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})
	return append(out, pem.EncodeToMemory(&pem.Block{Type: pemCertificate, Bytes: p.cert.Raw})...), nil
}

// errNotECDSA is a key file whose key is not ECDSA, which no file this
// package writes holds.
var errNotECDSA = errors.New("httpserver: the key is not ECDSA")

// errNotAPair is a key file that does not decode as a certificate and its
// key. It stands for the tls error, which can quote the file's PEM labels.
var errNotAPair = errors.New("httpserver: the key file does not hold a certificate and its key")

// decodePair loads one key file as a pair, the key matching the certificate
// as tls.X509KeyPair checks it.
func decodePair(b []byte) (*certPair, error) {
	kp, err := tls.X509KeyPair(b, b)
	if err != nil {
		return nil, errNotAPair
	}
	key, ok := kp.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errNotECDSA
	}
	return &certPair{key: key, cert: kp.Leaf}, nil
}

// fingerprint is the SHA-256 of a certificate's DER, the value a host verb
// and a browser's certificate viewer show.
func fingerprint(der []byte) [sha256.Size]byte { return sha256.Sum256(der) }
