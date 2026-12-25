// Package link judges addresses that come from somebody else: whether a link
// from another site may be shown and followed, and whether a host is the one
// it should be.
package link

import (
	"errors"
	"net/url"
	"strings"
)

// ErrUnsafe is an address that is no plain link to a web page.
var ErrUnsafe = errors.New("link: not a plain web address")

// Web reads raw the way a browser would and returns where it leads: http or
// https, with a host, without a user name or password. javascript:, data: and
// every other kind is ErrUnsafe. If base is not nil, raw may be relative to
// it. What raw says after that is still somebody else's choice: whoever
// fetches it from the server must also check the address it connects to.
func Web(raw string, base *url.URL) (*url.URL, error) {
	// A browser drops these, takes a backslash for a slash and %2e%2e for "..",
	// so what looks harmless here would lead elsewhere there.
	raw = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, strings.TrimFunc(raw, func(r rune) bool { return r <= ' ' }))
	before, after := raw, ""
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		before, after = raw[:i], raw[i:]
	}
	parts := strings.Split(strings.ReplaceAll(before, `\`, "/"), "/")
	for i, part := range parts {
		if dots := strings.ReplaceAll(strings.ToLower(part), "%2e", "."); dots == "." || dots == ".." {
			parts[i] = dots
		}
	}
	u, err := url.Parse(strings.Join(parts, "/") + after)
	if err != nil {
		return nil, ErrUnsafe // the error would repeat all of raw
	}
	if base == nil {
		base = &url.URL{}
	}
	u = base.ResolveReference(u) // this also takes "." and ".." out of the path
	if u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return nil, ErrUnsafe
	}
	return u, nil
}

// SameHost reports whether a and b are one host name, whatever the case of
// its letters a to z. Unlike strings.EqualFold it takes no other sign for
// one of them, such as the Kelvin sign for k.
func SameHost(a, b string) bool { return Lower(a) == Lower(b) }

// Within reports whether host is domain or a name below it.
func Within(host, domain string) bool {
	host, domain = Lower(host), Lower(domain)
	return domain != "" && (host == domain || strings.HasSuffix(host, "."+domain))
}

// Lower returns host with small letters for A to Z, and nothing else changed.
func Lower(host string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, host)
}
