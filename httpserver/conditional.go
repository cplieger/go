package httpserver

import (
	"net/http"
	"strings"

	"github.com/cplieger/go/httpserver/v3/internal/httpfield"
)

// IfMatchFails reports whether h's If-Match, over every field line, states a
// condition that etag, a strong entity-tag, fails (RFC 9110 section 13.1.1).
// The condition holds when the field is "*" alone or lists an entity-tag
// strongly equal to etag (section 8.8.3.2), so a weak tag never matches. A
// field with no member states no condition.
func IfMatchFails(h http.Header, etag string) bool {
	members, wildcard := 0, false
	for member := range httpfield.List(h, "If-Match", httpfield.EntityTags) {
		members++
		wildcard = member == "*"
		if member == etag {
			return false
		}
	}
	return members > 0 && (!wildcard || members != 1)
}

// IfNoneMatch reports whether h's If-None-Match, over every field line, is
// "*" as the whole field or lists an entity-tag weakly equal to etag, a strong
// or a weak one (RFC 9110 sections 13.1.2 and 8.8.3.2).
func IfNoneMatch(h http.Header, etag string) bool {
	members, wildcard := 0, false
	etag = strings.TrimPrefix(etag, "W/")
	for member := range httpfield.List(h, "If-None-Match", httpfield.EntityTags) {
		members++
		wildcard = member == "*"
		if strings.TrimPrefix(member, "W/") == etag {
			return true
		}
	}
	return wildcard && members == 1
}
