package httpserver

import (
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// schemeHTTPS is the one scheme an authority-list entry may name.
const schemeHTTPS = "https"

// Authorities is the validated authority list: the public URLs and aliases an
// app is reached by, each kept as the origin it stands for, and the Host
// policy built from their hosts. It is immutable; a host-list save builds a
// new one with NewAuthorities.
type Authorities struct {
	policy  *HostPolicy
	origins []string
	entries []authorityEntry
}

// authorityEntry is one admitted entry: its host as stored (a lowercase name,
// an IPv4 address or a bracketed IPv6 address), the port its origin keeps ("" for
// 443) and the address when the host is an IP literal.
type authorityEntry struct {
	ip   netip.Addr
	host string
	port string
}

// AuthorityRefusals holds the positions NewAuthorities refused in each list,
// ascending and zero-based, never their text, and the instant it ran.
type AuthorityRefusals struct {
	// Since is the instant NewAuthorities ran, in UTC, whole seconds.
	Since               time.Time
	PublicURLs, Aliases []int
}

// NewAuthorities builds the authority list from an app's public URLs and its
// owner's aliases, each an https URL; an alias is an origin alone, with no path
// beyond "/", query or fragment. An entry outside that grammar is refused by
// position, and a blank one is skipped but keeps its index. The Host policy
// admits every listed host and, by themselves, every IP literal and localhost;
// no option can turn either off.
func NewAuthorities(publicURLs, aliases []string) (*Authorities, AuthorityRefusals) {
	refusals := AuthorityRefusals{Since: time.Now().UTC().Truncate(time.Second)}
	a := &Authorities{}
	add := func(list []string, alias bool) (refused []int) {
		for i, raw := range list {
			s := strings.TrimSpace(raw)
			if s == "" {
				continue
			}
			e, ok := parseAuthorityEntry(s, alias)
			if !ok {
				refused = append(refused, i)
				continue
			}
			a.add(e)
		}
		return refused
	}
	refusals.PublicURLs = add(publicURLs, false)
	refusals.Aliases = add(aliases, true)
	hosts := make([]string, len(a.entries))
	for i, e := range a.entries {
		hosts[i] = e.host
	}
	a.policy = newHostPolicy(&hostPolicyConfig{ipLiteralHosts: true, localhost: true})
	a.policy.admit(hosts)
	return a, refusals
}

// add appends e unless an entry with its host and port is already listed.
func (a *Authorities) add(e authorityEntry) {
	for _, have := range a.entries {
		if have.host == e.host && have.port == e.port {
			return
		}
	}
	a.entries = append(a.entries, e)
	a.origins = append(a.origins, schemeHTTPS+"://"+e.authority())
}

// authority is the entry's host with its port when it keeps one.
func (e authorityEntry) authority() string {
	if e.port == "" {
		return e.host
	}
	return e.host + ":" + e.port
}

// parseAuthorityEntry admits s only inside the origin grammar, which net/url
// and a browser's URL parser read the same way.
func parseAuthorityEntry(s string, alias bool) (authorityEntry, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != schemeHTTPS || u.Opaque != "" || u.User != nil || strings.Contains(s, "#") {
		return authorityEntry{}, false
	}
	if alias && (u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.ForceQuery) {
		return authorityEntry{}, false
	}
	port, ok := originPort(u.Port(), strings.HasSuffix(u.Host, ":"))
	if !ok {
		return authorityEntry{}, false
	}
	host, ip, ok := originHost(u.Host, u.Hostname())
	if !ok {
		return authorityEntry{}, false
	}
	return authorityEntry{ip: ip, host: host, port: port}, true
}

// originPort admits no port or 1 to 65535 in decimal with no leading zero, and
// drops 443, the scheme's default, as a browser's Origin does. emptyPort is a
// host ending in ":", which url.Parse reads as no port.
func originPort(p string, emptyPort bool) (string, bool) {
	if p == "" {
		return "", !emptyPort
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != p {
		return "", false
	}
	if n == 443 {
		return "", true
	}
	return p, true
}

// originHost reads hostport's host as an IP literal (IPv4, or IPv6 in
// brackets, neither zoned nor IPv4-mapped) in its canonical text, or as an
// ASCII LDH name, lowercased.
func originHost(hostport, host string) (string, netip.Addr, bool) {
	if strings.HasPrefix(hostport, "[") {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() || ip.Zone() != "" || ip.Is4In6() {
			return "", netip.Addr{}, false
		}
		return "[" + ip.String() + "]", ip, true
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		if !ip.Is4() {
			return "", netip.Addr{}, false
		}
		return ip.String(), ip, true
	}
	name := lowerASCIIString(host)
	if !ldhName(name) {
		return "", netip.Addr{}, false
	}
	return name, netip.Addr{}, true
}

// ldhName reports whether name is lowercase ASCII letters, digits and hyphens
// in dot-separated labels of 1 to 63 octets, none starting or ending with a
// hyphen, at most 253 octets, and its last label not one a browser's host
// parser reads as IPv4 (WHATWG URL Standard 3.5, "ends in a number checker").
func ldhName(name string) bool {
	if name == "" || len(name) > 253 {
		return false
	}
	labels := strings.Split(name, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := range len(l) {
			if c := l[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return !endsInANumber(labels[len(labels)-1])
}

// endsInANumber reports whether label is all digits, or 0x followed by zero
// or more hex digits.
func endsInANumber(label string) bool {
	if hex, ok := strings.CutPrefix(label, "0x"); ok {
		return strings.Trim(hex, "0123456789abcdef") == ""
	}
	return strings.Trim(label, "0123456789") == ""
}

// hostPolicy is the Host policy the list builds.
func (a *Authorities) hostPolicy() *HostPolicy { return a.policy }

// originList is every admitted entry's origin, in list order, public URLs
// first, as CrossOrigin's Origins reads them.
func (a *Authorities) originList() []string {
	return append([]string(nil), a.origins...)
}

// sanInputs are the names and addresses the entries name, for the serving
// certificate; the list's by-itself admissions are not among them.
func (a *Authorities) sanInputs() (names []string, ips []netip.Addr) {
	for _, e := range a.entries {
		switch {
		case e.ip.IsValid():
			if !slices.Contains(ips, e.ip) {
				ips = append(ips, e.ip)
			}
		case !slices.Contains(names, e.host):
			names = append(names, e.host)
		}
	}
	return names, ips
}

// match is the entry a request's Host matched, its host with its port when it
// keeps one: the entry whose port is the Host's, else the first with its host,
// else the IP literal or localhost the list admits by itself. "" and false
// when the Host is malformed or not admitted by name.
func (a *Authorities) match(hostport string) (string, bool) {
	canon := wireAuthority(hostport)
	if canon == "" {
		return "", false
	}
	port := hostPort(hostport)
	var first string
	for _, e := range a.entries {
		if CanonicalHost(e.host) != canon {
			continue
		}
		if e.port == port {
			return e.authority(), true
		}
		if first == "" {
			first = e.authority()
		}
	}
	if first != "" {
		return first, true
	}
	if canon == localhostName {
		return canon, true
	}
	if ip, err := netip.ParseAddr(canon); err == nil && ip.Zone() == "" {
		if ip.Is6() && !ip.Is4In6() {
			return "[" + ip.String() + "]", true
		}
		return ip.Unmap().String(), true
	}
	return "", false
}

// hostPort is the port of a wire authority, "" for none or 443.
func hostPort(hostport string) string {
	i := strings.LastIndexByte(hostport, ':')
	if i < 0 || strings.HasSuffix(hostport, "]") {
		return ""
	}
	if p := hostport[i+1:]; p != "443" {
		return p
	}
	return ""
}
