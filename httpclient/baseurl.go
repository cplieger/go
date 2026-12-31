package httpclient

import (
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cplieger/go/core/urlform"
	"golang.org/x/net/idna"
)

// BaseURLReason is why [ParseBaseURL] refuses an address. The set only grows.
type BaseURLReason string

// The reasons a [BaseURLError] holds.
const (
	// BaseURLMalformed is a text that is no absolute address, such as one with a letter in
	// its port or a space in its host, or that holds a line break or begins or ends with a
	// space.
	BaseURLMalformed BaseURLReason = "malformed"
	// BaseURLScheme is a scheme other than https and http.
	BaseURLScheme BaseURLReason = "scheme"
	// BaseURLPlaintext is http where [AllowPlaintext] is not set.
	BaseURLPlaintext BaseURLReason = "plaintext"
	// BaseURLUserInfo is a user name or password in the address, which any @ in
	// it is taken for: a password with a slash ends the host early, and the
	// request would go to the user name, as in http://bob:12/x@host/.
	BaseURLUserInfo BaseURLReason = "user_info"
	// BaseURLHost is a host that is neither a name nor an IP address.
	BaseURLHost BaseURLReason = "host"
	// BaseURLPort is a port outside 1 to 65535.
	BaseURLPort BaseURLReason = "port"
	// BaseURLQuery is a query or a fragment, an empty one included.
	BaseURLQuery BaseURLReason = "query"
	// BaseURLPath is a path with a dot segment, an encoded slash or a backslash,
	// which servers read in more than one way.
	BaseURLPath BaseURLReason = "path"
)

var baseURLText = map[BaseURLReason]string{
	BaseURLMalformed: "write it in full, such as https://nas.example:8989/sonarr, or http://192.168.1.20:8989 where the app allows http, with only digits in the port, no space in it and an IPv6 address in brackets",
	BaseURLScheme:    "it has to begin with https://, or with http:// where the app allows that",
	BaseURLPlaintext: "it has to begin with https://, since http sends everything unencrypted",
	BaseURLUserInfo:  "move the user name and password out of the address, to their own setting, and write any other @ as %40",
	BaseURLHost:      "its host has to be a name or an IP address",
	BaseURLPort:      "its port has to be a number from 1 to 65535",
	BaseURLQuery:     "it must not hold a ? or a #",
	BaseURLPath:      "its path must not hold a part that is . or .., a backslash or an encoded slash",
}

// BaseURLError is [ParseBaseURL]'s error, always as the pointer. Its text says
// what to change and never holds the address.
type BaseURLError struct{ Reason BaseURLReason }

func (e *BaseURLError) Error() string {
	return "httpclient: not a base address: " + e.Advice()
}

// Advice is the part of the text that says what to change, for a message of your own:
// "the address of the server: " + e.Advice().
func (e *BaseURLError) Advice() string { return baseURLText[e.Reason] }

// BaseURLOption changes what [ParseBaseURL] accepts.
type BaseURLOption func(*baseURLRules)

type baseURLRules struct{ plaintext bool }

// AllowPlaintext selects whether http is accepted beside https, for a server on a
// network the user trusts. Everything sent to it, a key included, can be read on the
// way. False, the default, is the same as leaving it out, and options are last-wins.
func AllowPlaintext(allow bool) BaseURLOption {
	return func(r *baseURLRules) { r.plaintext = allow }
}

// ParseBaseURL reads the address of a server from a setting, to which a client
// joins its paths. One address comes back in one form: the scheme and the host in
// lowercase, a name outside ASCII in punycode, no port where the scheme means it
// anyway, and no slash at the end, so https://NAS.example:443/ is
// https://nas.example. A path stays, such as /sonarr, with one slash for several and
// escaped where it has to be. A dot at the end of the host stays too: with it no
// search domain is added to the name. The error is a *[BaseURLError].
//
// Join with [url.URL.JoinPath] and hand the String of that to http.NewRequest: the
// joined URL itself has no slash before its path where the setting had no path.
//
// It does not look where the address leads. For one that a stranger can set, use
// the ssrf module.
func ParseBaseURL(raw string, opts ...BaseURLOption) (*url.URL, error) {
	var rules baseURLRules
	for _, opt := range opts {
		if opt != nil {
			opt(&rules)
		}
	}
	base, reason := parseBaseURL(raw, rules)
	if reason != "" {
		return nil, &BaseURLError{Reason: reason}
	}
	return base, nil
}

