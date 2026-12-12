package httpserver

import (
	"context"
	"net/netip"
)

// NewTrustedProxiesStatic is a TrustedProxies over a fixed gateway set with no
// route watch, on every OS.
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
