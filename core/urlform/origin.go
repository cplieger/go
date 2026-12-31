package urlform

import (
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Origin is the origin of an http or https URL: its scheme, host and port. Two
// values are one origin exactly where == says so. The zero value is no origin,
// and equals another one: look at the error of ParseOrigin first.
type Origin struct{ scheme, host, port string }

const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// OriginReason is why ParseOrigin refuses a value.
type OriginReason string

// The refusals an OriginError holds.
const (
	// OriginMalformed is a value that is not scheme://host[:port] with http or
	// https, a host name or an IP address, and a port from 1 to 65535.
	OriginMalformed OriginReason = "malformed"
	// OriginTrailingDot is a host that ends with a dot, which a browser keeps
	// and compares.
	OriginTrailingDot OriginReason = "trailing_dot"
	// OriginEmptyLabel is a host with an empty label, such as "a..b".
	OriginEmptyLabel OriginReason = "empty_label"
	// OriginNonASCII is a host a browser would send as punycode.
	OriginNonASCII OriginReason = "non_ascii"
)

// OriginError is ParseOrigin's error, always as the pointer. Its text names the
// fault and never holds the value.
type OriginError struct{ Reason OriginReason }

func (e *OriginError) Error() string {
	switch e.Reason {
	case OriginTrailingDot:
		return "urlform: not an origin: the host ends with a dot"
	case OriginEmptyLabel:
		return "urlform: not an origin: the host has an empty label"
	case OriginNonASCII:
		return "urlform: not an origin: the host is not ASCII, write it in punycode"
	}
	return "urlform: not an origin: want http or https, a host and an optional port, such as https://home.example:8443"
}

// ParseOrigin reads an origin as a browser sends it in an Origin header, or as
// a person copies it from the address bar, with the one slash that ends it
// there. Anything else after the host and port is refused, a path of more than
// that slash, a user name, a query and a fragment included. Letters are folded,
// the scheme's own port is dropped and an IPv6 address is written as a browser
// writes it, so String gives the header's text. The error is a *OriginError.
func ParseOrigin(raw string) (Origin, error) {
	_, authority, ok := strings.Cut(strings.TrimSuffix(raw, "/"), "://")
	if !ok || strings.ContainsAny(authority, `/\?#@%`) {
		return Origin{}, &OriginError{OriginMalformed}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return Origin{}, &OriginError{OriginMalformed}
	}
	o, refusal := originOf(u)
	if refusal != "" {
		return Origin{}, &OriginError{refusal}
	}
	return o, nil
}

// OriginOf returns the origin of a URL the program holds already, whatever its
// path, query and user name; an IPv6 zone stays part of the host. ok is false
// where u has none that ParseOrigin's rules for scheme, host and port accept.
func OriginOf(u *url.URL) (o Origin, ok bool) {
	if u == nil {
		return Origin{}, false
	}
	o, refusal := originOf(u)
	return o, refusal == ""
}

func originOf(u *url.URL) (Origin, OriginReason) {
	o := Origin{scheme: asciiLower(u.Scheme)}
	if o.scheme != schemeHTTP && o.scheme != schemeHTTPS || u.Opaque != "" {
		return Origin{}, OriginMalformed
	}
	var refusal OriginReason
	if o.host, refusal = originHost(u.Hostname(), strings.HasPrefix(u.Host, "[")); refusal != "" {
		return Origin{}, refusal
	}
	port := u.Port()
	if port == "" {
		if strings.HasSuffix(u.Host, ":") {
			return Origin{}, OriginMalformed
		}
		return o, ""
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || port[0] == '0' {
		return Origin{}, OriginMalformed
	}
	if o.scheme == schemeHTTPS && n != 443 || o.scheme == schemeHTTP && n != 80 {
		o.port = port
	}
	return o, ""
}

// originHost is host as a browser writes it in an origin, without the brackets
// of an IPv6 address.
func originHost(host string, bracketed bool) (string, OriginReason) {
	ip, err := netip.ParseAddr(host)
	if bracketed != (err == nil && ip.Is6()) {
		return "", OriginMalformed
	}
	if err == nil {
		return browserIP(ip), ""
	}
	if !IsASCIIHost(host) {
		return "", OriginNonASCII
	}
	if strings.HasSuffix(host, ".") {
		return "", OriginTrailingDot
	}
	// A hyphen may stand anywhere in a host that a browser opens (the URL Standard sets
	// CheckHyphens to false), so another letter stands for it in the check.
	switch CheckHostname(strings.ReplaceAll(host, "-", "z")) {
	case "":
		return asciiLower(host), ""
	case HostnameEmptyLabel:
		return "", OriginEmptyLabel
	}
	return "", OriginMalformed
}

// browserIP is ip as the URL Standard writes it: an IPv4 address mapped into
// IPv6 keeps hex digits, where netip writes a dotted address.
func browserIP(ip netip.Addr) string {
	if !ip.Is4In6() {
		return ip.String()
	}
	b := ip.As16()
	s := fmt.Sprintf("::ffff:%x:%x", uint16(b[12])<<8|uint16(b[13]), uint16(b[14])<<8|uint16(b[15]))
	if zone := ip.Zone(); zone != "" {
		s += "%" + zone
	}
	return s
}

// String is the origin as a browser serializes it, scheme://host[:port], with
// an IPv6 address in brackets and no port where it is the scheme's own; "" for
// the zero value.
func (o Origin) String() string {
	if o == (Origin{}) {
		return ""
	}
	host := o.host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if o.port != "" {
		host += ":" + o.port
	}
	return (&url.URL{Scheme: o.scheme, Host: host}).String() // escapes a zone
}

// Scheme is "http" or "https", "" for the zero value.
func (o Origin) Scheme() string { return o.scheme }

// Host is the lowercase host name, or the IP address without brackets.
func (o Origin) Host() string { return o.host }

// Port is the port, "" where it is the scheme's own.
func (o Origin) Port() string { return o.port }
