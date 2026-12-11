package httpserver

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"encoding/pem"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	oidExtKeyUsage = asn1.ObjectIdentifier{2, 5, 29, 37}
	oidSAN         = asn1.ObjectIdentifier{2, 5, 29, 17}
)

// profileNow is the fake creation and issue instant the profile tests use.
var profileNow = time.Date(2026, 12, 11, 10, 30, 0, 0, time.UTC)

func mustRoot(t *testing.T, now time.Time) *certPair {
	t.Helper()
	root, err := newRoot(rand.Reader, now, "myapp")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func mustLeaf(t *testing.T, root *certPair, now time.Time, publicURLs ...string) *certPair {
	t.Helper()
	a, r := NewAuthorities(publicURLs, nil)
	if len(r.PublicURLs) != 0 {
		t.Fatalf("NewAuthorities refused %v", r.PublicURLs)
	}
	leaf, err := newLeaf(rand.Reader, now, root, "myapp", a)
	if err != nil {
		t.Fatal(err)
	}
	return leaf
}

func TestCertLifetimeConstants(t *testing.T) {
	for name, tc := range map[string]struct{ got, want time.Duration }{
		"skew":         {certSkew, time.Hour},
		"leaf":         {leafLifetime, 45 * 24 * time.Hour},
		"renew window": {leafRenewWindow, 15 * 24 * time.Hour},
		"retry":        {reissueRetry, 10 * time.Minute},
		"root":         {rootLifetime, 3650 * 24 * time.Hour},
		"final window": {rootFinalWindow, 90 * 24 * time.Hour},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", name, tc.got, tc.want)
		}
	}
}

func TestRootProfile(t *testing.T) {
	root := mustRoot(t, profileNow).cert
	if c := root.PublicKey.(*ecdsa.PublicKey).Curve; c != elliptic.P384() {
		t.Errorf("root curve %v, want P-384", c.Params().Name)
	}
	if root.SignatureAlgorithm != x509.ECDSAWithSHA384 {
		t.Errorf("root SignatureAlgorithm %v, want ECDSAWithSHA384", root.SignatureAlgorithm)
	}
	if !root.BasicConstraintsValid || !root.IsCA || root.MaxPathLen != 0 || !root.MaxPathLenZero {
		t.Errorf("root basic constraints valid=%v ca=%v maxPathLen=%d zero=%v, want true true 0 true",
			root.BasicConstraintsValid, root.IsCA, root.MaxPathLen, root.MaxPathLenZero)
	}
	if root.KeyUsage != x509.KeyUsageCertSign {
		t.Errorf("root KeyUsage %v, want exactly KeyUsageCertSign", root.KeyUsage)
	}
	if len(root.ExtKeyUsage) != 0 || len(root.UnknownExtKeyUsage) != 0 || hasExt(root, oidExtKeyUsage) {
		t.Error("root carries an extended key usage")
	}
	if len(root.DNSNames)+len(root.IPAddresses) != 0 || hasExt(root, oidSAN) {
		t.Error("root carries subject alternative names")
	}
	if len(root.AuthorityKeyId) != 0 {
		t.Errorf("root AuthorityKeyId %x, want none", root.AuthorityKeyId)
	}
	for _, e := range root.Extensions {
		if e.Id.Equal(asn1.ObjectIdentifier{2, 5, 29, 19}) && !e.Critical {
			t.Error("root basic constraints not critical")
		}
		if e.Id.Equal(asn1.ObjectIdentifier{2, 5, 29, 15}) && !e.Critical {
			t.Error("root key usage not critical")
		}
	}
	spki, _ := x509.MarshalPKIXPublicKey(root.PublicKey)
	sum := sha256.Sum256(spki)
	if want := "local root " + hex.EncodeToString(sum[:8]); root.Subject.CommonName != want {
		t.Errorf("root CommonName %q, want %q", root.Subject.CommonName, want)
	}
	if !slices.Equal(root.Subject.Organization, []string{"myapp"}) {
		t.Errorf("root Organization %v, want [myapp]", root.Subject.Organization)
	}
	if !root.NotBefore.Equal(profileNow.Add(-time.Hour)) || !root.NotAfter.Equal(profileNow.Add(3650*24*time.Hour)) {
		t.Errorf("root validity %v to %v", root.NotBefore, root.NotAfter)
	}
	if root.SerialNumber.Sign() <= 0 || root.SerialNumber.BitLen() > 159 {
		t.Errorf("root serial %v", root.SerialNumber)
	}
}

