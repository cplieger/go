package httpserver

import (
	"context"
	"net/netip"
)

// ParseProxies is parseProxies.
var ParseProxies = parseProxies

// NewTrustedProxiesStatic is a TrustedProxies over fixed relay addresses with no
// route watch.
func NewTrustedProxiesStatic(entries []string, gateways []netip.Addr) *TrustedProxies {
	t, _ := newTrustedProxies(context.Background(), entries, trustOptions{src: staticRoutes(gateways)})
	return t
}

func staticRoutes(gateways []netip.Addr) routeSource {
	unmapped := make([]netip.Addr, len(gateways))
	for i, g := range gateways {
		unmapped[i] = g.Unmap()
	}
	return func() ([]netip.Addr, error) { return unmapped, nil }
}
