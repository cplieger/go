package httpclient

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/cplieger/go/core/urlform"
)

// BaseURLReason is why [ParseBaseURL] refuses an address. The set only grows.
type BaseURLReason string

// The reasons a [BaseURLError] holds.
const (
	// BaseURLMalformed is a text that is no absolute address in printable ASCII.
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
	// BaseURLPort is a port outside 1 to 65535, an empty one or one with a zero
	// in front.
	BaseURLPort BaseURLReason = "port"
	// BaseURLQuery is a query or a fragment, an empty one included.
	BaseURLQuery BaseURLReason = "query"
	// BaseURLPath is a path with a dot segment, an encoded slash, an empty part or
	// a character that has to be escaped.
	BaseURLPath BaseURLReason = "path"
)

var baseURLText = map[BaseURLReason]string{
	BaseURLMalformed: "write it in full, such as https://nas.example:8989/sonarr, in plain letters and without spaces, and an IPv6 address in brackets",
	BaseURLScheme:    "it has to begin with https://, or with http:// where the app allows that",
	BaseURLPlaintext: "it has to begin with https://, since http sends everything unencrypted",
	BaseURLUserInfo:  "move the user name and password out of the address, to their own setting, and write any other @ as %40",
	BaseURLHost:      "its host has to be a name or an IP address",
	BaseURLPort:      "its port has to be a number from 1 to 65535",
	BaseURLQuery:     "it must not hold a ? or a #",
	BaseURLPath:      "its path must not hold .., a double slash, an encoded slash or a character such as { that has to be escaped",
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
// lowercase, no port where the scheme means it anyway, and no slash at the end, so
// https://NAS.example:443/ is https://nas.example. A path stays, such as /sonarr.
// The error is a *[BaseURLError].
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
	if strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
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
	case !validBasePort(u):
		return nil, BaseURLPort
	}
	origin, ok := urlform.OriginOf(u)
	if !ok {
		return nil, BaseURLHost
	}
	path := strings.TrimSuffix(u.EscapedPath(), "/")
	if strings.Contains(path+"/", "//") || urlform.CheckSegments(path) != "" || !strings.HasSuffix(raw, u.EscapedPath()) {
		return nil, BaseURLPath // the last where Go escapes the path anew, which makes a slash of %2F
	}
	if u, err = url.Parse(origin.String() + path); err != nil {
		return nil, BaseURLMalformed
	}
	return u, ""
}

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

// validBasePort reports no port, or one a server can listen on.
func validBasePort(u *url.URL) bool {
	port := u.Port()
	if port == "" {
		return !strings.HasSuffix(u.Host, ":")
	}
	_, err := strconv.ParseUint(port, 10, 16)
	return err == nil && port[0] != '0'
}
