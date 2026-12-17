package proxyrule

import "strconv"

// Reason names the rule a refused proxy URL breaks. Its String is a fixed
// snake_case word.
type Reason int

const (
	// NoScheme means the value holds no "://", such as a bare host:port.
	NoScheme Reason = iota + 1
	// Unparsable means url.Parse refuses the value.
	Unparsable
	// UnsupportedScheme means the scheme is not http, https, socks5 or
	// socks5h in lowercase, an empty one included.
	UnsupportedScheme
	// NoHost means the URL has no host.
	NoHost
	// BadHost means the host is neither an IPv4 address, an IPv6 address in
	// brackets (a zone allowed, of the bytes url.Parse admits in one but
	// brackets), nor a name of 1 to 63 byte labels of letters, digits,
	// hyphens and underscores, none hyphen-bounded, at most 253 bytes besides
	// one trailing dot, whose last label is not a number (WHATWG URL's "ends
	// in a number").
	BadHost
	// BadPort means a port is given and is not a decimal number in 1-65535.
	BadPort
	// HasPath means the URL has a path other than "/", or an opaque part.
	HasPath
	// HasQuery means the URL has a query, an empty one included.
	HasQuery
	// HasFragment means the URL has a non-empty fragment.
	HasFragment
	// BadUserinfo means the scheme's login cannot carry the userinfo: an http
	// or https username holds a colon, or it or the password a control
	// character (RFC 7617 section 2), or a socks5 or socks5h username is empty
	// or over 255 bytes, or its password over 255 (RFC 1929).
	BadUserinfo
)

var reasonWords = [...]string{
	NoScheme:          "no_scheme",
	Unparsable:        "unparsable",
	UnsupportedScheme: "unsupported_scheme",
	NoHost:            "no_host",
	BadHost:           "bad_host",
	BadPort:           "bad_port",
	HasPath:           "has_path",
	HasQuery:          "has_query",
	HasFragment:       "has_fragment",
	BadUserinfo:       "bad_userinfo",
}

// String returns the reason's word, or Reason(n) for a value outside the
// constants.
func (r Reason) String() string {
	if r >= NoScheme && int(r) < len(reasonWords) {
		return reasonWords[r]
	}
	return "Reason(" + strconv.Itoa(int(r)) + ")"
}

// Error is a refused proxy URL. It holds the rule alone, never the value or
// a cause, and unwraps to nothing: a proxy URL can carry a password, and
// url.Parse's own error quotes the whole value.
type Error struct {
	Reason Reason
}

// Error renders "invalid proxy URL: <word>"; a nil *Error renders "invalid
// proxy URL".
func (e *Error) Error() string {
	if e == nil {
		return "invalid proxy URL"
	}
	return "invalid proxy URL: " + e.Reason.String()
}
