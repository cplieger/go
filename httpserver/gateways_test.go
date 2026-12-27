package httpserver

import (
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The fixtures follow the kernel's formats: /proc/net/route has a header, and
// little-endian hex addresses; /proc/net/ipv6_route has none.
const (
	routeFixture = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"eth0\t00000000\t012610AC\t0003\t0\t0\t0\t00000000\t0\t0\t0\n" + // default via 172.16.38.1
		"eth0\t0000010A\tFE00000A\t0003\t0\t0\t0\t0000FFFF\t0\t0\t0\n" + // 10.1.0.0/16 via 10.0.0.254
		"eth1\t000A10AC\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n"
	ipv6RouteFixture = "00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000400 00000001 00000000 00000003     eth0\n" +
		"20010db8000000000000000000000000 40 00000000000000000000000000000000 00 fe800000000000000000000000000002 00000400 00000001 00000000 00000003     eth0\n" +
		"fe800000000000000000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001     eth0\n"
)

func writeRouteFiles(t *testing.T, v4, v6 string) (ipv4, ipv6 string) {
	t.Helper()
	dir := t.TempDir()
	ipv4, ipv6 = filepath.Join(dir, "route"), filepath.Join(dir, "ipv6_route")
	for path, text := range map[string]string{ipv4: v4, ipv6: v6} {
		if text == "" {
			continue
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return ipv4, ipv6
}

func TestReadDefaultGatewaysReadsOnlyDefaultRoutes(t *testing.T) {
	ipv4, ipv6 := writeRouteFiles(t, routeFixture, ipv6RouteFixture)
	gws, err := readDefaultGateways(ipv4, ipv6)
	if err != nil {
		t.Fatalf("readDefaultGateways: %v", err)
	}
	if want := []netip.Addr{netip.MustParseAddr("172.16.38.1"), netip.MustParseAddr("fe80::1")}; !slices.Equal(gws, want) {
		t.Errorf("gateways = %v, want %v", gws, want)
	}
}

func TestReadDefaultGatewaysUnmapsAnIPv6NextHop(t *testing.T) {
	ipv4, ipv6 := writeRouteFiles(t, "Iface\tDestination\n",
		"00000000000000000000000000000000 00 00000000000000000000000000000000 00 00000000000000000000ffffac110001 00000400 00000001 00000000 00000003     eth0\n")
	gws, err := readDefaultGateways(ipv4, ipv6)
	if err != nil {
		t.Fatalf("readDefaultGateways: %v", err)
	}
	if want := []netip.Addr{netip.MustParseAddr("172.17.0.1")}; !slices.Equal(gws, want) {
		t.Errorf("gateways = %v, want %v", gws, want)
	}
}

func TestReadDefaultGatewaysWithoutIPv6(t *testing.T) {
	ipv4, ipv6 := writeRouteFiles(t, routeFixture, "")
	gws, err := readDefaultGateways(ipv4, ipv6)
	if err != nil {
		t.Fatalf("readDefaultGateways: %v", err)
	}
	if want := []netip.Addr{netip.MustParseAddr("172.16.38.1")}; !slices.Equal(gws, want) {
		t.Errorf("gateways = %v, want %v", gws, want)
	}
}

func TestReadDefaultGatewaysFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name, v4, v6 string
	}{
		{name: "no IPv4 file", v6: ipv6RouteFixture},
		{name: "a short IPv4 line", v4: routeFixture + "eth0\t00000000\t012610AC\n", v6: ipv6RouteFixture},
		{name: "a bad IPv4 address", v4: routeFixture + "eth0\t00000000\t0126ZZAC\t0003\t0\t0\t0\t00000000\n", v6: ipv6RouteFixture},
		{name: "a short IPv6 line", v4: routeFixture, v6: ipv6RouteFixture + "00000000000000000000000000000000 00\n"},
		{name: "a bad IPv6 next hop", v4: routeFixture, v6: "00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe8000000000000000000000000000zz 00000400 00000001 00000000 00000003     eth0\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ipv4, ipv6 := writeRouteFiles(t, tc.v4, tc.v6)
			if gws, err := readDefaultGateways(ipv4, ipv6); err == nil {
				t.Fatalf("readDefaultGateways = %v, nil; want an error", gws)
			}
			tp, _ := newTrustedProxies(t.Context(), []string{"10.0.0.0/24"}, trustOptions{
				src: func() ([]netip.Addr, error) { return readDefaultGateways(ipv4, ipv6) },
			})
			if live, r := tp.Live(), tp.Refused(); len(live) != 0 || !r.RoutesUnreadable {
				t.Errorf("Live() = %v, Refused() = %+v; want empty and unreadable", live, r)
			}
		})
	}
}

// The host's own addresses are relays beside its gateways: rootless Podman hands
// a published port's clients on under the container's own address.
func TestReadRelaysHoldsTheHostsOwnAddresses(t *testing.T) {
	relays, err := readRelays()
	if err != nil {
		t.Skipf("no readable routes: %v", err)
	}
	own, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range own {
		p, err := netip.ParsePrefix(a.String())
		if err != nil {
			t.Fatal(err)
		}
		if got, want := slices.Contains(relays, p.Addr().Unmap()), !p.Addr().IsLoopback(); got != want {
			t.Errorf("%s is a relay = %v, want %v", p.Addr(), got, want)
		}
	}
}
