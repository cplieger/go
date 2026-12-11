package webpush

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"testing"
)

var b64 = base64.RawURLEncoding

func mustDecode(t *testing.T, s string) []byte {
	t.Helper()
	b, err := b64.DecodeString(s)
	if err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}
	return b
}

// RFC 8291 section 5's published example. The private keys are RFC test
// vectors, not secrets.
const (
	rfc8291Body       = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
	rfc8291Auth       = "BTBZMqHH6r4Tts7J_aSIgg"                      // gitleaks:allow
	rfc8291Receiver   = "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94" // gitleaks:allow
	rfc8291Sender     = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw" // gitleaks:allow
	rfc8291Plaintext  = "When I grow up, I want to be a watermelon"
	rfc8188Body31     = "I1BsxtFttlv3u_Oo94xnmwAAEAAA-NAVub2qFgBEuQKRapoZu-IxkIva3MEB1PD-ly8Thjg"
	rfc8188Key31      = "yqdlZ-tYemfogSmv7Ws5PQ" // gitleaks:allow
	rfc8188Body32     = "uNCkWiNYzKTnBN9ji3-qWAAAABkCYTHOG8chz_gnvgOqdGYovxyjuqRyJFjEDyoF1Fvkj6hQPdPHI51OEUKEpgz3SsLWIqS_uA"
	rfc8188Key32      = "BO3ZVPxUlnLORbVGMpbT1Q" // gitleaks:allow
	rfc8188Plaintext1 = "I am the walrus"
)

func TestRFC8291Decrypt(t *testing.T) {
	body := mustDecode(t, rfc8291Body)
	auth := mustDecode(t, rfc8291Auth)
	recv, err := ecdh.P256().NewPrivateKey(mustDecode(t, rfc8291Receiver))
	if err != nil {
		t.Fatalf("receiver key: %v", err)
	}
	pt := decryptRecord(t, body, auth, recv)
	want := append([]byte(rfc8291Plaintext), 0x02)
	if !bytes.Equal(pt, want) {
		t.Fatalf("plaintext = %q, want %q", pt, want)
	}
}

func TestRFC8291Encrypt(t *testing.T) {
	body := mustDecode(t, rfc8291Body)
	auth := mustDecode(t, rfc8291Auth)
	recv, err := ecdh.P256().NewPrivateKey(mustDecode(t, rfc8291Receiver))
	if err != nil {
		t.Fatalf("receiver key: %v", err)
	}
	eph, err := ecdh.P256().NewPrivateKey(mustDecode(t, rfc8291Sender))
	if err != nil {
		t.Fatalf("sender key: %v", err)
	}
	salt := body[:saltLen]
	plaintext := append([]byte(rfc8291Plaintext), 0x02)
	got, err := encrypt(recv.PublicKey(), auth, eph, salt, plaintext)
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("encrypt produced %d bytes, want the published %d", len(got), len(body))
	}
}

func TestRFC8188Record(t *testing.T) {
	body := mustDecode(t, rfc8188Body31)
	// Section 3.1's text says 54 octets; the published base64 decodes to 53
	// (21-byte header, 1-byte plaintext loss to the single record form plus
	// its 16-byte tag). Pin the bytes, not the prose count (R8).
	if len(body) != 53 {
		t.Fatalf("body = %d bytes, want 53", len(body))
	}
	prk, err := hkdf.Extract(sha256.New, mustDecode(t, rfc8188Key31), body[:saltLen])
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	pt := openAES128GCM(t, prk, body)
	want := append([]byte(rfc8188Plaintext1), 0x02)
	if !bytes.Equal(pt, want) {
		t.Fatalf("plaintext = %q, want %q", pt, want)
	}
}

