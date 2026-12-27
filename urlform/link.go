package urlform

import (
	"net/netip"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// IsHTTPLink reports whether an address from a stranger can be shown as a link:
// an http or https URL whose scheme, slashes, user name, host and port are as the
// URL Standard writes them, and that nothing makes look like another. Publish
// Trimmed and not the raw string.
//
// It is false for a user name (https://github.com@evil.example/), an empty one
// included, for a backslash, a control character, a tab or a line break inside, a
// character that turns the direction of the text, a port above 65535, a host that
// no browser opens or that it rewrites, such as 0x7f.1, and a path that net/url
// cannot parse. It says nothing about where the link leads: a lookalike of a known
// host is still a link.
//
// contract/link-verdicts.json holds the cases, for other languages to run too.
func (f Form) IsHTTPLink() bool {
	if f.Class != ClassAbsolute || f.Scheme != schemeHTTP && f.Scheme != schemeHTTPS ||
		f.HasUserInfo || f.HasBackslash || f.HasTabOrNewline {
		return false
	}
	if !utf8.ValidString(f.Trimmed) || strings.ContainsFunc(f.Trimmed, misleads) {
		return false
	}
	if _, err := strconv.ParseUint(f.Port, 10, 16); err != nil && f.Port != "" {
		return false
	}
	authority, _ := cutAt(f.Trimmed[len(f.Scheme)+len("://"):], "/?#")
	return !strings.Contains(authority, "%") && isLinkHost(f.Host)
}

// misleads reports a control character or one that turns the direction of text.
func misleads(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) }

// isLinkHost reports a host a browser opens as it is written. net/url takes the
// brackets off an IPv6 address and lets nothing else stand in them.
func isLinkHost(host string) bool {
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	// A browser needs its tables to say which letters a name can hold. A sign or a
	// digit outside ASCII is refused, since many become an ASCII one there.
	return CheckHostname(strings.Map(func(r rune) rune {
		if r >= utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsMark(r)) {
			return 'a'
		}
		return r
	}, host)) == ""
}
