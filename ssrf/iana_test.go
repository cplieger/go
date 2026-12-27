package ssrf

import (
	"encoding/csv"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"regexp"
	"testing"
)

// The registries of 27 December 2026. To refresh one:
//
//	curl -o testdata/iana-ipv6-special-registry-1.csv https://www.iana.org/assignments/iana-ipv6-special-registry/iana-ipv6-special-registry-1.csv
var ianaFiles = []string{"testdata/iana-ipv4-special-registry-1.csv", "testdata/iana-ipv6-special-registry-1.csv"}

// notAsIANA are the blocks the registry calls globally reachable and this
// package refuses: each is an anycast address that the nearest server answers,
// often one in the own network.
var notAsIANA = map[string]bool{
	"192.0.0.9/32": true, "192.0.0.10/32": true,
	"2001:1::1/128": true, "2001:1::2/128": true, "2001:1::3/128": true,
}

// carriesIPv4 are the blocks judged by the IPv4 address inside, which have
// tests of their own.
var carriesIPv4 = map[string]bool{"::ffff:0:0/96": true, "64:ff9b::/96": true, "2001::/32": true, "2002::/16": true}

// Every block of IANA's two registries gets the registry's answer at each door
// an address can come through.
func TestIANASpecialRegistries(t *testing.T) {
	t.Parallel()
	block := regexp.MustCompile(`[0-9a-f.:]+/[0-9]+`)
	for _, name := range ianaFiles {
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := csv.NewReader(f).ReadAll()
		_ = f.Close()
		if err != nil || len(rows) < 20 || rows[0][8] != "Globally Reachable" {
			t.Fatalf("%s: %d rows, %v: not the registry this test reads", name, len(rows), err)
		}
		reachable := map[netip.Prefix]bool{}
		for _, row := range rows[1:] {
			blocks := block.FindAllString(row[0], -1)
			if len(blocks) == 0 {
				t.Errorf("%s: no block is read from %q", name, row[0])
			}
			for _, p := range blocks {
				if !carriesIPv4[p] {
					reachable[netip.MustParsePrefix(p)] = row[8] == "True" && !notAsIANA[p]
				}
			}
		}
		for p := range maps.Keys(reachable) {
			for _, addr := range []netip.Addr{p.Addr(), lastOf(p)} {
				var in netip.Prefix // the narrowest block that holds addr
				for q := range reachable {
					if q.Contains(addr) && (!in.IsValid() || q.Bits() > in.Bits()) {
						in = q
					}
				}
				atEachDoor(t, addr, reachable[in])
			}
		}
	}
}

// Space that no registry lists is not public outside 2000::/3, whatever it
// looks like, and public inside it.
func TestIPv6OutsideTheRegistries(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string]bool{
		"::8.8.8.8":            false, // IPv4-compatible, RFC 4291
		"::ffff:0:7f00:1":      false, // IPv4-translated, RFC 2765
		"::1:0:0:1":            false,
		"100:0:0:2::1":         false,
		"64:ff9b::1:0:808:808": false, // beside the /96 of NAT64
		"1fff:ffff::1":         false,
		"4000::1":              false,
		"e000::1":              false,
		"fec0::1":              false, // site-local, RFC 3879
		"2001:5::1":            false, // lent to an experiment until 2019, RFC 7954
		"2001:1ff:ffff::1":     false,
		"3ffe::1":              false, // 6bone, RFC 3701
		"2001:200::1":          true,
		"2001:4860:4860::8888": true,
		"2606:4700:4700::1111": true,
		"3ffd:ffff::1":         true,

		// The forms that carry an IPv4 address.
		"64:ff9b::808:808":          true,
		"64:ff9b::a00:1":            false,
		"::ffff:8.8.8.8":            true,
		"::ffff:10.0.0.1":           false,
		"2002:808:808::1":           true,
		"2002:a00:1::1":             false,
		"2001:0:808:808::f7f7:f7f7": true,
		"2001:0:808:808::f5ff:fffe": false, // the client is 10.0.0.1
		"2001:0:a00:1::f7f7:f7f7":   false, // the server is 10.0.0.1
	} {
		atEachDoor(t, netip.MustParseAddr(addr), want)
	}
}

func lastOf(p netip.Prefix) netip.Addr {
	b := p.Addr().AsSlice()
	for i := p.Bits(); i < len(b)*8; i++ {
		b[i/8] |= 0x80 >> (i % 8)
	}
	a, _ := netip.AddrFromSlice(b)
	return a
}

func atEachDoor(t *testing.T, addr netip.Addr, want bool) {
	t.Helper()
	target := netip.AddrPortFrom(addr, 443).String()
	quiet := slog.New(slog.DiscardHandler)
	network := "tcp4"
	if addr.Is6() {
		network = "tcp6"
	}
	_, resolveErr := resolveAndValidate(t.Context(), &mockResolver{ips: []netip.Addr{addr}}, isPublicAddr, quiet, "app.example", KindNonPublicIP)
	control := safeControl(isPublicAddr, map[uint16]struct{}{443: {}}, quiet)
	for door, got := range map[string]bool{
		"IsPublicAddr": IsPublicAddr(addr),
		"ValidateURL":  ValidateURL("https://"+target+"/") == nil,
		"the resolver": resolveErr == nil,
		"the dialer":   control(t.Context(), network, target, nil) == nil,
	} {
		if got != want {
			t.Errorf("%s at %s: public is %v, want %v", addr, door, got, want)
		}
	}
}
