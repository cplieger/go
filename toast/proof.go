package toast

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"

	"github.com/cplieger/go/toast/internal/store"
)

// Proof is a parsed Installation-Proof value: the installation id as 32
// lowercase hex characters and the 32-byte proof.
type Proof struct {
	Installation string
	Secret       [32]byte
}

// The Installation-Proof shape: "<32 hex>.<43 base64url>".
const (
	installationIDLen = 32
	proofSecretLen    = 43
	proofLen          = installationIDLen + 1 + proofSecretLen
)

// proofPurpose leads every proof hash, so the hash serves no other use.
const proofPurpose = "toast/installation-proof"

var proofEncoding = base64.RawURLEncoding.Strict()

// ParseProof parses "<32 hex>.<43 base64url>", 76 bytes in all. It answers
// ErrProofShape for any other value and never echoes it; an HTTP layer answers
// that as installation_proof_invalid, with no field.
func ParseProof(header string) (Proof, error) {
	if len(header) != proofLen || header[installationIDLen] != '.' || !lowerHex(header[:installationIDLen]) {
		return Proof{}, ErrProofShape
	}
	var p Proof
	n, err := proofEncoding.Decode(p.Secret[:], []byte(header[installationIDLen+1:]))
	if err != nil || n != len(p.Secret) {
		return Proof{}, ErrProofShape
	}
	p.Installation = header[:installationIDLen]
	return p, nil
}

// header answers p in its Installation-Proof form.
func (p *Proof) header() string {
	return p.Installation + "." + proofEncoding.EncodeToString(p.Secret[:])
}

func lowerHex(s string) bool {
	for i := range len(s) {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// newProof answers a new installation id, 16 random bytes as lowercase
// hex, with a new 32-byte proof.
func newProof() (Proof, error) {
	var id [16]byte
	var p Proof
	if _, err := rand.Read(id[:]); err != nil {
		return Proof{}, err
	}
	if _, err := rand.Read(p.Secret[:]); err != nil {
		return Proof{}, err
	}
	p.Installation = hex.EncodeToString(id[:])
	return p, nil
}

// proofHash is what an installation row keeps: SHA-256 over the purpose,
// the length-prefixed installation id and the proof, under no key, since a
// 256-bit random proof leaves nothing for a key to protect. The id's length
// is its fixed 32, which proves checks before it hashes.
func proofHash(p *Proof) [32]byte {
	h := sha256.New()
	h.Write([]byte(proofPurpose))
	h.Write(binary.BigEndian.AppendUint32(nil, installationIDLen))
	h.Write([]byte(p.Installation))
	h.Write(p.Secret[:])
	var sum [32]byte
	h.Sum(sum[:0])
	return sum
}

// proves reports whether p is the proof row's hash was made from.
func (p *Proof) proves(row *store.Installation) bool {
	if len(p.Installation) != installationIDLen || p.Installation != row.ID {
		return false
	}
	sum := proofHash(p)
	return subtle.ConstantTimeCompare(sum[:], row.ProofHash[:]) == 1
}