func parseBaseURL(raw string, rules baseURLRules) (*url.URL, BaseURLReason) {
	if strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsControl(r) || r == utf8.RuneError }) || strings.TrimSpace(raw) != raw {
		return nil, BaseURLMalformed
	}
	if strings.Contains(raw, "@") {
		return nil, BaseURLUserInfo
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, BaseURLMalformed
	}
	if reason := rules.scheme(u); reason != "" {
		return nil, reason
	}
	switch {
	case u.Host == "":
		return nil, BaseURLMalformed
	case strings.ContainsAny(raw, "?#"):
		return nil, BaseURLQuery
	}
	origin, reason := baseOrigin(u)
	if reason != "" {
		return nil, reason
	}
	_, path, _ := strings.Cut(raw[strings.Index(raw, "://")+len("://"):], "/")
	path = escapeBasePath(path)
	if urlform.CheckSegments(path) != "" {
		return nil, BaseURLPath
	}
	if u, err = url.Parse(origin + path); err != nil {
		return nil, BaseURLMalformed
	}
	return u, ""
}

// baseOrigin is u's scheme, host and port in the one form ParseBaseURL answers.
func baseOrigin(u *url.URL) (string, BaseURLReason) {
	name, port := strings.TrimSuffix(u.Host, ":"+u.Port()), strings.TrimLeft(u.Port(), "0")
	if n, err := strconv.ParseUint(port, 10, 16); u.Port() != "" && (err != nil || n == 0) {
		return "", BaseURLPort
	}
	if !urlform.IsASCIIHost(name) {
		var err error
		if name, err = idna.Lookup.ToASCII(name); err != nil { // the name net/http dials
			return "", BaseURLHost
		}
	}
	name, dot := strings.CutSuffix(name, ".")
	if port != "" {
		name += ":" + port
	}
	origin, ok := urlform.OriginOf(&url.URL{Scheme: u.Scheme, Host: name})
	if !ok {
		return "", BaseURLHost
	}
	if !dot {
		return origin.String(), ""
	}
	if _, err := netip.ParseAddr(origin.Host()); err == nil {
		return "", BaseURLHost
	}
	o := origin.Scheme() + "://" + origin.Host() + "."
	if origin.Port() != "" {
		o += ":" + origin.Port()
	}
	return o, ""
}

// escapeBasePath is the path behind the first slash as a request sends it: one
// slash for several, none at the end, and every byte escaped that net/url would
// escape. A %2F stays one, where net/url escapes the whole path anew and makes a
// slash of it.
func escapeBasePath(path string) string {
	var b strings.Builder
	for part := range strings.SplitSeq(path, "/") {
		if part == "" {
			continue
		}
		b.WriteByte('/')
		for i := range len(part) {
			if c := part[i]; strings.IndexByte(basePathBytes, c) >= 0 {
				b.WriteByte(c)
			} else {
				fmt.Fprintf(&b, "%%%02X", c)
			}
		}
	}
	return b.String()
}

// basePathBytes are the bytes net/url takes in a path as they are, and the
// backslash, which stays for CheckSegments to refuse.
const basePathBytes = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~!$&'()*+,;=:@[]%\\"

func (r baseURLRules) scheme(u *url.URL) BaseURLReason {
	switch u.Scheme {
	case schemeHTTPS:
		return ""
	case schemeHTTP:
		if r.plaintext {
			return ""
		}
		return BaseURLPlaintext
	case "":
		return BaseURLMalformed
	}
	return BaseURLScheme
}
