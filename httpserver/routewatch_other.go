//go:build !linux

package httpserver

import (
	"errors"
	"net/netip"
)

var errRoutesUnsupported = errors.New("httpserver: the default gateway addresses are read only on Linux")

// platformRoutes off Linux has no route source and no watch, so the set
// trusts no proxy, permanently.
func platformRoutes() (src routeSource, open func() (routeConn, error)) {
	return func() ([]netip.Addr, error) { return nil, errRoutesUnsupported }, nil
}
