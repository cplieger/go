package textsafe

import "strings"

// BearerCredential returns the bearer credential header h presents and true,
// or "" and false. It reads only the canonical key Authorization, which an
// http.Header holds; a hand-built map must use that key. True needs exactly
// one Authorization line (RFC 9110 section 5.3: it is not a list field), the
// scheme Bearer in any ASCII case (RFC 9110 section 11.1), one or more spaces
// and never a tab (RFC 6750 section 2.1), then a credential [IsToken68]
// accepts and nothing else. The credential is never logged or wrapped.
func BearerCredential(h map[string][]string) (string, bool) {
	lines := h["Authorization"]
	if len(lines) != 1 {
		return "", false
	}
	scheme, rest, _ := strings.Cut(lines[0], " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	credential := strings.TrimLeft(rest, " ")
	if !IsToken68(credential) {
		return "", false
	}
	return credential, true
}

// IsToken68 reports whether s is a token68 (RFC 9110 section 11.2, RFC 6750
// section 2.1's b64token): one or more of A-Z a-z 0-9 - . _ ~ + /, then any
// number of =. It is [BearerCredential]'s credential check, for a config
// layer to refuse a token that reader never accepts.
func IsToken68(s string) bool {
	body := strings.TrimRight(s, "=")
	if body == "" {
		return false
	}
	for i := range len(body) {
		if !isToken68Byte(body[i]) {
			return false
		}
	}
	return true
}

func isToken68Byte(c byte) bool {
	switch {
	case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9':
		return true
	}
	return strings.IndexByte("-._~+/", c) >= 0
}
