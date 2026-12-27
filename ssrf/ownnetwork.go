package ssrf

import (
	"net"
	"net/netip"
	"slices"
)

// interfaceAddrs is a variable so that a test can be in another network.
var interfaceAddrs = net.InterfaceAddrs

// defaultPolicy is the address policy without [WithAddressPolicy].
func defaultPolicy(addr netip.Addr) bool {
	inner, n := carriedIPv4(addr)
	return isPublicAddr(addr) && !ownNetwork(addr) && !slices.ContainsFunc(inner[:n], ownNetwork)
}

// ownNetwork reports whether addr is an address of this machine, or lies in an
// IPv6 network it is part of. At home every device has a public IPv6 address,
// so isPublicAddr cannot tell a neighbor from the internet. What this machine
// does not see, such as the home network from inside a container with a
// network of its own, is not known here.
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
