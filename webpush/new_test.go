package webpush_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"math/big"
	"testing"

	"github.com/cplieger/go/webpush"
)

func p256Key(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestNewRefuses(t *testing.T) {
	good := p256Key(t)
	p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	// The generic Params() curve is not elliptic.P256(), whose singleton
	// crypto/ecdh and ecdsa's constant-time code require.
	generic := *good
	generic.Curve = elliptic.P256().Params()
	zero := *good
	zero.D = new(big.Int) //nolint:staticcheck // SA1019: only the deprecated field builds a scalar ECDH refuses.
	const contact = "https://github.com/cplieger/go"
	tests := []struct {
		key     *ecdsa.PrivateKey
		name    string
		contact string
	}{
		{name: "nil key", key: nil, contact: contact},
		{name: "P-384 key", key: p384, contact: contact},
		{name: "generic P-256 params", key: &generic, contact: contact},
		{name: "zero scalar", key: &zero, contact: contact},
		{name: "http contact", key: good, contact: "http://github.com/cplieger/go"},
		{name: "relative contact", key: good, contact: "/cplieger/go"},
		{name: "empty contact", key: good, contact: ""},
		{name: "https without host", key: good, contact: "https:///cplieger"},
		{name: "empty mailto", key: good, contact: "mailto:"},
		{name: "other scheme", key: good, contact: "tel:+15550100"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := webpush.New(webpush.Config{Key: tt.key, Contact: tt.contact})
			if err == nil || s != nil {
				t.Errorf("New = %v, %v; want a nil Sender and an error", s, err)
			}
		})
	}
}

func TestNewAdmits(t *testing.T) {
	for name, contact := range map[string]string{"https": "https://github.com/cplieger/go", "mailto": "mailto:push@example.com"} {
		t.Run(name, func(t *testing.T) {
			if _, err := webpush.New(webpush.Config{Key: p256Key(t), Contact: contact}); err != nil {
				t.Errorf("New: %v", err)
			}
		})
	}
}

func TestPublicKey(t *testing.T) {
	k := p256Key(t)
	s, err := webpush.New(webpush.Config{Key: k, Contact: "mailto:push@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := base64.RawURLEncoding.DecodeString(s.PublicKey())
	if err != nil {
		t.Fatalf("PublicKey() is not unpadded base64url: %v", err)
	}
	want, err := k.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 65 || got[0] != 0x04 || !bytes.Equal(got, want) {
		t.Errorf("PublicKey() decodes to %x, want the uncompressed point %x", got, want)
	}
}
