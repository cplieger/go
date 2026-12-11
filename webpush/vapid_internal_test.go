package webpush

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"
)

const testContact = "https://github.com/cplieger/go"

func testKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// testSender returns a Sender whose clock reads *clock.
func testSender(t *testing.T, clock *time.Time) *Sender {
	t.Helper()
	s, err := New(Config{Key: testKey(t), Contact: testContact})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return *clock }
	return s
}

func testKeys(t *testing.T) (p256dh, auth string) {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return b64.EncodeToString(k.PublicKey().Bytes()), b64.EncodeToString(make([]byte, 16))
}

// splitAuth parses "vapid t=<jwt>, k=<key>" into the JWT's three segments
// and k.
func splitAuth(t *testing.T, auth string) (parts []string, k string) {
	t.Helper()
	jwt, k, ok := strings.Cut(strings.TrimPrefix(auth, "vapid t="), ", k=")
	if !ok || !strings.HasPrefix(auth, "vapid t=") {
		t.Fatalf("Authorization = %q, want vapid t=<jwt>, k=<key>", auth)
	}
	parts = strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT has %d segments, want 3", len(parts))
	}
	return parts, k
}

func TestJWTSignature(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := testSender(t, &now)
	auth, err := s.authorization("fcm.googleapis.com")
	if err != nil {
		t.Fatal(err)
	}
	parts, k := splitAuth(t, auth)
	if k != s.PublicKey() {
		t.Errorf("k = %q, want PublicKey() %q", k, s.PublicKey())
	}
	if h := string(mustDecode(t, parts[0])); h != `{"typ":"JWT","alg":"ES256"}` {
		t.Errorf("header = %s", h)
	}
	sig := mustDecode(t, parts[2])
	if len(sig) != 64 {
		t.Fatalf("signature is %d bytes, want RFC 7518's 64-byte R||S", len(sig))
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), mustDecode(t, s.PublicKey()))
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, ss := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, h[:], r, ss) {
		t.Error("signature does not verify against PublicKey()")
	}
}

func claimsOf(t *testing.T, auth string) jwtClaims {
	t.Helper()
	parts, _ := splitAuth(t, auth)
	var c jwtClaims
	if err := json.Unmarshal(mustDecode(t, parts[1]), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestJWTClaims(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := testSender(t, &now)
	p, a := testKeys(t)
	tg, e := checkSubscription(Subscription{Endpoint: "https://FCM.GoogleAPIs.com/fcm/send/x", P256dh: p, Auth: a})
	if e != nil {
		t.Fatal(e)
	}
	auth, err := s.authorization(tg.host)
	if err != nil {
		t.Fatal(err)
	}
	c := claimsOf(t, auth)
	if c.Aud != "https://fcm.googleapis.com" {
		t.Errorf("aud = %q, want the lowered origin", c.Aud)
	}
	if want := now.Add(12 * time.Hour).Unix(); c.Exp != want {
		t.Errorf("exp = %d, want %d (12 h ahead)", c.Exp, want)
	}
	if c.Sub != testContact {
		t.Errorf("sub = %q, want %q", c.Sub, testContact)
	}
}

func TestJWTCache(t *testing.T) {
	start := time.Unix(1_800_000_000, 0)
	now := start
	s := testSender(t, &now)
	get := func(host string) string {
		t.Helper()
		auth, err := s.authorization(host)
		if err != nil {
			t.Fatal(err)
		}
		return auth
	}
	first := get("fcm.googleapis.com")
	now = start.Add(time.Hour - time.Second)
	if got := get("fcm.googleapis.com"); got != first {
		t.Error("a JWT younger than 1 h was signed again")
	}
	other := get("web.push.apple.com")
	if other == first || claimsOf(t, other).Aud != "https://web.push.apple.com" {
		t.Error("a second audience did not get its own JWT")
	}
	now = start.Add(time.Hour)
	renewed := get("fcm.googleapis.com")
	if renewed == first {
		t.Error("a JWT 1 h old was reused")
	}
	if c := claimsOf(t, renewed); c.Exp != now.Add(12*time.Hour).Unix() {
		t.Errorf("renewed exp = %d, want 12 h after the renewal", c.Exp)
	}
	now = start.Add(2*time.Hour - time.Second)
	get("updates.push.services.mozilla.com")
	if _, ok := s.jwts["https://web.push.apple.com"]; ok {
		t.Error("an entry older than 1 h was kept after a new one was written")
	}
	if len(s.jwts) != 2 {
		t.Errorf("cache holds %d entries, want 2", len(s.jwts))
	}
}
