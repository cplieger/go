package urlform

import (
	"net/netip"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// IsHTTPLink reports whether an address from a stranger can be shown as a link:
// an http or https URL written as the URL Standard writes one, with nothing in it
// that a browser would have to repair or that makes it look like another. Publish
// Trimmed and not the raw string.
//
// It is false for a user name (https://github.com@evil.example/), an empty one
// included, for a backslash, a control character, a tab or a line break inside, a
// character that turns the direction of the text, a port above 65535, and a host
// that no browser opens or that it rewrites, such as 0x7f.1. It says nothing about
// where the link leads: a lookalike of a known host is still a link.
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
	return isLinkHost(f.Host)
}

// misleads reports a control character or one that turns the direction of text.
func misleads(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) }

// isLinkHost reports a host a browser opens as it is written. net/url takes the
// brackets off an IPv6 address and lets nothing else stand in them.
func isLinkHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Zone() == ""
	}
	if !IsASCIIHost(host) {
		// Which letters a browser takes needs its tables: only what no host holds is refused.
		return !strings.ContainsFunc(host, func(r rune) bool { return r < utf8.RuneSelf && notHostnameRune(r) && r != '.' })
	}
	return CheckHostname(host) == ""
}
