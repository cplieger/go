package ssrf

import (
	"net"
	"net/netip"
)

// refused4 and refused6 are the ranges with no public server in them that
// net/netip does not know by itself.
var (
	refused4 = prefixes(
		"0.0.0.0/8",       // this host, RFC 6890
		"100.64.0.0/10",   // shared address space, RFC 6598
		"192.0.0.0/24",    // IETF protocol assignments, RFC 6890
		"192.0.2.0/24",    // documentation, RFC 5737
		"192.88.99.0/24",  // old 6to4 relay, RFC 7526
		"198.18.0.0/15",   // benchmarks, RFC 2544
		"198.51.100.0/24", // documentation, RFC 5737
		"203.0.113.0/24",  // documentation, RFC 5737
		"240.0.0.0/4",     // reserved, RFC 1112
	)
	refused6 = prefixes(
		"2001:2::/48",   // benchmarks, RFC 5180
		"2001:10::/28",  // old ORCHID, RFC 4843
		"2001:db8::/32", // documentation, RFC 3849
		"3fff::/20",     // documentation, RFC 9637
	)
	// global6 is the only IPv6 space given out for public addresses. What lies
	// outside it (site-local, unique local, SRv6, local NAT64, space nobody has)
	// is refused without a list to keep.
	global6 = netip.MustParsePrefix("2000::/3")

	// These carry an IPv4 address that decides where the packet ends.
	nat64     = netip.MustParsePrefix("64:ff9b::/96") // RFC 6052
	sixToFour = netip.MustParsePrefix("2002::/16")    // RFC 3056
	teredo    = netip.MustParsePrefix("2001::/32")    // RFC 4380
)

func prefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		out[i] = netip.MustParsePrefix(s)
	}
	return out
}

// IsPublicAddr reports whether addr is an address of the public internet. An
// IPv6 address that carries an IPv4 address inside (mapped, NAT64, 6to4,
// Teredo) is judged by that one too. An address with a zone is not public.
func IsPublicAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	if addr.Is4() {
		return !within(refused4, addr)
	}
	b := addr.As16()
	switch {
	case nat64.Contains(addr):
		return embeddedIsPublic(b[12:])
	case sixToFour.Contains(addr):
		return embeddedIsPublic(b[2:])
	case teredo.Contains(addr):
		// Bytes 4 to 7 are the server; the client is stored inverted.
		client := []byte{^b[12], ^b[13], ^b[14], ^b[15]}
		return embeddedIsPublic(b[4:]) && embeddedIsPublic(client)
	}
	return global6.Contains(addr) && !within(refused6, addr)
}

// interfaceAddrs is a variable so that a test can be in another network.
var interfaceAddrs = net.InterfaceAddrs

// ownNetwork reports whether addr is an address of this machine, or lies in an
// IPv6 network it is part of: at home every device has a public IPv6 address,
// and only the network it lies in tells that it is a neighbor. What this
// machine cannot see, such as the home network from inside a container of its
// own network, is not known here.
func ownNetwork(addr netip.Addr) bool {
	own, err := interfaceAddrs()
	if err != nil {
		return true // nothing is known, so nothing is vouched for
	}
	for _, a := range own {
		p, err := netip.ParsePrefix(a.String())
		if err != nil {
			continue
		}
		mine := p.Addr().Unmap()
		if mine == addr || mine.Is6() && addr.Is6() && p.Bits() >= 48 && p.Contains(addr) {
			return true
		}
	}
	return false
}

func within(list []netip.Prefix, addr netip.Addr) bool {
	for _, p := range list {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func embeddedIsPublic(b []byte) bool {
	return IsPublicAddr(netip.AddrFrom4([4]byte(b[:4])))
}
