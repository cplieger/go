package sealed

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// Label names a key derived for one use outside this package's values, by
// Derive or MAC: any bytes, compared exactly. Declare each label once, in
// the package that uses it, under that package's path.
type Label string

// use is one row of the derivation table in docs/format.md.
type use uint8

const (
	useKeyID use = iota
	useExpiring
	useAtRest
	useDerived
	useMAC
)

// infoWords are the fixed words of each use's HKDF info. No word holds a
// NUL and no two are equal, so info is injective, which the separation of
// RFC 5869 §3.2 needs. The v1 words change only with the value format; the
// other three never, because an app records what they derive.
var infoWords = [...]string{
	useKeyID:    "sealed/key-id",
	useExpiring: "sealed/v1/expiring",
	useAtRest:   "sealed/v1/at-rest",
	useDerived:  "sealed/subkey",
	useMAC:      "sealed/mac",
}

const (
	// keyLen is the length of a ring key and of every key derived from one:
	// AES-256's K_LEN (RFC 5116 §5.2), a Derive key and an HMAC-SHA256 key.
	keyLen = 32
	// idLen is the length of a key id before hex.
	idLen = 16
)

// info returns the HKDF info of u for the caller's purpose or label s: the
// key id's word alone, and every other use's word, a NUL, then s, so the
// text before the first NUL names the use and the rest is exactly s.
func info(u use, s string) string {
	if u == useKeyID {
		return infoWords[useKeyID]
	}
	return infoWords[u] + "\x00" + s
}

// derive returns n bytes of HKDF-SHA256 (RFC 5869 §2) of key under info,
// with the empty salt, which §2.2 reads as HashLen zero bytes.
func derive(key []byte, info string, n int) ([]byte, error) {
	return hkdf.Key(sha256.New, key, nil, info, n)
}

// derivedKey returns the key of use u for the purpose or label s.
func derivedKey(key []byte, u use, s string) ([keyLen]byte, error) {
	b, err := derive(key, info(u, s), keyLen)
	if err != nil {
		return [keyLen]byte{}, err
	}
	return [keyLen]byte(b), nil
}

// keyID returns key's id, its idLen key-id bytes in lowercase hex.
func keyID(key []byte) (string, error) {
	b, err := derive(key, info(useKeyID, ""), idLen)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Derive returns a Sealer over the key derived from s's current key for
// label, which follows s: it holds no key while s holds none, takes s's new
// key at its next call, and holds none once s's KeyFile closes. It holds no
// previous key and no ttl bound, so put on it only values a rotation may
// invalidate, such as cursors and handles, and keep values a store holds on
// s. RunRotateKey runs with the app stopped, so RetireKey rebuilds nothing
// derived. Derive of a nil or zero Sealer never holds a key.
func (s *Sealer) Derive(label Label) *Sealer {
	if s == nil || s.src == nil {
		return &Sealer{}
	}
	return &Sealer{src: &keySource{parent: s.src, label: label}}
}

// MAC returns the HMAC-SHA256 tag of msg under a key derived from the
// current key for label, with that key's id, for VerifyMAC. Neither is
// secret. It answers ErrNoKey from a Sealer holding none.
func (s *Sealer) MAC(label Label, msg []byte) (keyID string, tag []byte, err error) {
	r := s.load()
	if r == nil {
		return "", nil, ErrNoKey
	}
	tag, err = mac(r.keys[0], label, msg)
	if err != nil {
		return "", nil, err
	}
	return r.keys[0].id, tag, nil
}

// VerifyMAC returns nil when tag is MAC's tag of msg for label under the key
// keyID names, and current, false when that key is the previous one. It
// answers ErrInvalid when s holds no key with that id or the tag differs,
// compared in constant time, and ErrNoKey from a Sealer holding none;
// current is false whenever err is non-nil.
func (s *Sealer) VerifyMAC(label Label, msg []byte, keyID string, tag []byte) (current bool, err error) {
	r := s.load()
	if r == nil {
		return false, ErrNoKey
	}
	k, current, ok := r.byID(keyID)
	if !ok || len(tag) != sha256.Size {
		return false, ErrInvalid
	}
	want, err := mac(k, label, msg)
	if err != nil {
		return false, err
	}
	if !hmac.Equal(tag, want) {
		return false, ErrInvalid
	}
	return current, nil
}

// mac returns the HMAC-SHA256 (RFC 2104 §2) of msg under k's MAC key for
// label.
func mac(k ringKey, label Label, msg []byte) ([]byte, error) {
	key, err := derivedKey(k.bytes(), useMAC, string(label))
	if err != nil {
		return nil, fmt.Errorf("sealed: %w", err)
	}
	h := hmac.New(sha256.New, key[:])
	h.Write(msg)
	return h.Sum(nil), nil
}