func TestRFC8188MultiRecord(t *testing.T) {
	// Section 3.2 splits "I am the walrus" across two records. webpush
	// always sends a single record; this loop confirms the header fields
	// and the per-record nonce the format defines.
	body := mustDecode(t, rfc8188Body32)
	rs := int(body[saltLen])<<24 | int(body[saltLen+1])<<16 | int(body[saltLen+2])<<8 | int(body[saltLen+3])
	idlen := int(body[saltLen+4])
	keyid := body[saltLen+5 : saltLen+5+idlen]
	if rs != 25 {
		t.Errorf("rs = %d, want 25", rs)
	}
	if string(keyid) != "a1" {
		t.Errorf("keyid = %q, want %q", keyid, "a1")
	}
	prk, err := hkdf.Extract(sha256.New, mustDecode(t, rfc8188Key32), body[:saltLen])
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		t.Fatalf("cek: %v", err)
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		t.Fatalf("nonce: %v", err)
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		t.Fatalf("aes: %v", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatalf("gcm: %v", err)
	}
	var got []byte
	recs := body[saltLen+5+idlen:]
	for seq := 0; len(recs) > 0; seq++ {
		end := min(rs, len(recs))
		n := append([]byte(nil), nonce...)
		n[11] ^= byte(seq)
		pt, err := gcm.Open(nil, n, recs[:end], nil)
		if err != nil {
			t.Fatalf("record %d: %v", seq, err)
		}
		got = append(got, pt...)
		recs = recs[end:]
	}
	// Each record carries a 1-byte padding delimiter (0x01 for a non-last,
	// 0x02 for the last), so strip the last byte of each decrypted record.
	want := []byte("I am th\x01\x00e walrus\x02")
	if !bytes.Equal(got, want) {
		t.Fatalf("records = %q, want %q", got, want)
	}
}

func TestPad(t *testing.T) {
	tests := []struct {
		in, want int
	}{
		{0, 1024},
		{1023, 1024},
		{1024, 2048},
		{2047, 2048},
		{2048, 2560},
		{2559, 2560},
	}
	for _, tt := range tests {
		got := pad(make([]byte, tt.in))
		if len(got) != tt.want {
			t.Errorf("pad(%d) = %d bytes, want %d", tt.in, len(got), tt.want)
		}
		if got[tt.in] != 0x02 {
			t.Errorf("pad(%d) delimiter = %#x, want 0x02", tt.in, got[tt.in])
		}
	}
}

func TestBodyFitsBridge(t *testing.T) {
	// Mozilla's FCM bridge accepts at most 2,744 bytes (R12).
	if got := headerLen + padClasses[len(padClasses)-1] + tagLen; got > 2744 {
		t.Fatalf("top-class body = %d bytes, over the 2,744 bridge limit", got)
	}
}

// decryptRecord runs RFC 8291 section 3.4's receiver side on one record.
func decryptRecord(t *testing.T, body, auth []byte, recv *ecdh.PrivateKey) []byte {
	t.Helper()
	keyid := body[saltLen+5 : headerLen]
	as, err := ecdh.P256().NewPublicKey(keyid)
	if err != nil {
		t.Fatalf("keyid: %v", err)
	}
	secret, err := recv.ECDH(as)
	if err != nil {
		t.Fatalf("ecdh: %v", err)
	}
	info := append([]byte("WebPush: info\x00"), recv.PublicKey().Bytes()...)
	info = append(info, keyid...)
	ikm, err := hkdf.Key(sha256.New, secret, auth, string(info), 32)
	if err != nil {
		t.Fatalf("ikm: %v", err)
	}
	prk, err := hkdf.Extract(sha256.New, ikm, body[:saltLen])
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	return openAES128GCM(t, prk, body)
}

func openAES128GCM(t *testing.T, prk, body []byte) []byte {
	t.Helper()
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		t.Fatalf("cek: %v", err)
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		t.Fatalf("nonce: %v", err)
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		t.Fatalf("aes: %v", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatalf("gcm: %v", err)
	}
	idlen := int(body[saltLen+4])
	pt, err := gcm.Open(nil, nonce, body[saltLen+5+idlen:], nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return pt
}
