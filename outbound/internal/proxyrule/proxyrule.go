// Package proxyrule holds what httpclient and ssrf both know about proxies:
// which proxy URLs net/http can use, what a host name is, and which statuses
// another try may change.
package proxyrule

import (
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Reason is the rule a proxy URL breaks, 0 for none. Its text is a fixed word:
// the URL itself can hold a password.
type Reason int

// The rules, in the order they are checked.
const (
	NoScheme          Reason = iota + 1 // no "://", such as a bare host:port
	Unparsable                          // url.Parse refuses it
	UnsupportedScheme                   // not http, https, socks5 or socks5h in lowercase
	NoHost
	BadHost     // no IP address or DNS name; an IPv6 address needs its brackets
	BadPort     // not 1 to 65535
	HasPath     // a path other than "/"
	HasQuery    //
	HasFragment //
	BadUserinfo // a login the scheme cannot carry
)

var words = [...]string{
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

func (r Reason) String() string { return words[r] }

// ParseURL parses the value of a proxy setting and checks it with [CheckURL].
func ParseURL(raw string) (*url.URL, Reason) {
	if !strings.Contains(raw, "://") {
		return nil, NoScheme
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, Unparsable
	}
	if r := CheckURL(u); r != 0 {
		return nil, r
	}
	return u, 0
}

// CheckURL checks a proxy URL. The scheme must be in lowercase: net/http
// compares it byte for byte and talks to an "HTTPS" proxy without TLS, the
// password included. url.Parse gives it in lowercase.
func CheckURL(u *url.URL) Reason {
	host := u.Hostname()
	switch {
	case u.Scheme != "http" && u.Scheme != "https" && !isSOCKS(u.Scheme):
		return UnsupportedScheme
	case host == "":
		return NoHost
	case strings.Contains(host, ":") != strings.HasPrefix(u.Host, "["), !validHost(host):
		return BadHost
	case !validPort(u.Port()):
		return BadPort
	case u.Opaque != "" || (u.Path != "" && u.Path != "/"):
		return HasPath
	case u.RawQuery != "" || u.ForceQuery:
		return HasQuery
	case u.Fragment != "":
		return HasFragment
	case !carriesLogin(u.Scheme, u.User):
		return BadUserinfo
	}
	return 0
}

func isSOCKS(scheme string) bool { return scheme == "socks5" || scheme == "socks5h" }

func validHost(h string) bool {
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	name := strings.TrimSuffix(h, ".")
	return ValidName(name) && !EndsInNumber(name)
}

func validPort(p string) bool {
	n, err := strconv.ParseUint(p, 10, 16)
	return p == "" || (err == nil && n != 0)
}

// carriesLogin reports whether the scheme has room for user: SOCKS5 counts each
// part in one byte (RFC 1929), and Basic ends the name at its first colon and
// takes no control character (RFC 7617).
func carriesLogin(scheme string, user *url.Userinfo) bool {
	name := user.Username()
	pass, _ := user.Password()
	switch {
	case user == nil:
		return true
	case isSOCKS(scheme):
		return name != "" && len(name) <= 255 && len(pass) <= 255
	}
	return !strings.Contains(name, ":") && !strings.ContainsFunc(name+pass, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// ValidName reports whether name is made of DNS labels: 1 to 63 bytes of ASCII
// letters, digits, hyphens and underscores, none beginning or ending in a
// hyphen, and at most 253 bytes in all.
func ValidName(name string) bool {
	if len(name) > 253 {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' || strings.Trim(label, labelBytes) != "" {
			return false
		}
	}
	return true
}

const labelBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"

// EndsInNumber reports whether name's last label is a decimal or 0x number. A
// browser, and the C library, then read the whole name as an IPv4 address
// (https://url.spec.whatwg.org/#ends-in-a-number-checker).
func EndsInNumber(name string) bool {
	label := name[strings.LastIndexByte(name, '.')+1:]
	if hex, ok := strings.CutPrefix(strings.ToLower(label), "0x"); ok {
		return strings.Trim(hex, "0123456789abcdef") == ""
	}
	return label != "" && strings.Trim(label, "0123456789") == ""
}

// RetryableStatus reports whether another try may change a 5xx answer, of a
// server or of a proxy to a CONNECT. The six it leaves out name a fault in the
// request or in the server's set-up (RFC 9110 sections 15.6.2 and 15.6.6, RFC
// 2295, RFC 5842, RFC 2774, RFC 6585).
func RetryableStatus(code int) bool {
	switch code {
	case 501, 505, 506, 508, 510, 511:
		return false
	}
	return code >= 500 && code <= 599
}
