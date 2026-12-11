package httpserver

// equalASCIIFold reports whether s and t are equal under ASCII-only case
// folding: 'A'-'Z' fold to 'a'-'z' and every other byte must match exactly.
// strings.EqualFold is wrong here: its Unicode folding makes "localhoſt"
// (U+017F) equal "localhost". Both grammars folded here are ASCII: "localhost"
// (RFC 6761 §6.3) and a content-coding token (RFC 9110 §8.4.1).
func equalASCIIFold(s, t string) bool {
	if len(s) != len(t) {
		return false
	}
	for i := range len(s) {
		if lowerASCII(s[i]) != lowerASCII(t[i]) {
			return false
		}
	}
	return true
}

// lowerASCII returns c lowercased if it is an ASCII uppercase letter, else c.
// Bytes above 0x7F are returned unchanged, which is what keeps the comparisons
// built on it byte-exact outside ASCII.
func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

// lowerASCIIString returns s with its ASCII uppercase letters lowercased and
// every other byte left alone, copying only when s has one. strings.ToLower is
// unsafe for a canonicalizer: it maps U+0130 to "i" and U+212A (Kelvin) to
// "k", turning a non-ASCII authority into an ASCII name an allowlist then
// admits. Measured on Unicode 15 and 17, those two are the only runes it maps
// into the bytes CanonicalHost accepts.
func lowerASCIIString(s string) string {
	i := 0
	for ; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			break
		}
	}
	if i == len(s) {
		return s
	}
	b := []byte(s)
	for ; i < len(b); i++ {
		b[i] = lowerASCII(b[i])
	}
	return string(b)
}
