package urlform

import (
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// withheld stands in a log line for an address that could show a password.
const withheld = "[url withheld]"

// LogOrigin is raw as a log line can show it: scheme, host and port, without the
// port that the scheme of a web address means anyway. It never shows a user name,
// a password, a path, a query or a fragment, so it is the one for an address a
// person entered, such as a webhook's, whose path can be the key. It answers
// "[url withheld]" for a text without a scheme and a host, for one that may hide a
// password (see [Form].HasHiddenUserInfo), and for one with a line break inside or a host
// that no address has, since a key can stand there. It answers "" for an empty one.
func LogOrigin(raw string) string {
	u, instead := loggable(raw)
	if u == nil {
		return instead
	}
	return logOrigin(u)
}

// LogURL is LogOrigin with the path behind it. Use it only for an address whose
// path is no secret: one your program built, or one from a public feed or
// registry. The short form of a git remote, git@host:owner/repo.git, stays as it
// is where the user is git, the account every forge shares.
func LogURL(raw string) string {
	u, instead := loggable(raw)
	if u == nil {
		if short := trimEdges(raw); isGitRemote(short) {
			return short
		}
		return instead
	}
	return logOrigin(u) + u.EscapedPath()
}

// loggable is raw parsed, or nil and the text that stands for it.
func loggable(raw string) (u *url.URL, instead string) {
	f, u := classify(raw)
	switch {
	case f.Class == ClassEmpty:
		return nil, ""
	case f.Class != ClassAbsolute || f.HasHiddenUserInfo || strings.ContainsAny(trimEdges(raw), "\t\r\n") || oddHost(u):
		return nil, withheld
	}
	return u, ""
}

// oddHost reports a host that no address has, such as nas.example&token=secret of
// http://nas.example&token=secret, where somebody forgot the "/?" and net/url takes the
// token for a part of the host: one with a sign that stands in no name, or with more
// behind a colon than a port. A comma parts the hosts of a database's address, and no web
// address has more than one.
func oddHost(u *url.URL) bool {
	if strings.HasPrefix(u.Host, "[") { // an IPv6 address, with a zone
		return !isPort(u.Port()) || strings.ContainsFunc(u.Host, func(r rune) bool { return !inName(r) && !strings.ContainsRune("[]:%", r) })
	}
	if isAuthorityScheme(u.Scheme) && strings.Contains(u.Host, ",") {
		return true
	}
	for host := range strings.SplitSeq(u.Host, ",") {
		name, port, _ := strings.Cut(host, ":")
		if !isPort(port) || strings.ContainsFunc(name, func(r rune) bool { return !inName(r) }) {
			return true
		}
	}
	return false
}

func isPort(s string) bool {
	_, err := strconv.ParseUint(s, 10, 16)
	return s == "" || err == nil
}

// inName reports a character that can stand in a host's name, the middle dots of Catalan
// and Japanese and the two joiners of Persian and Indian scripts included.
func inName(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || strings.ContainsRune("-._\u00b7\u30fb\u200c\u200d", r)
}

func logOrigin(u *url.URL) string {
	host := u.Host
	if port := u.Port(); port == "" || port == defaultPort(u.Scheme) {
		host = strings.TrimSuffix(host, ":"+port)
	}
	return (&url.URL{Scheme: u.Scheme, Host: host}).String() // escapes what a line should not hold
}

func defaultPort(scheme string) string {
	switch scheme {
	case schemeHTTP:
		return "80"
	case schemeHTTPS:
		return "443"
	}
	return ""
}

// isGitRemote reports git@host:path with nothing in it that could be a secret.
func isGitRemote(s string) bool {
	remote, ok := strings.CutPrefix(s, "git@")
	host, path, colon := strings.Cut(remote, ":")
	if !ok || !colon || path == "" || strings.ContainsFunc(path, notEscapedRune) || strings.Contains(path, "@") {
		return false
	}
	_, err := netip.ParseAddr(host)
	return err == nil || CheckHostname(host) == ""
}

// hidesUserInfo reports an '@' behind the authority of s that can be the end of a
// user name and password, since a '/', '?' or '#' in a password ends the
// authority early: http://bob:12/x@host/ has the host bob for every parser.
//
// An '@' at the start of a path segment is a path's own, as in /@scope/name and
// /module/@v/list, and so is one inside a later segment, as in /npm/name@1.2,
// but for one behind a colon there.
// Neither holds where the authority has a port or a user name already, which is
// what the first half of a password looks like. Only an '@' that starts a later
// segment is let through there, and only where no host seems to follow it.
//
// A host without a dot can be the first part of a token that holds slashes, as in
// https://abc/def/ghi@host/, so behind one without a port every '@' counts.
func hidesUserInfo(s string) bool {
	rest, ok := fromAuthority(s)
	if !ok {
		return schemeEnd(s) >= 0 && strings.Contains(rest, "@") // bob:pass@host has the scheme bob
	}
	authority, tail := cutAt(rest, "/?#")
	path, query := cutAt(tail, "?#")
	login := strings.Contains(authority, "@") || strings.Contains(authority, ":") && !strings.HasSuffix(authority, "]")
	if authority != "" && !login && !strings.ContainsAny(authority, ".[") {
		return strings.Contains(tail, "@")
	}
	return strings.Contains(query, "@") && (login || path == "") || pathHides(path, login)
}

// pathHides is hidesUserInfo for the segments of a path behind an authority that
// has a port or a user name, or neither.
func pathHides(path string, login bool) bool {
	first := true
	for segment := range strings.SplitSeq(strings.TrimPrefix(path, "/"), "/") {
		at := strings.LastIndexByte(segment, '@')
		switch {
		case at > 0 && (first || login || strings.Contains(segment[:at], ":")),
			at == 0 && login && (first || strings.ContainsAny(segment, ".:")):
			return true
		}
		first = false
	}
	return false
}

// fromAuthority is s from its authority on. ok is false where it has none, and
// rest is then what follows the scheme.
func fromAuthority(s string) (rest string, ok bool) {
	end := schemeEnd(s)
	rest = s[end+1:]
	slashes := strings.HasPrefix(rest, "//")
	switch {
	case end >= 0 && isAuthorityScheme(asciiLower(s[:end])), end < 0 && slashes:
		return strings.TrimLeft(rest, "/"), true // as many as there are, for a browser
	case slashes:
		return rest[2:], true
	}
	return rest, end < 0 && !strings.HasPrefix(rest, "/")
}

// cutAt splits s before the first of chars.
func cutAt(s, chars string) (before, from string) {
	if i := strings.IndexAny(s, chars); i >= 0 {
		return s[:i], s[i:]
	}
	return s, ""
}
