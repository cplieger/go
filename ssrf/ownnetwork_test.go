package ssrf

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
)

// always is a resolver that knows one address.
type always string

func (a always) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr(string(a))}, nil
}

// At home every device has a public IPv6 address. A name that leads to a
// neighbor is refused all the same, one that leads elsewhere is not.
func TestOwnNetwork(t *testing.T) {
	was := interfaceAddrs
	defer func() { interfaceAddrs = was }()
	interfaceAddrs = func() ([]net.Addr, error) {
		var own []net.Addr
		for _, s := range []string{"127.0.0.1/8", "192.168.1.7/24", "2a02:1234:5678:1::7/64", "fe80::1/64", "8.8.4.4/20", "::1/128"} {
			ip, n, err := net.ParseCIDR(s)
			if err != nil {
				t.Fatal(err)
			}
			own = append(own, &net.IPNet{IP: ip, Mask: n.Mask})
		}
		return own, nil
	}
	for address, want := range map[string]bool{
		"2a02:1234:5678:1::7":    true, // itself
		"2a02:1234:5678:1::abcd": true, // a neighbor
		"2a02:1234:5678:2::7":    false,
		"8.8.4.4":                true,  // itself
		"8.8.4.5":                false, // somebody else in the data center
		"1.1.1.1":                false,
	} {
		if got := ownNetwork(netip.MustParseAddr(address)); got != want {
			t.Errorf("ownNetwork(%s) = %v, want %v", address, got, want)
		}
	}
	// A gateway sends a packet for one of these on to the IPv4 address inside.
	for address, want := range map[string]bool{
		"64:ff9b::8.8.4.4":          false, // itself
		"64:ff9b::8.8.4.5":          true,
		"2002:808:404::1":           false,
		"2002:808:405::1":           true,
		"2001:0:101:101::f7f7:fbfb": false, // the client is 8.8.4.4
		"2001:0:808:404::fefe:fefe": false, // the server is 8.8.4.4
		"2001:0:101:101::f7f7:fbfa": true,
	} {
		if got := defaultPolicy(netip.MustParseAddr(address)); got != want {
			t.Errorf("defaultPolicy(%s) = %v, want %v", address, got, want)
		}
	}
	tr := SafeTransport(WithResolver(always("2a02:1234:5678:1::abcd")))
	_, err := tr.DialContext(t.Context(), "tcp", "neighbor.example:443")
	if e, ok := errors.AsType[*Error](err); !ok || e.Kind != KindNonPublicIP {
		t.Errorf("a name that leads to a neighbor: %v, want it refused", err)
	}
	interfaceAddrs = func() ([]net.Addr, error) { return nil, errors.New("not allowed") }
	if !ownNetwork(netip.MustParseAddr("1.1.1.1")) {
		t.Error("an address was vouched for although the own ones are not known")
	}
}
