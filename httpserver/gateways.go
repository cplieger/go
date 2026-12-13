package httpserver

import (
	"errors"
	"io/fs"
	"net/netip"
	"os"
)

// readDefaultGateways reads the default routes' gateway addresses, both
// families, unmapped, from route files in the formats of Linux's
// /proc/net/route and /proc/net/ipv6_route. A malformed line fails the read.
// An absent IPv6 file reads as no IPv6 routes, as on a kernel without IPv6.
func readDefaultGateways(ipv4, ipv6 string) ([]netip.Addr, error) {
	v4, err := os.ReadFile(ipv4)
	if err != nil {
		return nil, err
	}
	v6, err := os.ReadFile(ipv6)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	t, err := parseRouteTable(v4, v6)
	if err != nil {
		return nil, err
	}
	return t.defaultGateways, nil
}
