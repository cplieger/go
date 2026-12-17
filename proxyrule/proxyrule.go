package proxyrule

import (
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// ParseURL parses raw, a proxy setting's value, and checks the URL with
// [CheckURL]. A value without "://" is [NoScheme] and one url.Parse refuses
// is [Unparsable]; url.Parse's error is dropped because it quotes the value.
// url.Parse lowercases the scheme, so a setting may spell it in any case.
func ParseURL(raw string) (*url.URL, error) {
	if !strings.Contains(raw, "://") {
		return nil, &Error{Reason: NoScheme}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, &Error{Reason: Unparsable}
	}
	if err := CheckURL(u); err != nil {
		return nil, err
	}
	return u, nil
}

// CheckURL checks u, as given, against the forward proxy URL grammar: nil,
// or an *[Error] naming the first rule u breaks, in the order of the
// [Reason] constants. It only reads u, and checks a nil u as an empty URL.
func CheckURL(u *url.URL) error {
	if r := brokenRule(u); r != 0 {
		return &Error{Reason: r}
	}
	return nil
}

func brokenRule(u *url.URL) Reason {
	if u == nil {
		u = &url.URL{}
	}
	host, port, bracketed := splitHost(u.Host)
	switch {
	case !dialableScheme(u.Scheme):
		return UnsupportedScheme
	case host == "":
		return NoHost
	case !validHost(host, bracketed):
		return BadHost
	case !validPort(port):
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

// dialableScheme reports whether s is a proxy scheme net/http's Transport
// dials (https://pkg.go.dev/net/http#Transport.Proxy). Transport matches it
// case-sensitively and dials an "HTTPS" proxy without TLS, so only lowercase
// passes.
func dialableScheme(s string) bool {
	switch s {
	case "http", "https", "socks5", "socks5h":
		return true
	}
	return false
}

// splitHost keeps what URL.Hostname and URL.Port drop: whether the host was
// bracketed, and a port that is not digits, so each validator can name its
// rule. Anything but ":" after the last "]" returns hostport whole and
// unbracketed, which [validHost] refuses.
func splitHost(hostport string) (host, port string, bracketed bool) {
	if rest, ok := strings.CutPrefix(hostport, "["); ok {
		end := strings.LastIndexByte(rest, ']')
		if end < 0 {
			return hostport, "", false
		}
		after := rest[end+1:]
		if after == "" {
			return rest[:end], "", true
		}
		if p, ok := strings.CutPrefix(after, ":"); ok {
			return rest[:end], p, true
		}
		return hostport, "", false
	}
	if i := strings.LastIndexByte(hostport, ':'); i >= 0 {
		return hostport[:i], hostport[i+1:], false
	}
	return hostport, "", false
}

func validHost(h string, bracketed bool) bool {
	if addr, err := netip.ParseAddr(h); err == nil {
		return bracketed != addr.Is4() && validZone(addr.Zone())
	}
	if bracketed {
		return false
	}
	name := strings.TrimSuffix(h, ".")
	if name == "" || len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	for _, l := range labels {
		if !validLabel(l) {
			return false
		}
	}
	return !endsInNumber(labels[len(labels)-1])
}

func validLabel(l string) bool {
	if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
		return false
	}
	return strings.Trim(l, labelBytes) == ""
}

const labelBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_"

// validZone is needed because netip.ParseAddr takes any zone byte. A bracket
// is refused too: net.SplitHostPort would misread it at dial time.
func validZone(zone string) bool {
	for i := range len(zone) {
		if zone[i] < 0x80 && strings.IndexByte(zoneBytes, zone[i]) < 0 {
			return false
		}
	}
	return true
}

const zoneBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._~ !\"$%&'()*+,:;<=>"

// endsInNumber is WHATWG URL's ends-in-a-number checker: on a last label of
// decimal digits, or of 0x and zero or more hex digits, a WHATWG parser
// tries to read the host as IPv4
// (https://url.spec.whatwg.org/#ends-in-a-number-checker).
func endsInNumber(l string) bool {
	digits, ok := strings.CutPrefix(strings.ToLower(l), "0x")
	if !ok {
		return strings.Trim(l, "0123456789") == ""
	}
	return strings.Trim(digits, "0123456789abcdef") == ""
}

// validPort reports whether p is empty or a decimal port in 1-65535.
func validPort(p string) bool {
	if p == "" {
		return true
	}
	n, err := strconv.ParseUint(p, 10, 16)
	return err == nil && n != 0
}

// carriesLogin reports whether scheme's login can carry user. Basic
// authentication's user-id has no colon, and neither it nor the password a
// control character (RFC 7617 section 2). A SOCKS5 username is 1 to 255
// bytes and its password at most 255 (RFC 1929).
func carriesLogin(scheme string, user *url.Userinfo) bool {
	if user == nil {
		return true
	}
	name := user.Username()
	pass, _ := user.Password()
	if scheme == "socks5" || scheme == "socks5h" {
		return name != "" && len(name) <= 255 && len(pass) <= 255
	}
	return !strings.Contains(name, ":") && !hasControl(name) && !hasControl(pass)
}

// hasControl reports whether s holds an ABNF CTL (RFC 5234 appendix B.1).
func hasControl(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}
