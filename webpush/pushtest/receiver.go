package pushtest

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/cplieger/go/core/urlform"
)

// maxBody is over any body webpush sends, so a larger one fails to decrypt.
const maxBody = 8192

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	rec := s.receive(r)
	s.mu.Lock()
	s.reqs = append(s.reqs, rec)
	a, mode := s.ans, s.mode
	s.mu.Unlock()
	if mode == ModeNeverAnswer {
		select {
		case <-r.Context().Done():
		case <-s.done:
		}
		return
	}
	if rec.Err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if a.RetryAfter != "" {
		w.Header().Set("Retry-After", a.RetryAfter)
	}
	if a.Location != "" {
		w.Header().Set("Location", a.Location)
	}
	if a.Status == 0 {
		a.Status = http.StatusCreated
	}
	w.WriteHeader(a.Status)
}

func (s *Server) receive(r *http.Request) Request {
	rec := Request{Header: r.Header.Clone(), Host: r.Host, URI: r.RequestURI}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		rec.Err = err
		return rec
	}
	rec.Payload, rec.PaddedLen, rec.Err = s.decrypt(body)
	if rec.Err != nil {
		return rec
	}
	rec.Claims, rec.Err = verifyVAPID(r.Header.Get("Authorization"))
	if rec.Err != nil {
		return rec
	}
	rec.Err = checkClaims(rec.Claims, r.Host, time.Now())
	return rec
}

// decrypt is RFC 8291 section 3.4 from the browser's side, over RFC
// 8188's header: one record, a 65-byte keyid, the 0x02 delimiter.
func (s *Server) decrypt(body []byte) (payload []byte, padded int, err error) {
	const header = 16 + 4 + 1 + 65
	if len(body) < header || body[20] != 65 {
		return nil, 0, errors.New("pushtest: header is not salt, rs, idlen 65 and keyid")
	}
	salt, rs, ct := body[:16], binary.BigEndian.Uint32(body[16:20]), body[header:]
	if uint64(len(ct)) > uint64(rs) {
		return nil, 0, errors.New("pushtest: body is more than one record")
	}
	as, err := ecdh.P256().NewPublicKey(body[21:header])
	if err != nil {
		return nil, 0, err
	}
	secret, err := s.ua.ECDH(as)
	if err != nil {
		return nil, 0, err
	}
	info := "WebPush: info\x00" + string(s.ua.PublicKey().Bytes()) + string(as.Bytes())
	cek, nonce, err := deriveKeys(secret, s.auth, salt, info)
	if err != nil {
		return nil, 0, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, 0, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, 0, err
	}
	pt, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, 0, err
	}
	// RFC 8188 section 2: the last record ends with 0x02 then zeros.
	end := len(pt) - 1
	for end >= 0 && pt[end] == 0 {
		end--
	}
	if end < 0 || pt[end] != 0x02 {
		return nil, 0, errors.New("pushtest: no 0x02 padding delimiter")
	}
	return pt[:end], len(pt), nil
}

// deriveKeys is RFC 8291 section 3.4's IKM, then RFC 8188 section 2.2's
// content key and nonce.
func deriveKeys(secret, auth, salt []byte, info string) (cek, nonce []byte, err error) {
	ikm, err := hkdf.Key(sha256.New, secret, auth, info, 32)
	if err != nil {
		return nil, nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, nil, err
	}
	if cek, err = hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16); err != nil {
		return nil, nil, err
	}
	nonce, err = hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	return cek, nonce, err
}

// verifyVAPID checks an RFC 8292 Authorization value's signature against
// its k and returns the claims. It does not check exp, so RFC 8292
// section 2.4's expired example verifies.
func verifyVAPID(auth string) (Claims, error) {
	params, ok := strings.CutPrefix(auth, "vapid ")
	if !ok {
		return Claims{}, errors.New("pushtest: Authorization is not the vapid scheme")
	}
	var tok, k string
	for p := range strings.SplitSeq(params, ",") {
		name, v, _ := strings.Cut(strings.TrimSpace(p), "=")
		switch name {
		case "t":
			tok = v
		case "k":
			k = v
		}
	}
	kb, err := base64.RawURLEncoding.DecodeString(k)
	if err != nil {
		return Claims{}, err
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), kb)
	if err != nil {
		return Claims{}, err
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return Claims{}, errors.New("pushtest: JWT does not have three segments")
	}
	var hdr struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
	}
	if decodeJSON(parts[0], &hdr) != nil || hdr.Alg != "ES256" || hdr.Typ != "JWT" {
		return Claims{}, errors.New("pushtest: JWT header is not typ JWT, alg ES256")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return Claims{}, errors.New("pushtest: signature is not a 64-byte R||S")
	}
	h := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return Claims{}, errors.New("pushtest: signature does not verify against k")
	}
	var c Claims
	if err := decodeJSON(parts[1], &c); err != nil {
		return Claims{}, err
	}
	return c, nil
}

// checkClaims is RFC 8292 section 2: aud is the endpoint's origin and exp
// is ahead, by at most 24 hours.
func checkClaims(c Claims, host string, now time.Time) error {
	if c.Aud != "https://"+urlform.FoldHostASCII(host) {
		return errors.New("pushtest: aud is not the endpoint's origin")
	}
	if exp := time.Unix(c.Exp, 0); !exp.After(now) || exp.After(now.Add(24*time.Hour)) {
		return errors.New("pushtest: exp is not ahead by at most 24 hours")
	}
	return nil
}

func decodeJSON(seg string, v any) error {
	b, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}
