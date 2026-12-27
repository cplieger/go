package httpserver_test

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

func TestParseProxies(t *testing.T) {
	t.Parallel()
	p := netip.MustParsePrefix
	cases := []struct {
		name        string
		in          []string
		want        []netip.Prefix
		wantIndexes []int
	}{
		{"no entries", nil, nil, nil},
		{"empty entries are skipped", []string{"", "  ", "\t"}, nil, nil},
		{"a bare IPv4 address is a host prefix", []string{"192.168.1.5"}, []netip.Prefix{p("192.168.1.5/32")}, nil},
		{"a bare IPv6 address is a host prefix", []string{"2001:db8::1"}, []netip.Prefix{p("2001:db8::1/128")}, nil},
		{"a single-address IPv4 prefix", []string{"10.0.0.1/32"}, []netip.Prefix{p("10.0.0.1/32")}, nil},
		{"a single-address IPv6 prefix", []string{"2001:db8::1/128"}, []netip.Prefix{p("2001:db8::1/128")}, nil},
		{"an IPv4-mapped single-address prefix is unmapped", []string{"::ffff:10.0.0.1/128"}, []netip.Prefix{p("10.0.0.1/32")}, nil},
		{"an IPv4-mapped address is unmapped", []string{"::ffff:192.0.2.1"}, []netip.Prefix{p("192.0.2.1/32")}, nil},
		{
			"a network is kept, its host bits cut",
			[]string{"10.0.0.0/8", "10.0.0.1", "2001:db8::/32", "10.1.2.3/31", "2001:db8::1/127"},
			[]netip.Prefix{p("10.0.0.0/8"), p("10.0.0.1/32"), p("2001:db8::/32"), p("10.1.2.2/31"), p("2001:db8::/127")},
			nil,
		},
		{
			"an IPv4-mapped network is the IPv4 network it names",
			[]string{"::ffff:10.0.0.0/104", "::ffff:10.0.0.1/128"},
			[]netip.Prefix{p("10.0.0.0/8"), p("10.0.0.1/32")},
			nil,
		},
		{
			"an entry that names everybody is refused by index",
			[]string{"0.0.0.0/0", "10.0.0.1", "::/0", "::ffff:0.0.0.0/96", "::/64", "::/1", "::ffff:0:0/80", "8000::/1"},
			[]netip.Prefix{p("10.0.0.1/32"), p("8000::/1")},
			[]int{0, 2, 3, 4, 5, 6},
		},
		{"surrounding whitespace is trimmed", []string{"  10.0.0.1/32\t"}, []netip.Prefix{p("10.0.0.1/32")}, nil},
		{
			// Zero-based indexes into the input: the valid entry at 1 is
			// absent, and the zoned entries are numbered, never quoted.
			"invalid entries come back by index in input order",
			[]string{"nope", "10.0.0.1", " 999.999.0.0/8", "fe80::1%eth0", "10.0.0.0/33", "fe80::/10%eth0"},
			[]netip.Prefix{p("10.0.0.1/32")},
			[]int{0, 2, 3, 4, 5},
		},
		{
			// A blank element takes an index like any other, which is what a
			// caller mapping an index back to its own configuration depends on.
			"a blank element still takes an index",
			[]string{"10.0.0.1", "", "nope"},
			[]netip.Prefix{p("10.0.0.1/32")},
			[]int{2},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, indexes := httpserver.ParseProxies(tc.in)
			if !slices.Equal(got, tc.want) {
				t.Errorf("prefixes = %v, want %v", got, tc.want)
			}
			if !slices.Equal(indexes, tc.wantIndexes) {
				t.Errorf("invalidIndexes = %v, want %v", indexes, tc.wantIndexes)
			}
		})
	}
}

// A dual-stack listener delivers an IPv4 proxy's RemoteAddr as
// "::ffff:10.0.0.7"; a parsed IPv4 entry must still trust it, or every
// request reads as coming from the proxy.
func TestParseProxiesTrustsBothPeerSpellings(t *testing.T) {
	t.Parallel()
	prefixes, invalid := httpserver.ParseProxies([]string{"10.0.0.7", "192.0.2.1", "::1", "::ffff:172.16.0.9"})
	if len(invalid) != 0 || len(prefixes) != 4 {
		t.Fatalf("ParseProxies = %v, invalid entry indexes %v; want 4 prefixes, none invalid", prefixes, invalid)
	}
	const client = "203.0.113.9"
	cases := []struct {
		name, peer string
		wantClient string
	}{
		{"plain IPv4 peer as a bare host entry", "10.0.0.7", client},
		{"mapped peer against the same entry", "::ffff:10.0.0.7", client},
		{"plain IPv4 peer as a second bare host entry", "192.0.2.1", client},
		{"mapped peer against that bare host entry", "::ffff:192.0.2.1", client},
		{"plain IPv4 peer against a mapped entry", "172.16.0.9", client},
		{"IPv6 loopback entry, canonical spelling", "::1", client},
		{"IPv6 loopback entry, expanded spelling", "0:0:0:0:0:0:0:1", client},
		{"untrusted plain IPv4 peer", "198.51.100.20", "198.51.100.20"},
		{"untrusted mapped peer reads as IPv4", "::ffff:198.51.100.20", "198.51.100.20"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
			r.RemoteAddr = net.JoinHostPort(tc.peer, "5000")
			r.Header.Set("X-Forwarded-For", client)
			if got := httpserver.ClientIP(r, prefixes...); got != tc.wantClient {
				t.Errorf("ClientIP(peer %s) = %q, want %q", tc.peer, got, tc.wantClient)
			}
		})
	}
}
