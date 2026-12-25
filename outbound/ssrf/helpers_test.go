package ssrf

import (
	"context"
	"log/slog"
	"net"
	"syscall"
)

func newGuard(policy AddressPolicy, ports map[uint16]bool, logger *slog.Logger) *guard {
	return &guard{policy: policy, denyKind: KindNonPublicIP, ports: ports, logger: logger}
}

// safeDialContext is a transport's direct dial with these parts.
func safeDialContext(d *net.Dialer, policy AddressPolicy, r Resolver, ports map[uint16]bool, logger *slog.Logger) func(context.Context, string, string) (net.Conn, error) {
	g := newGuard(policy, ports, logger)
	g.dialer, g.resolver = *d, r
	return g.dial
}

// safeControl is the hook that checks the address of a socket.
func safeControl(policy AddressPolicy, ports map[uint16]bool, logger *slog.Logger) func(context.Context, string, string, syscall.RawConn) error {
	return newGuard(policy, ports, logger).checkSocket
}

// validateURL checks raw under the https-only policy.
func validateURL(raw string) error { return URLPolicy{}.Validate(raw) }

// Values the test servers speak SOCKS5 with.
const (
	schemeSOCKS5     = "socks5"
	socksUserPassVer = 1
	socksCmdConnect  = 1
)

var controlPorts = map[uint16]bool{443: true}