func TestLeafProfile(t *testing.T) {
	root := mustRoot(t, profileNow)
	leaf := mustLeaf(t, root, profileNow, "https://app.example", "https://192.0.2.7:8443", "https://[2001:db8::1]").cert
	if c := leaf.PublicKey.(*ecdsa.PublicKey).Curve; c != elliptic.P256() {
		t.Errorf("leaf curve %v, want P-256", c.Params().Name)
	}
	if leaf.SignatureAlgorithm != x509.ECDSAWithSHA384 {
		t.Errorf("leaf SignatureAlgorithm %v, want ECDSAWithSHA384", leaf.SignatureAlgorithm)
	}
	if !leaf.BasicConstraintsValid || leaf.IsCA {
		t.Errorf("leaf basic constraints valid=%v ca=%v, want true false", leaf.BasicConstraintsValid, leaf.IsCA)
	}
	if leaf.KeyUsage != x509.KeyUsageDigitalSignature {
		t.Errorf("leaf KeyUsage %v, want exactly KeyUsageDigitalSignature", leaf.KeyUsage)
	}
	if !slices.Equal(leaf.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) {
		t.Errorf("leaf ExtKeyUsage %v, want server auth only", leaf.ExtKeyUsage)
	}
	for _, oid := range []asn1.ObjectIdentifier{oidExtKeyUsage, oidSAN} {
		e, ok := ext(leaf, oid)
		if !ok || e.Critical {
			t.Errorf("leaf extension %v present=%v critical=%v, want present and not critical", oid, ok, e.Critical)
		}
	}
	if leaf.Subject.CommonName != "myapp" {
		t.Errorf("leaf CommonName %q", leaf.Subject.CommonName)
	}
	if !slices.Equal(leaf.DNSNames, []string{"myapp", "localhost", "app.example"}) {
		t.Errorf("leaf DNSNames %v", leaf.DNSNames)
	}
	var ips []string
	for _, ip := range leaf.IPAddresses {
		ips = append(ips, ip.String())
	}
	if !slices.Equal(ips, []string{"127.0.0.1", "::1", "192.0.2.7", "2001:db8::1"}) {
		t.Errorf("leaf IPAddresses %v", ips)
	}
	if !leaf.NotBefore.Equal(profileNow.Add(-time.Hour)) || !leaf.NotAfter.Equal(profileNow.Add(45*24*time.Hour)) {
		t.Errorf("leaf validity %v to %v", leaf.NotBefore, leaf.NotAfter)
	}
	if !bytes.Equal(leaf.AuthorityKeyId, root.cert.SubjectKeyId) {
		t.Errorf("leaf AKID %x, root SKID %x", leaf.AuthorityKeyId, root.cert.SubjectKeyId)
	}
}

// The leaf verifies for every name it carries against the root alone, with
// server authentication required, and for no other name.
func TestLeafVerifies(t *testing.T) {
	root := mustRoot(t, profileNow)
	leaf := mustLeaf(t, root, profileNow, "https://app.example", "https://192.0.2.7").cert
	pool := x509.NewCertPool()
	pool.AddCert(root.cert)
	at := func(when time.Time, name string) error {
		_, err := leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: name, CurrentTime: when})
		return err
	}
	for _, name := range []string{"myapp", "localhost", "app.example", "127.0.0.1", "::1", "192.0.2.7"} {
		if err := at(profileNow, name); err != nil {
			t.Errorf("Verify(%q): %v", name, err)
		}
	}
	for _, name := range []string{"other.example", "192.0.2.8", "myapp.example"} {
		if err := leaf.VerifyHostname(name); err == nil {
			t.Errorf("VerifyHostname(%q) passed, want a refusal", name)
		}
	}
	for when, ok := range map[time.Time]bool{
		leaf.NotBefore:                    true,
		leaf.NotAfter:                     true,
		leaf.NotBefore.Add(-time.Second):  false,
		leaf.NotAfter.Add(time.Second):    false,
		profileNow.Add(-59 * time.Minute): true, // a client clock behind by less than the skew
	} {
		if err := at(when, "myapp"); (err == nil) != ok {
			t.Errorf("Verify at %v: %v, want ok=%v", when, err, ok)
		}
	}
}

// A certificate signed by the leaf does not verify: the leaf is no CA and the
// root's path length is 0.
func TestLeafSignsNothing(t *testing.T) {
	root := mustRoot(t, profileNow)
	leaf := mustLeaf(t, root, profileNow)
	child, err := newLeaf(rand.Reader, profileNow, leaf, "child", mustAuthorities(t))
	if err != nil {
		t.Fatal(err)
	}
	roots, inter := x509.NewCertPool(), x509.NewCertPool()
	roots.AddCert(root.cert)
	inter.AddCert(leaf.cert)
	if _, err := child.cert.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: "child", CurrentTime: profileNow}); err == nil {
		t.Error("a certificate signed by the leaf verified")
	}
}

func mustAuthorities(t *testing.T) *Authorities {
	t.Helper()
	a, _ := NewAuthorities(nil, nil)
	return a
}

