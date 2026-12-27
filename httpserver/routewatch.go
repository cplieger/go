package httpserver

import (
	"net"
	"net/netip"
	"os"
	"syscall"
)

// The rtnetlink multicast groups of linux/rtnetlink.h the route watch joins,
// which syscall does not declare. Link and address changes are joined
// because the kernel can drop a route with no route message of its own.
const (
	rtmgrpLink       = 0x1
	rtmgrpIPv4IfAddr = 0x10
	rtmgrpIPv4Route  = 0x40
	rtmgrpIPv6IfAddr = 0x100
	rtmgrpIPv6Route  = 0x400

	routeGroups = rtmgrpLink | rtmgrpIPv4IfAddr | rtmgrpIPv4Route | rtmgrpIPv6IfAddr | rtmgrpIPv6Route
)

func platformRoutes() (src routeSource, open func() (routeConn, error)) {
	return readRelays, func() (routeConn, error) { return openRouteSocket() }
}

// readRelays reads the default gateways and the host's own addresses, loopback
// left out: only this host itself arrives under one of those.
func readRelays() ([]netip.Addr, error) {
	relays, err := readDefaultGateways(DefaultRouteFile, DefaultIPv6RouteFile)
	if err != nil {
		return nil, err
	}
	own, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	for _, a := range own {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if ip, ok := netip.AddrFromSlice(n.IP); ok && !ip.IsLoopback() {
			relays = append(relays, ip.Unmap())
		}
	}
	return relays, nil
}

// openRouteSocket opens a NETLINK_ROUTE socket joined to routeGroups. It is
// non-blocking so os.NewFile registers it with the runtime poller, where a
// read deadline ends a blocked read.
func openRouteSocket() (*os.File, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_NONBLOCK|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		return nil, os.NewSyscallError("socket", err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: routeGroups}); err != nil {
		_ = syscall.Close(fd)
		return nil, os.NewSyscallError("bind", err)
	}
	return os.NewFile(uintptr(fd), "netlink-route"), nil
}
