package httpserver

import "net/netip"

// ReadDefaultGateways is the host's default gateway set as the route watch
// reads it, from the Linux route files.
func ReadDefaultGateways() ([]netip.Addr, error) {
	return readDefaultGateways(DefaultRouteFile, DefaultIPv6RouteFile)
}
