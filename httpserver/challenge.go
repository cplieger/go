package httpserver

import (
	"net/http"

	"github.com/cplieger/go/core/textsafe"
)

// SetChallenge replaces h's WWW-Authenticate field with one line per
// challenge, in order, so a 401 names how to authenticate (RFC 9110 section
// 11.6.1 requires at least one challenge on a 401). It sets the header only,
// and panics as [textsafe.Challenge.String] does.
func SetChallenge(h http.Header, c textsafe.Challenge, more ...textsafe.Challenge) {
	lines := make([]string, 0, 1+len(more))
	lines = append(lines, c.String())
	for _, m := range more {
		lines = append(lines, m.String())
	}
	h["Www-Authenticate"] = lines
}
