package httpwire

import (
	"net/http"
	"strings"
)

const (
	headerIfMatch     = "If-Match"
	headerIfNoneMatch = "If-None-Match"
)

// ifMatch reads an IfMatch row's If-Match: one strong entity-tag (RFC 9110
// sections 8.8.3 and 13.1.1) whose etagc bytes are visible ASCII, obs-text
// left out as on every declared header (section 5.5). It answers the text
// inside the quotes, which the handler compares with its store's tag. A
// missing header is if_match_required (RFC 6585 section 3); "*", a list, a
// weak tag or any other value is if_match_invalid.
func ifMatch(r *http.Request) (string, *Error) {
	vs := fieldValues(r.Header, headerIfMatch)
	if len(vs) == 0 {
		return "", &Error{Code: CodeIfMatchRequired, Message: "this write needs If-Match naming the tag a read returned"}
	}
	v := vs[0]
	if len(vs) > 1 || len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' || !isETagText(v[1:len(v)-1]) {
		return "", &Error{Code: CodeIfMatchInvalid, Message: "If-Match is not one quoted tag a read returned"}
	}
	return v[1 : len(v)-1], nil
}

// isEntityTag reports whether s is an entity-tag, weak allowed (RFC 9110
// section 8.8.3), with obs-text left out as isETagText does.
func isEntityTag(s string) bool {
	s = strings.TrimPrefix(s, "W/")
	return len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' && isETagText(s[1:len(s)-1])
}

// isETagText reports whether every byte of s is an etagc other than
// obs-text: %x21 or %x23-7E.
func isETagText(s string) bool {
	for i := range len(s) {
		if c := s[i]; c < 0x21 || c == '"' || c > 0x7e {
			return false
		}
	}
	return true
}
