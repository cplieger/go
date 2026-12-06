// Package cond holds httpserver/v2's If-Match and If-None-Match matchers,
// copied from its next tag until httpwire's pin carries them.
package cond

import (
	"iter"
	"net/http"
	"strings"
)

// IfNoneMatch reports whether h's If-None-Match, over every field line, is
// "*" as the whole field or lists an entity-tag weakly equal to etag, a
// strong entity-tag (RFC 9110 section 13.1.2).
func IfNoneMatch(h http.Header, etag string) bool {
	members, wildcard := 0, false
	for member := range entityTags(h, "If-None-Match") {
		members++
		wildcard = member == "*"
		if strings.TrimPrefix(member, "W/") == etag {
			return true
		}
	}
	return wildcard && members == 1
}

// entityTags yields h's name field as one RFC 9110 section 5.6.1 list of
// opaque-tags: field lines joined with "," (section 5.2), split at each
// comma outside quotes, with no escape inside them (section 8.8.3), each
// element trimmed of OWS, empty elements dropped.
func entityTags(h http.Header, name string) iter.Seq[string] {
	return func(yield func(string) bool) {
		field := strings.Join(h.Values(name), ",")
		start, inQuote := 0, false
		for i := range len(field) {
			switch c := field[i]; {
			case c == '"':
				inQuote = !inQuote
			case c == ',' && !inQuote:
				if elem := strings.Trim(field[start:i], " \t"); elem != "" && !yield(elem) {
					return
				}
				start = i + 1
			}
		}
		if elem := strings.Trim(field[start:], " \t"); elem != "" {
			yield(elem)
		}
	}
}
