// Package sealed encrypts what an app stores and must not be read by who has
// only the stored file: passwords for other services, second factors, tokens.
//
// The key lies in a file of its own, the [KeyFile]; whoever has a copy of the
// data without it can read none of the values. A value opens only for the
// [Purpose] it was sealed for, so nobody who can write to the data can put
// one field's value into another.
//
// The formats of the key file and of the values, with the test vectors, are
// in docs/format.md and never change; a new one would get a new number.
package sealed

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"slices"
	"sync/atomic"

	"github.com/cplieger/go/core/masked"
)

// MaxPayload is the longest payload Seal takes, 64 KiB.
const MaxPayload = 64 << 10

var (
	// ErrInvalid is a value that does not open: changed, sealed for another
	// purpose, or with a key that is not here. Never take it for an empty
	// value.
	ErrInvalid = errors.New("sealed: the value does not open")
	// ErrTooLarge is a payload of more than MaxPayload bytes.
	ErrTooLarge = errors.New("sealed: the payload is too large")

	errNoKey = errors.New("sealed: a Sealer without a key")
)

// Purpose is what a value is for, such as "settings/smtp.password". It is not
// written into the value. Two different things must never have the same one:
// join variable parts so that no two lists of parts look alike.
type Purpose string

// Sealer seals and opens values. It comes from a [KeyFile] or [NewEphemeral]
// and is safe for concurrent use. No printer shows its keys.
type Sealer struct {
	keys *atomic.Pointer[[]key] // the first one seals, all of them open
}

// key is one key and its number.
type key struct {
	secret masked.Secret
	id     string
}

const (
	keyLen   = 32 // of a key, and of the AES-256 key made from it for a purpose
	idLen    = 16
	version  = 0x01 // a value's first byte, and what GCM authenticates beside it
	overhead = 1 + 12 + 16
)

// b64 refuses a value whose last bits are not zero, so a value has one form.
var b64 = base64.RawURLEncoding.Strict()

// NewEphemeral returns a Sealer with a key that ends with the process, for
// tests and for an app that stores nothing.
func NewEphemeral() *Sealer { return newSealer(newKey()) }

// ID is the number of the key that seals. It tells nothing about the key, only
// that two with the same number are the same. A data file that carries it can
// tell a foreign key from a damaged value: see Has.
func (s *Sealer) ID() string { return s.ring()[0].id }

// Has reports whether s opens what the key with this number sealed. While the
// key is being changed there are two, and a data file may carry either.
func (s *Sealer) Has(id string) bool {
	return slices.ContainsFunc(s.ring(), func(k key) bool { return k.id == id })
}

func newSealer(keys ...key) *Sealer {
	s := &Sealer{keys: new(atomic.Pointer[[]key])}
	s.set(keys...)
	return s
}

// set gives s other keys. Who reads the old ones goes on with those.
func (s *Sealer) set(keys ...key) {
	own := slices.Clone(keys)
	s.keys.Store(&own)
}

func newKey() key {
	var b [keyLen]byte
	rand.Read(b[:]) // it never fails: it ends the process instead
	return keyOf(b[:])
}

// keyOf gives a key its number, which is derived from it and says nothing
// about it.
func keyOf(b []byte) key {
	return key{secret: masked.NewSecret(string(b)), id: hex.EncodeToString(derive(b, "sealed/key-id", idLen))}
}

// derive is HKDF-SHA256 without salt.
func derive(secret []byte, info string, n int) []byte {
	b, err := hkdf.Key(sha256.New, secret, nil, info, n)
	if err != nil {
		panic(err) // only for more than 8 KiB, or a key of less than 14 bytes
	}
	return b
}

// aead is AES-256-GCM with the key for p. It draws a random nonce for each
// value and writes it in front, which is safe for 2^32 values of one purpose.
func (k key) aead(p Purpose) (cipher.AEAD, error) {
	block, err := aes.NewCipher(derive([]byte(k.secret.Reveal()), "sealed/v1/at-rest\x00"+string(p), keyLen))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (s *Sealer) ring() []key {
	if s == nil || s.keys == nil {
		return nil
	}
	return *s.keys.Load()
}

// Seal returns payload as a text only Open with the same purpose reads.
func (s *Sealer) Seal(p Purpose, payload []byte) (string, error) {
	if len(payload) > MaxPayload {
		return "", ErrTooLarge
	}
	keys := s.ring()
	if len(keys) == 0 {
		return "", errNoKey
	}
	gcm, err := keys[0].aead(p)
	if err != nil {
		return "", err
	}
	out := make([]byte, 1, overhead+len(payload))
	out[0] = version
	return b64.EncodeToString(gcm.Seal(out, nil, payload, []byte{version})), nil //nolint:gosec // G407: this cipher draws the nonce itself
}

// Open returns the payload of a value Seal made for p, or ErrInvalid.
func (s *Sealer) Open(p Purpose, value string) ([]byte, error) {
	keys := s.ring()
	if len(keys) == 0 {
		return nil, errNoKey
	}
	if len(value) > b64.EncodedLen(overhead+MaxPayload) {
		return nil, ErrInvalid
	}
	raw, err := b64.DecodeString(value)
	// The decoder skips line ends, so a value with one is not of its length.
	if err != nil || b64.EncodedLen(len(raw)) != len(value) || len(raw) < overhead || raw[0] != version {
		return nil, ErrInvalid
	}
	for _, k := range keys {
		gcm, err := k.aead(p)
		if err != nil {
			return nil, err
		}
		if payload, err := gcm.Open(nil, nil, raw[1:], []byte{version}); err == nil {
			return payload, nil
		}
	}
	return nil, ErrInvalid
}
