package httpserver

import (
	"crypto/sha256"
	"crypto/subtle"

	"github.com/cplieger/go/core/masked"
)

// StaticTokenVerifier checks a presented credential in constant time against
// the single operator-configured secret guarding an endpoint, such as an API
// key or a bearer token. Build it once with NewStaticTokenVerifier. Both sides
// are compared as SHA-256 digests, so no timing depends on the secret's length
// or content (CWE-208). The zero value fails closed. Per-user credentials
// belong to github.com/cplieger/access.
type StaticTokenVerifier struct {
	digest [sha256.Size]byte
	set    bool
}

// NewStaticTokenVerifier builds a verifier for the configured secret. An empty
// secret yields the zero verifier, which refuses every value, the empty string
// included: compared as digests, an unset secret would otherwise admit a
// client presenting nothing. Skip the gate explicitly for an open endpoint.
func NewStaticTokenVerifier(configured masked.Secret) StaticTokenVerifier {
	if configured.IsZero() {
		return StaticTokenVerifier{}
	}
	return StaticTokenVerifier{digest: sha256.Sum256([]byte(configured.Reveal())), set: true}
}

// Verify reports whether presented matches the configured secret. It is safe
// for concurrent use.
func (v StaticTokenVerifier) Verify(presented string) bool {
	if !v.set {
		return false
	}
	p := sha256.Sum256([]byte(presented))
	return subtle.ConstantTimeCompare(v.digest[:], p[:]) == 1
}
