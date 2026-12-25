package webpush

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
)

const (
	// recordSize is RFC 8188's rs. One record holds the top size class
	// plus the AEAD tag, so a message is always a single record.
	recordSize = 4096
	saltLen    = 16
	keyLen     = 65 // an uncompressed P-256 point
	// headerLen is RFC 8188 section 2.1's header: salt, rs, idlen, keyid.
	headerLen = saltLen + 4 + 1 + keyLen
	tagLen    = 16
)

// padClasses are the padded plaintext sizes. A body is at most headerLen
// + 2,560 + tagLen bytes, under the 2,744 that Mozilla's FCM bridge for
// Firefox on Android accepts (autopush-rs HTTP API).
var padClasses = [...]int{1024, 2048, 2560}

// pad returns payload, RFC 8291's 0x02 delimiter, then zeros up to the
// smallest class that holds them. The caller has checked len(payload) <=
// MaxPayload.
func pad(payload []byte) []byte {
	size := padClasses[len(padClasses)-1]
	for _, c := range padClasses {
		if len(payload) < c {
			size = c
			break
		}
	}
	out := make([]byte, size)
	copy(out, payload)
	out[len(payload)] = 0x02
	return out
}

// encrypt is RFC 8291 section 3.4: the plaintext as one aes128gcm record
// for the browser key ua, from the ephemeral sender key eph, with the
// header's keyid set to eph's public point.
func encrypt(ua *ecdh.PublicKey, auth []byte, eph *ecdh.PrivateKey, salt, plaintext []byte) ([]byte, error) {
	secret, err := eph.ECDH(ua)
	if err != nil {
		return nil, err
	}
	as := eph.PublicKey().Bytes()
	info := make([]byte, 0, len("WebPush: info\x00")+2*keyLen)
	info = append(info, "WebPush: info\x00"...)
	info = append(info, ua.Bytes()...)
	info = append(info, as...)
	ikm, err := hkdf.Key(sha256.New, secret, auth, string(info), 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	body := make([]byte, headerLen, headerLen+MaxPayload+1+tagLen) // room for the longest
	copy(body, salt)
	binary.BigEndian.PutUint32(body[saltLen:], recordSize)
	body[saltLen+4] = keyLen
	copy(body[saltLen+5:], as)
	return gcm.Seal(body, nonce, plaintext, nil), nil
}

// seal pads and encrypts payload for t with a fresh ephemeral key and salt.
func (s *Sender) seal(t target, payload []byte) ([]byte, error) {
	eph, err := s.newKey()
	if err != nil {
		return nil, err
	}
	salt := make([]byte, saltLen)
	if err := s.newSalt(salt); err != nil {
		return nil, err
	}
	return encrypt(t.ua, t.auth, eph, salt, pad(payload))
}

// gcmAvailable probes AES-GCM with a caller nonce, which RFC 8188 derives
// and FIPS 140-only mode refuses (crypto/cipher NewGCM).
func gcmAvailable() bool {
	block, err := aes.NewCipher(make([]byte, 16))
	if err != nil {
		return false
	}
	_, err = cipher.NewGCM(block)
	return err == nil
}

// generateKey and readSalt are the Sender's default newKey and newSalt.
// Since Go 1.26 GenerateKey ignores its reader, so a test fixes the key by
// replacing newKey, never by passing a reader.
func generateKey() (*ecdh.PrivateKey, error) { return ecdh.P256().GenerateKey(rand.Reader) }

func readSalt(b []byte) error {
	_, err := rand.Read(b)
	return err
}