// zeroReader returns only zeros.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestCertSerialIsPositiveFromAZeroReader(t *testing.T) {
	root, err := newRoot(zeroReader{}, profileNow, "myapp")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := newLeaf(zeroReader{}, profileNow, root, "myapp", mustAuthorities(t))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]*x509.Certificate{"root": root.cert, "leaf": leaf.cert} {
		if c.SerialNumber.Sign() <= 0 {
			t.Errorf("%s serial %v, want positive", name, c.SerialNumber)
		}
	}
	if _, err := newRoot(io.LimitReader(rand.Reader, 0), profileNow, "myapp"); err == nil {
		t.Error("newRoot with an empty reader succeeded, want the serial draw's error")
	}
}

// Two roots made in one second never share a subject, since each has a fresh
// key and the subject names it.
func TestRootsInOneSecondDiffer(t *testing.T) {
	a, b := mustRoot(t, profileNow), mustRoot(t, profileNow)
	if a.cert.Subject.String() == b.cert.Subject.String() {
		t.Errorf("two roots share the subject %q", a.cert.Subject)
	}
}

// The root's subject key identifier is set by the builder, so the
// x509sha256skid setting that would make Go compute it with SHA-1 changes
// nothing; the leaf has none of its own and names the root's as its authority.
func TestKeyIdentifiersIgnoreGODEBUG(t *testing.T) {
	t.Setenv("GODEBUG", "x509sha256skid=0")
	root := mustRoot(t, profileNow)
	point, err := root.cert.PublicKey.(*ecdsa.PublicKey).Bytes()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(point)
	if !bytes.Equal(root.cert.SubjectKeyId, sum[:20]) {
		t.Errorf("root SKID %x, want %x", root.cert.SubjectKeyId, sum[:20])
	}
	leaf := mustLeaf(t, root, profileNow).cert
	if len(leaf.SubjectKeyId) != 0 {
		t.Errorf("leaf SKID %x, want none", leaf.SubjectKeyId)
	}
	if len(leaf.AuthorityKeyId) == 0 || !bytes.Equal(leaf.AuthorityKeyId, root.cert.SubjectKeyId) {
		t.Errorf("leaf AKID %x, want the root SKID %x", leaf.AuthorityKeyId, root.cert.SubjectKeyId)
	}
}

func TestValidFixedName(t *testing.T) {
	for name, ok := range map[string]bool{
		"myapp":                          true,
		"my-app.local":                   true,
		"MyApp":                          true,
		strings.Repeat("a", 63) + ".b":   false,
		strings.Repeat("a", 60) + ".bcd": true,
		strings.Repeat("a", 61) + ".bcd": false,
		"myapp.":                         false,
		"mÿapp":                          false,
		"my_app":                         false,
		"":                               false,
		"app.123":                        false,
		"-app":                           false,
	} {
		if validFixedName(name) != ok {
			t.Errorf("validFixedName(%q) = %v, want %v", name, !ok, ok)
		}
	}
}

// An IP literal the list admits by itself is not a name the leaf carries.
func TestLeafOmitsAnUnlistedIPLiteral(t *testing.T) {
	leaf := mustLeaf(t, mustRoot(t, profileNow), profileNow, "https://192.0.2.7")
	if leaf.cert.VerifyHostname("192.0.2.8") == nil {
		t.Error("the leaf names an IP literal no entry lists")
	}
	if slices.ContainsFunc(leaf.cert.IPAddresses, func(ip net.IP) bool { return ip.String() == "192.0.2.8" }) {
		t.Error("the leaf carries 192.0.2.8")
	}
}

// A pair encodes as one PEM file, key then certificate, which decodes to the
// same pair, and a fingerprint is the SHA-256 of the DER.
func TestCertPairRoundTrip(t *testing.T) {
	root := mustRoot(t, profileNow)
	b, err := root.encode()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(b, []byte("-----BEGIN PRIVATE KEY-----\n")) || !bytes.Contains(b, []byte("-----BEGIN CERTIFICATE-----\n")) {
		t.Errorf("encoding is not a PRIVATE KEY then a CERTIFICATE block:\n%.80s", b)
	}
	got, err := decodePair(b)
	if err != nil {
		t.Fatal(err)
	}
	if !got.cert.Equal(root.cert) || !got.key.Equal(root.key) {
		t.Error("decoded pair differs from the encoded one")
	}
	other := mustRoot(t, profileNow)
	mixed := append(bytes.Clone(b[:bytes.Index(b, []byte("-----BEGIN CERTIFICATE"))]),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: other.cert.Raw})...)
	if _, err := decodePair(mixed); err == nil {
		t.Error("a key with another root's certificate decoded")
	}
	if fingerprint(root.cert.Raw) != sha256.Sum256(root.cert.Raw) {
		t.Error("fingerprint is not the SHA-256 of the DER")
	}
}

func hasExt(c *x509.Certificate, oid asn1.ObjectIdentifier) bool {
	_, ok := ext(c, oid)
	return ok
}

func ext(c *x509.Certificate, oid asn1.ObjectIdentifier) (e pkix.Extension, ok bool) {
	for _, e := range c.Extensions {
		if e.Id.Equal(oid) {
			return e, true
		}
	}
	return pkix.Extension{}, false
}
