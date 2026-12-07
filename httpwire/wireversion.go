package httpwire

import (
	"crypto/sha256"
	"encoding/hex"
)

// WireVersion answers the wire version of a committed document: the first
// 16 lowercase hex characters of the SHA-256 of its bytes, so any edit to
// them, a description's or the layout's included, moves it.
func WireVersion(doc []byte) string {
	sum := sha256.Sum256(doc)
	return hex.EncodeToString(sum[:8])
}
