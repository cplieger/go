package webhook

import (
	"cmp"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/go/core/errcode"
)

// The two schemes of an address.
const (
	plain  = "http"
	secure = "https"
)

// Reach says how far a webhook may go. The zero value is public addresses, by
// https alone.
type Reach struct {
	// Servers are how an address at home may begin, as [CheckServer] takes them.
	// Only a server named here may be on this machine.
	Servers []string
	// Home allows any server at home: for an admin's own webhook, or a tool
	// without people. A name goes to [Config.Proxy] as it is, and the proxy
	// decides which address it leads to.
	Home bool
}

// CheckServer judges one entry of [Reach.Servers]: an http or https address
// with an optional path, such as "http://ha.lan:8123/api/webhook/". It allows
// every address that begins with it, path segment by path segment.
func CheckServer(entry string) error {
	u, ok := parseAddress(entry)
	if !ok || u.RawQuery != "" || hidesSlash(u) {
		return errcode.FieldErrors{{Path: "server", Code: errcode.FieldMalformed}}
	}
	return nil
}

// atHome reports whether u may be a server at home.
func (r Reach) atHome(u *url.URL) bool { return r.Home || r.names(u) }

// names reports whether an entry of Servers allows u.
func (r Reach) names(u *url.URL) bool {
	if hidesSlash(u) {
		return false
	}
	for _, s := range r.Servers {
		e, ok := parseAddress(s)
		if ok && e.RawQuery == "" && !hidesSlash(e) && e.Scheme == u.Scheme && port(e) == port(u) &&
			strings.EqualFold(e.Hostname(), u.Hostname()) && beginsWith(u.EscapedPath(), e.EscapedPath()) {
			return true
		}
	}
	return false
}

// hidesSlash reports a slash that is escaped, or anything escaped twice, which
// some servers undo: such a path may leave the beginning an admin allowed.
func hidesSlash(u *url.URL) bool {
	low := strings.ToLower(u.EscapedPath())
	return strings.Contains(low, "%2f") || strings.Contains(low, "%5c") || strings.Contains(u.Path, "%")
}

func beginsWith(path, start string) bool {
	start = cmp.Or(start, "/")
	rest, ok := strings.CutPrefix(cmp.Or(path, "/"), start)
	return ok && (rest == "" || rest[0] == '/' || strings.HasSuffix(start, "/"))
}

func port(u *url.URL) uint16 {
	if n, err := strconv.ParseUint(u.Port(), 10, 16); err == nil {
		return uint16(n)
	}
	if u.Scheme == plain {
		return 80
	}
	return 443
}

// parseAddress reads an address as it stands. It refuses what a server and a
// check could read in two ways: a user name, a fragment, a dot segment, a turned
// slash.
func parseAddress(s string) (*url.URL, bool) {
	if s == "" || s != line(s) || strings.ContainsAny(s, `\# {}`) {
		return nil, false
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != plain && u.Scheme != secure || u.User != nil || !validHost(u) {
		return nil, false
	}
	if u.Path != line(u.Path) {
		return nil, false
	}
	for seg := range strings.SplitSeq(u.Path, "/") {
		// Some servers drop what follows a ";", and blanks.
		seg, _, _ = strings.Cut(seg, ";")
		if seg = strings.TrimSpace(seg); seg == "." || seg == ".." {
			return nil, false
		}
	}
	return u, true
}

var hostPattern = regexp.MustCompile(`^([A-Za-z0-9._-]+|[0-9A-Fa-f:.]+)$`)

// validHost wants a name or an address without a zone, and a port that is one.
func validHost(u *url.URL) bool {
	if !hostPattern.MatchString(u.Hostname()) || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if u.Port() == "" {
		return true
	}
	n, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && n > 0
}

// carrier is the range providers and private networks such as Tailscale and
// NetBird give out (RFC 6598).
var carrier = netip.MustParsePrefix("100.64.0.0/10")

// cloudKeys are where clouds hand out a machine's keys inside a range that
// counts as private: Amazon, Google and Alibaba.
var cloudKeys = []netip.Prefix{
	netip.MustParsePrefix("fd00:ec2::/32"), netip.MustParsePrefix("fd20:ce::254/128"), netip.MustParsePrefix("100.100.100.200/32"),
}

// givesKeys reports whether a cloud may hand out keys at addr: a link's own
// addresses, 169.254.169.254 among them, and cloudKeys.
func givesKeys(addr netip.Addr) bool {
	return addr.IsLinkLocalUnicast() || slices.ContainsFunc(cloudKeys, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// isHome reports whether addr belongs to a private network.
func isHome(addr netip.Addr) bool {
	return (addr.IsPrivate() || carrier.Contains(addr)) && !givesKeys(addr)
}

// isOwn reports whether addr is one of this machine's. Nothing known is a yes.
func isOwn(addr netip.Addr) bool {
	own, err := net.InterfaceAddrs()
	return err != nil || addr.IsLoopback() || slices.ContainsFunc(own, func(a net.Addr) bool {
		p, err := netip.ParsePrefix(a.String())
		return err == nil && p.Addr().Unmap() == addr
	})
}
