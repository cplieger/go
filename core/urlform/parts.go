package urlform

import (
	"net/url"
	"strings"
)

// SegmentReason is why CheckSegments refuses a path, "" where it does not.
type SegmentReason string

// The refusals CheckSegments answers.
const (
	// SegmentDot is a segment that decodes to "." or "..".
	SegmentDot SegmentReason = "dot_segment"
	// SegmentEncodedSeparator is a segment that holds "/" or "\" once decoded.
	SegmentEncodedSeparator SegmentReason = "encoded_separator"
	// SegmentBadEscape is a segment that does not percent-decode, such as
	// "%zz", or holds a byte no escaped path has: a space, a control, "?", "#"
	// or one that is not ASCII. A browser drops a raw tab, so "/a/.\t." is
	// "/a/..".
	SegmentBadEscape SegmentReason = "bad_escape"
)

// CheckSegments reports why the first refused segment of escapedPath can lead
// a browser or a server out of the path it is written under, or read as two
// segments: it splits at "/" and decodes each segment once, so "%2e%2e" is ".."
// and "%252e" stays "%2e". Pass an escaped path alone, as url.URL.EscapedPath
// gives it, and publish what you checked: a browser trims a raw link before it
// reads it, so "/a/.. " is "/a/..".
func CheckSegments(escapedPath string) SegmentReason {
	for segment := range strings.SplitSeq(escapedPath, "/") {
		decoded, err := url.PathUnescape(segment)
		switch {
		case err != nil || strings.ContainsFunc(segment, notEscapedRune):
			return SegmentBadEscape
		case decoded == "." || decoded == "..":
			return SegmentDot
		case strings.ContainsAny(decoded, `/\`):
			return SegmentEncodedSeparator
		}
	}
	return ""
}

func notEscapedRune(r rune) bool { return r <= ' ' || r >= 0x7f || r == '?' || r == '#' }

// IsCanonicalPath reports whether http.ServeMux has nothing to clean in the path
// of u: it is rooted, has no empty segment before the last and nothing that
// CheckSegments refuses, and u was not built from a path that Go had to escape
// anew, which would hide an encoded separator. After a yes, compare u.Path with
// the paths you guard, as the mux does, and not the escaped path: "/%61dmin" is
// "/admin" to both.
func IsCanonicalPath(u *url.URL) bool {
	p := u.EscapedPath()
	return (u.RawPath == "" || u.RawPath == p) &&
		strings.HasPrefix(p, "/") && !strings.Contains(p, "//") && CheckSegments(p) == ""
}

// HostnameReason is why CheckHostname refuses a host, "" where it does not.
type HostnameReason string

// The refusals CheckHostname answers, in the order it looks for them; the
// label refusals name the first label that has one.
const (
	HostnameEmpty        HostnameReason = "empty"
	HostnameTooLong      HostnameReason = "too_long"       // over 253 bytes
	HostnameEmptyLabel   HostnameReason = "empty_label"    // "a..b", ".a", "a."
	HostnameLabelTooLong HostnameReason = "label_too_long" // over 63 bytes
	HostnameCharacter    HostnameReason = "character"      // not a letter, digit, "-" or "_" of ASCII
	HostnameHyphenEdge   HostnameReason = "hyphen_edge"    // "-a", "a-"
	// HostnameNumeric is a last label a browser reads as a number, such as
	// "a.1" or "a.0x1f": it takes the whole host for an IPv4 address, so an
	// address itself is refused too (WHATWG URL Standard, "ends in a number
	// checker").
	HostnameNumeric HostnameReason = "numeric"
)

// CheckHostname reports why host cannot be a host name, in either case of its
// letters. Judge an IP address before it, and strip the one trailing dot of a
// fully qualified name if you accept it. It refuses every byte that is not
// ASCII, so it needs no IsASCIIHost beside it; convert an international name to
// punycode first.
func CheckHostname(host string) HostnameReason {
	switch {
	case host == "":
		return HostnameEmpty
	case len(host) > 253:
		return HostnameTooLong
	}
	last := ""
	for label := range strings.SplitSeq(host, ".") {
		switch {
		case label == "":
			return HostnameEmptyLabel
		case len(label) > 63:
			return HostnameLabelTooLong
		case strings.ContainsFunc(label, notHostnameRune):
			return HostnameCharacter
		case label[0] == '-' || label[len(label)-1] == '-':
			return HostnameHyphenEdge
		}
		last = label
	}
	if isNumber(asciiLower(last)) {
		return HostnameNumeric
	}
	return ""
}

func notHostnameRune(r rune) bool {
	return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_'
}

// isNumber reports whether a lowercase label is all digits, or "0x" and only
// hex digits after it, none included.
func isNumber(label string) bool {
	if hex, ok := strings.CutPrefix(label, "0x"); ok {
		return strings.Trim(hex, "0123456789abcdef") == ""
	}
	return strings.Trim(label, "0123456789") == ""
}
