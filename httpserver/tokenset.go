package httpserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"strings"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/textsafe"
)

// MaxTokenBytes bounds a token TokenSet holds or matches. A presented value
// longer than this never matches and is refused before it is hashed.
const MaxTokenBytes = 512

// compareDigest is the comparison Match runs per configured digest; tests
// count its calls to pin that Match never exits early.
var compareDigest = subtle.ConstantTimeCompare

// TokenSet matches a presented credential against several configured tokens
// in constant time and reports which one matched. It is the multi-token form
// of StaticTokenVerifier, for an endpoint whose callers each hold their own
// token. Build it with NewTokenSet. The zero value matches nothing. It is
// safe for concurrent use.
type TokenSet struct {
	digests   [][sha256.Size]byte
	positions []int
}

// TokenSetRefusals holds the positions NewTokenSet refused in tokens,
// ascending and zero-based, never their text, and the instant it ran.
type TokenSetRefusals struct {
	// Since is the instant NewTokenSet ran, in UTC, whole seconds.
	Since time.Time
	// Positions holds positions in tokens.
	Positions []int
}

// NewTokenSet keeps the SHA-256 digest of each token it can match, and Match
// answers that token's index in tokens. It drops, and returns the index of, an
// empty token, one longer than MaxTokenBytes, one with whitespace at an edge
// (dropped, never trimmed), one [textsafe.CheckFieldValue] refuses, and a repeat of an
// earlier token, which would make the index ambiguous. A dropped token refuses
// only its holder. A set left with no token refuses every value.
func NewTokenSet(tokens []masked.Secret) (TokenSet, TokenSetRefusals) {
	refusals := TokenSetRefusals{Since: utcSecond(time.Now())}
	var set TokenSet
	seen := make(map[[sha256.Size]byte]struct{}, len(tokens))
	for i := range tokens {
		token := tokens[i].Reveal()
		d := sha256.Sum256([]byte(token))
		if _, dup := seen[d]; dup || !matchableToken(token) {
			refusals.Positions = append(refusals.Positions, i)
			continue
		}
		seen[d] = struct{}{}
		set.digests = append(set.digests, d)
		set.positions = append(set.positions, i)
	}
	return set, refusals
}

func matchableToken(token string) bool {
	return token != "" && len(token) <= MaxTokenBytes &&
		textsafe.CheckFieldValue(token) == nil && strings.TrimSpace(token) == token
}

// Len reports how many tokens the set holds.
func (s TokenSet) Len() int { return len(s.digests) }

// Match reports the index in NewTokenSet's tokens of the token presented
// equals. A value longer than MaxTokenBytes answers (-1, false) without being
// hashed; any other is hashed once and compared with every kept digest, with
// no early exit, so the time taken depends only on the number of tokens. No
// match, and a TokenSet holding no token, answer (-1, false).
func (s TokenSet) Match(presented string) (index int, ok bool) {
	if len(presented) > MaxTokenBytes || len(s.digests) == 0 {
		return -1, false
	}
	p := sha256.Sum256([]byte(presented))
	found, at := 0, 0
	for i := range s.digests {
		eq := compareDigest(s.digests[i][:], p[:])
		at = subtle.ConstantTimeSelect(eq, s.positions[i], at)
		found |= eq
	}
	if found == 0 {
		return -1, false
	}
	return at, true
}
