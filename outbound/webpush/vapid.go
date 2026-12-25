package webpush

import (
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"time"
)

const (
	// jwtLifetime is the JWT's exp, inside RFC 8292 section 2's 24 hours.
	jwtLifetime = 12 * time.Hour
	jwtReuse    = time.Hour
)

var jwtHeader = base64.RawURLEncoding.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))

type cachedJWT struct {
	signed time.Time
	auth   string // the whole Authorization value
}

type jwtClaims struct {
	Aud string `json:"aud"`
	Sub string `json:"sub"`
	Exp int64  `json:"exp"`
}

// authorization returns the Authorization value for a send to host, the
// lowered push host. One JWT per audience is reused for jwtReuse; signing
// runs under the lock so parallel sends to one audience share one JWT.
func (s *Sender) authorization(host string) (string, error) {
	aud := "https://" + host
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if c, ok := s.jwts[aud]; ok && now.Sub(c.signed) < jwtReuse {
		return c.auth, nil
	}
	auth, err := s.sign(aud, now)
	if err != nil {
		return "", err
	}
	for a, c := range s.jwts {
		if now.Sub(c.signed) >= jwtReuse {
			delete(s.jwts, a)
		}
	}
	s.jwts[aud] = cachedJWT{signed: now, auth: auth}
	return auth, nil
}

func (s *Sender) sign(aud string, now time.Time) (string, error) {
	claims, err := json.Marshal(jwtClaims{Aud: aud, Sub: s.contact, Exp: now.Add(jwtLifetime).Unix()})
	if err != nil {
		return "", err
	}
	signed := jwtHeader + "." + base64.RawURLEncoding.EncodeToString(claims)
	h := sha256.Sum256([]byte(signed))
	r, ss, err := ecdsa.Sign(rand.Reader, s.key, h[:])
	if err != nil {
		return "", err
	}
	// RFC 7518 section 3.4: ES256 is R||S, 32 bytes each with leading
	// zeros kept; push services refuse SignASN1's DER form.
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	ss.FillBytes(sig[32:])
	return "vapid t=" + signed + "." + base64.RawURLEncoding.EncodeToString(sig) + ", k=" + s.public, nil
}
