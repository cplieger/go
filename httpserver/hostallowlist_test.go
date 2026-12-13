package httpserver_test

import (
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

func TestCanonicalHost(t *testing.T) {
	// A 63-byte label — the DNS maximum, and the longest one the grammar
	// accepts. Spelled out rather than computed so the case carries its own
	// expectation; each decade ends in 9, so the length is countable by eye.
	const maxLabel = "a123456789b123456789c123456789d123456789e123456789f123456789g12"

	cases := []struct {
		name, in, want string
	}{
		{"bare host", "example.com", "example.com"},
		{"host with port", "example.com:9848", "example.com"},
		{"highest port", "example.com:65535", "example.com"},
		{"uppercase + trailing dot", "Webterm.Example.COM.", "webterm.example.com"},
		{"trailing dot with port", "example.com.:443", "example.com"},
		{"underscore label (compose service name)", "my_service:9848", "my_service"},
		{"punycode a-label", "xn--wbterm-bva.example", "xn--wbterm-bva.example"},
		{"letter and digit range edges", "z0.example", "z0.example"},
		{"longest label", maxLabel + ".example", maxLabel + ".example"},
		{"ipv4", "192.168.1.5", "192.168.1.5"},
		{"ipv4 with port", "192.168.1.5:443", "192.168.1.5"},
		{"ipv6 bracketed with port", "[::1]:9848", "::1"},
		{"ipv6 bracketed without port", "[::1]", "::1"},
		{"ipv6 expanded spelling", "0:0:0:0:0:0:0:1", "::1"},
		{"v4-mapped v6 collapses to ipv4", "[::ffff:192.168.1.5]:443", "192.168.1.5"},
		{"trailing-dot fqdn", "localhost.", "localhost"},

		// Malformed authorities are rejected, never repaired onto a plausible
		// allowlist key, which would widen an exact-match gate.
		{"lone port is empty", ":9848", ""},
		// An unbracketed colon-bearing value can only be an address, and no
		// address carries an FQDN dot — that dot belongs to the DNS-name and
		// IPv4 shapes. Stripping it here instead of refusing would admit this
		// wire value as the "::1" allowlist key.
		{"ipv6 literal with a trailing dot", "::1.", ""},
		{"empty is empty", "", ""},
		{"empty brackets", "[]", ""},
		{"stray bracket + colon", "[:", ""},
		{"bracketed non-ip", "[a:b]", ""},
		{"bracketed hostname", "[allowed.example]", ""},
		{"bracketed ipv4 (brackets are v6-only)", "[127.0.0.1]", ""},
		{"interior bracket garbage", "allowed[.]example", ""},
		{"multi-colon port garbage", "allowed.example:garbage:443", ""},
		{"double port", "example.com:1:2", ""},
		{"empty port", "example.com:", ""},
		{"port out of range", "example.com:99999", ""},
		{"port one over the top", "example.com:65536", ""},
		{"label one byte over the maximum", maxLabel + "h.example", ""},
		{"double trailing dot", "example.com..", ""},
		{"empty label", ".example.com", ""},
		{"leading-zero ipv4 is not repaired", "127.0.0.001", ""},
		{"octal-looking ipv4", "0177.0.0.1", ""},
		{"all-numeric dotted non-ip", "1.2.3.4.5", ""},
		{"non-ascii name (use punycode)", "wébterm.example", ""},

		// The case-fold laundering class: under Unicode simple case mapping
		// (strings.ToLower) U+0130 maps to "i" and U+212A to "k", the only
		// runes that land in validHostname's byte class (measured on Unicode
		// 15 and 17). A canonicalizer built on that fold turns each of these
		// into an ASCII key an allowlist could hold; the fold is ASCII-only,
		// so they reject.
		{"kelvin sign does not launder to k", "\u212Aibana.example", ""},
		{"dotted capital I does not launder to i", "k\u0130bana.example", ""},
		{"both laundering runes", "\u212A\u0130.example", ""},
		{"laundering rune with a valid port", "\u212Aibana.example:443", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httpserver.CanonicalHost(tc.in); got != tc.want {
				t.Errorf("CanonicalHost(%q) = %q, want %q", tc.in, got, tc.want)
			}
			// Idempotence: a canonical value canonicalizes to itself.
			if got := httpserver.CanonicalHost(tc.want); got != tc.want {
				t.Errorf("CanonicalHost not idempotent: CanonicalHost(%q) = %q, want %q", tc.want, got, tc.want)
			}
		})
	}
}

// TestLoopbackRequest pins the composite predicate's contract: both legs
// required, forwarded headers ignored in BOTH directions, and fail-closed on
// anything unparseable in either leg. The motivating case — a REMOTE peer
// sending Host: localhost — is asserted explicitly, since it is the request a
// peer-only gate (and, per the subtest below, a Host allowlist) admits.
func TestLoopbackRequest(t *testing.T) {
	// The request URL is a fixed placeholder; the predicate reads req.Host,
	// assigned raw so malformed wire values reach it unrepaired (building a URL
	// from them would panic in NewRequest before the predicate ran).
	build := func(host, remoteAddr string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "http://placeholder/x", http.NoBody)
		req.Host = host
		req.RemoteAddr = remoteAddr
		return req
	}

	cases := []struct {
		name, host, remoteAddr string
		want                   bool
	}{
		// Both legs loopback: the in-container caller this gate exists for.
		{"ipv4 peer + ipv4 Host", "127.0.0.1:9848", "127.0.0.1:5000", true},
		{"ipv4 peer + localhost name (the documented curl shape)", "localhost:9848", "127.0.0.1:5000", true},
		{"portless name Host", "localhost", "127.0.0.1:5000", true},
		{"portless ipv4 Host", "127.0.0.1", "127.0.0.1:5000", true},
		{"case-folded name Host", "LocalHost:9848", "127.0.0.1:5000", true},
		{"trailing-dot fqdn Host", "localhost.:9848", "127.0.0.1:5000", true},
		{"127/8 is loopback, not just 127.0.0.1", "127.9.9.9:9848", "127.0.0.5:5000", true},
		{"bracketed ipv6 Host + ipv6 peer", "[::1]:9848", "[::1]:5000", true},
		{"bare ipv6 Host refused as malformed", "::1", "[::1]:5000", false},
		{"bare expanded ipv6 spelling refused", "0:0:0:0:0:0:0:1", "[::1]:5000", false},
		{"bracketed expanded ipv6 spelling", "[0:0:0:0:0:0:0:1]", "[::1]:5000", true},
		{"v4-mapped bracketed ipv6 Host", "[::ffff:127.0.0.1]:9848", "127.0.0.1:5000", true},

		// The Host leg alone refusing. A DNS-rebound page reaches a same-host
		// server with a LOOPBACK socket peer and the attacker's own name in
		// Host, so dropping this leg reopens CWE-346.
		{"loopback peer + attacker Host", "attacker.evil:9848", "127.0.0.1:5000", false},
		{"loopback peer + LAN name Host", "kiro.lan", "127.0.0.1:5000", false},
		{"loopback peer + decorated name Host", "localhost.evil.example", "127.0.0.1:5000", false},
		{"loopback peer + decorated literal Host", "127.0.0.1.evil.example", "127.0.0.1:5000", false},

		// The peer leg alone refusing — THE motivating case. A remote client
		// can put anything in Host, so a Host-only decision admits it.
		{"remote peer + Host localhost", "localhost:9848", "203.0.113.9:5000", false},
		{"remote peer + Host 127.0.0.1", "127.0.0.1:9848", "203.0.113.9:5000", false},
		{"remote peer + Host [::1]", "[::1]:9848", "[2001:db8::1]:5000", false},
		{"remote peer + remote Host", "webterm.example.com:9848", "203.0.113.9:5000", false},

		// Unparseable RemoteAddr fails closed: a portless or malformed value
		// would otherwise let a non-stdlib caller widen the gate.
		{"portless peer", "localhost:9848", "127.0.0.1", false},
		{"empty peer", "localhost:9848", "", false},
		{"non-address peer", "localhost:9848", "not-an-addr", false},
		{"non-ip peer host", "localhost:9848", "not-an-ip:1234", false},
		{"unbracketed ipv6 peer (too many colons)", "localhost:9848", "::1:5000", false},
		{"zoned loopback peer", "localhost:9848", "[::1%lo]:5000", false},

		// Unparseable or empty Host fails closed: CanonicalHost returns "",
		// which names nothing, and is never repaired into a match.
		{"empty Host", "", "127.0.0.1:5000", false},
		{"Host with garbage port", "127.0.0.1:garbage", "127.0.0.1:5000", false},
		{"bracketed name Host (brackets are ipv6-only)", "[localhost]", "127.0.0.1:5000", false},
		{"multi-colon port Host", "localhost:garbage:443", "127.0.0.1:5000", false},
		{"double trailing dot Host", "localhost..", "127.0.0.1:5000", false},
		{"pasted url Host", "http://localhost:9848/x", "127.0.0.1:5000", false},
		{"leading-zero literal Host is not repaired", "127.0.0.001:9848", "127.0.0.1:5000", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httpserver.LoopbackRequest(build(tc.host, tc.remoteAddr)); got != tc.want {
				t.Errorf("LoopbackRequest(Host %q, peer %q) = %v, want %v", tc.host, tc.remoteAddr, got, tc.want)
			}
		})
	}

	// Forwarded headers are client-controlled, so they must not admit, and a
	// provenance deny is the app's to compose around this predicate, so they
	// must not refuse.
	t.Run("forwarded headers change nothing", func(t *testing.T) {
		forwarded := map[string]string{
			"X-Forwarded-For":  "127.0.0.1",
			"X-Forwarded-Host": "localhost",
			"Forwarded":        "for=127.0.0.1;host=localhost",
		}
		cases := []struct {
			name, host, remoteAddr string
			want                   bool
		}{
			{"cannot refuse an admitted request", "localhost:9848", "127.0.0.1:5000", true},
			{"cannot admit a remote peer", "localhost:9848", "203.0.113.9:5000", false},
			{"cannot admit a rebound Host", "attacker.evil:9848", "127.0.0.1:5000", false},
			{"cannot admit a malformed peer", "localhost:9848", "127.0.0.1", false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				for name, value := range forwarded {
					req := build(tc.host, tc.remoteAddr)
					req.Header.Set(name, value)
					if got := httpserver.LoopbackRequest(req); got != tc.want {
						t.Errorf("%s: %s = %q changed the verdict to %v, want %v", tc.name, name, value, got, tc.want)
					}
				}
				// All three at once, in case a future implementation reads them
				// only in combination.
				req := build(tc.host, tc.remoteAddr)
				for name, value := range forwarded {
					req.Header.Set(name, value)
				}
				if got := httpserver.LoopbackRequest(req); got != tc.want {
					t.Errorf("%s: all forwarded headers set changed the verdict to %v, want %v", tc.name, got, tc.want)
				}
			})
		}
	})

	// HostPolicy checks its Host-only allowlist before the loopback exemption,
	// so allowing "localhost" admits a remote caller sending Host: localhost,
	// the request LoopbackRequest must refuse.
	t.Run("HostPolicy admits the caller this predicate refuses", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://placeholder/x", http.NoBody)
		req.Host = "localhost:9848"
		req.RemoteAddr = "203.0.113.9:5000" // a REMOTE peer

		for _, exempt := range []bool{false, true} {
			var opts []httpserver.HostAllowlistOption
			if exempt {
				opts = append(opts, httpserver.WithLoopbackExempt(true))
			}
			p, invalid := httpserver.ParseHostEntries([]string{"localhost", "webterm.example.com"}, opts...)
			if len(invalid) != 0 {
				t.Fatalf("unexpected invalid entry indexes: %v", invalid)
			}
			if !p.Allows(req) {
				t.Errorf("WithLoopbackExempt=%v: HostPolicy.Allows refused a remote caller sending an allowlisted Host; the doc comment's rationale for LoopbackRequest is stale", exempt)
			}
		}
		if httpserver.LoopbackRequest(req) {
			t.Error("LoopbackRequest admitted a remote peer sending Host: localhost")
		}
	})
}

// TestHostPolicyRefusesABareIPv6Host pins the strict wire authority: RFC 3986
// section 3.2.2 brackets an IPv6 Host, so a bare one is malformed and refused
// by every admission rule, while the same address in a list entry is accepted.
func TestHostPolicyRefusesABareIPv6Host(t *testing.T) {
	policies := map[string]*httpserver.HostPolicy{
		"listed":     hostPolicy(t, []string{"2001:db8::1", "::1"}),
		"IP literal": hostPolicy(t, nil, httpserver.WithIPLiteralHosts(true)),
		"loopback":   hostPolicy(t, []string{"app.example"}, httpserver.WithLoopbackExempt(true)),
	}
	for name, p := range policies {
		t.Run(name, func(t *testing.T) {
			for host, want := range map[string]bool{
				"2001:db8::1":      false,
				"::1":              false,
				"0:0:0:0:0:0:0:1":  false,
				"::ffff:127.0.0.1": false,
				"[::1]":            true,
				"[::1]:8443":       true,
			} {
				req := httptest.NewRequest(http.MethodGet, "http://placeholder/", http.NoBody)
				req.Host = host
				req.RemoteAddr = "[::1]:5000"
				if got := p.Allows(req); got != want {
					t.Errorf("Allows(Host %q) = %v, want %v", host, got, want)
				}
			}
		})
	}
	listed := hostPolicy(t, []string{"2001:db8::1"})
	req := httptest.NewRequest(http.MethodGet, "http://placeholder/", http.NoBody)
	req.Host = "[2001:db8::1]:443"
	if !listed.Allows(req) {
		t.Error("a bracketed Host of a listed bare-IPv6 entry was refused")
	}
}

// TestLoopbackRequestRefusesABareIPv6Host holds LoopbackRequest to the same
// strict authority, since the ops listener admits by it beside the policy.
func TestLoopbackRequestRefusesABareIPv6Host(t *testing.T) {
	for host, want := range map[string]bool{"::1": false, "0:0:0:0:0:0:0:1": false, "[::1]": true, "[::1]:9190": true} {
		req := httptest.NewRequest(http.MethodGet, "http://placeholder/", http.NoBody)
		req.Host = host
		req.RemoteAddr = "[::1]:5000"
		if got := httpserver.LoopbackRequest(req); got != want {
			t.Errorf("LoopbackRequest(Host %q) = %v, want %v", host, got, want)
		}
	}
}

// TestHostPolicyLocalhostByItself pins the unexported localhost rule: the name
// localhost, in any spelling CanonicalHost folds, from any peer, and nothing
// that only starts with it.
func TestHostPolicyLocalhostByItself(t *testing.T) {
	with := hostPolicy(t, nil, httpserver.WithLocalhost())
	without := hostPolicy(t, nil)
	for host, want := range map[string]bool{
		"localhost": true, "localhost:8443": true, "LOCALHOST.": true,
		"localhost.example": false, "127.0.0.1": false, "xlocalhost": false,
	} {
		req := httptest.NewRequest(http.MethodGet, "http://placeholder/", http.NoBody)
		req.Host = host
		req.RemoteAddr = "203.0.113.9:5000"
		if got := with.Allows(req); got != want {
			t.Errorf("with the rule, Allows(Host %q) = %v, want %v", host, got, want)
		}
		if without.Allows(req) {
			t.Errorf("without the rule, Allows(Host %q) = true, want false", host)
		}
	}
}

// hostPolicy parses entries, failing the test on a refused one.
func hostPolicy(t *testing.T, entries []string, opts ...httpserver.HostAllowlistOption) *httpserver.HostPolicy {
	t.Helper()
	p, invalid := httpserver.ParseHostEntries(entries, opts...)
	if len(invalid) > 0 {
		t.Fatalf("ParseHostEntries(%q) refused %v", entries, invalid)
	}
	return p
}

func TestParseHostEntries(t *testing.T) {
	cases := []struct {
		name        string
		entries     []string
		wantActive  bool
		wantSize    int
		wantIndexes []int
	}{
		{"nil is active", nil, true, 0, nil},
		{"all blank is active", []string{"  ", "", " \t "}, true, 0, nil},
		{"valid entries", []string{"localhost", "192.168.1.5", "Webterm.Example.COM."}, true, 3, nil},
		{"duplicate canonicalizes to one", []string{"example.com", "EXAMPLE.com:80", "example.com."}, true, 1, nil},
		{"pasted url reported by index, gate active", []string{"http://example.com"}, true, 0, []int{0}},
		{"lone port reported by index, gate active", []string{":9848"}, true, 0, []int{0}},
		// The indexes are zero-based indexes into entries, so the valid entry
		// at 0 is absent and the trailing blank at 3 is not refused.
		{"mixed valid and invalid", []string{"good.example", "bad/entry", ":80", "  "}, true, 1, []int{1, 2}},
		// A blank element takes an index like any other, which is what a
		// caller mapping an index back to its own configuration depends on.
		{"a blank element still takes an index", []string{"good.example", "", "bad/entry"}, true, 1, []int{2}},
		{
			"collision shapes reported, never repaired",
			[]string{"[allowed.example]", "allowed[.]example", "allowed.example:garbage:443", "example.com.."},
			true, 0,
			[]int{0, 1, 2, 3},
		},
		{
			// An entry spelled with a case-fold laundering rune is reported,
			// never canonicalized to its ASCII lookalike, which no request
			// spelling would match byte for byte.
			"case-fold laundering entries reported",
			[]string{"\u212Aibana.example", "k\u0130bana.example"},
			true, 0,
			[]int{0, 1},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, indexes := httpserver.ParseHostEntries(tc.entries)
			if p.Active() != tc.wantActive {
				t.Errorf("Active() = %v, want %v", p.Active(), tc.wantActive)
			}
			if p.Size() != tc.wantSize {
				t.Errorf("Size() = %d, want %d", p.Size(), tc.wantSize)
			}
			if !slices.Equal(indexes, tc.wantIndexes) {
				t.Errorf("invalidIndexes = %v, want %v", indexes, tc.wantIndexes)
			}
		})
	}
}

// TestHostPolicyMiddleware pins the gate through a real handler: the anti-DNS-
// rebinding contract (a rebound Host with a matching Origin is still rejected
// because the allowlist is checked on Host, not Origin), canonicalization,
// that a malformed Host spelling of an allowed name is rejected rather than
// repaired into a match, that X-Forwarded-Host cannot smuggle an allowed name,
// the inactive pass-through, and the loopback carve-out with each attack shape
// it must still reject.
func TestHostPolicyMiddleware(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	do := func(h http.Handler, host, xfh, remoteAddr string) (int, string) {
		// The request URL is a fixed placeholder; the gate reads req.Host,
		// assigned raw so malformed wire values reach it unrepaired (building
		// a URL from them would panic in NewRequest before the gate ran).
		req := httptest.NewRequest(http.MethodGet, "http://placeholder/x", http.NoBody)
		req.Host = host
		if xfh != "" {
			req.Header.Set("X-Forwarded-Host", xfh)
		}
		if remoteAddr != "" {
			req.RemoteAddr = remoteAddr
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	t.Run("active gate: exact-match, canonicalization, XFH cannot smuggle", func(t *testing.T) {
		p, invalid := httpserver.ParseHostEntries([]string{"localhost", "192.168.1.5", "::1", "Webterm.Example.COM."})
		if len(invalid) != 0 {
			t.Fatalf("unexpected invalid entry indexes: %v", invalid)
		}
		h := p.Middleware()(ok)
		cases := []struct {
			name, host, xfh, remoteAddr string
			want                        int
		}{
			{"rebound host rejected even with matching Origin semantics", "attacker.evil:9848", "", "", http.StatusForbidden},
			{"X-Forwarded-Host cannot smuggle an allowed name", "attacker.evil:9848", "localhost", "", http.StatusForbidden},
			{"allowed host passes", "localhost:9848", "", "", http.StatusOK},
			{"allowed IP passes", "192.168.1.5:9848", "", "", http.StatusOK},
			{"case + trailing dot + port canonicalize", "WEBTERM.example.com:1234", "", "", http.StatusOK},
			{"ipv6 spelling canonicalizes", "[0:0:0:0:0:0:0:1]:9848", "", "", http.StatusOK},
			{"loopback rejected without the exempt option", "127.0.0.1:9848", "", "127.0.0.1:5000", http.StatusForbidden},
			// Malformed spellings of an ALLOWED name must be rejected, not
			// repaired into a match (the adversarial-review collision shapes).
			{"bracket-wrapped allowed name rejected", "[webterm.example.com]", "", "", http.StatusForbidden},
			{"interior-bracket spelling rejected", "webterm.example[.]com", "", "", http.StatusForbidden},
			{"multi-colon port spelling rejected", "webterm.example.com:garbage:443", "", "", http.StatusForbidden},
			{"double-trailing-dot spelling rejected", "webterm.example.com..", "", "", http.StatusForbidden},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got, _ := do(h, tc.host, tc.xfh, tc.remoteAddr); got != tc.want {
					t.Errorf("Host %q = %d, want %d", tc.host, got, tc.want)
				}
			})
		}
	})

	t.Run("a policy from no entry is active and lists nothing", func(t *testing.T) {
		for name, entries := range map[string][]string{"nil": nil, "all blank": {"", " "}} {
			p, _ := httpserver.ParseHostEntries(entries)
			h := p.Middleware()(ok)
			for _, host := range []string{"rebind.example:9848", "192.0.2.7"} {
				if got, _ := do(h, host, "", ""); got != http.StatusForbidden {
					t.Errorf("%s: Host %q = %d, want %d", name, host, got, http.StatusForbidden)
				}
			}
		}
	})

	t.Run("a nil policy is a pass-through", func(t *testing.T) {
		var p *httpserver.HostPolicy
		if got, _ := do(p.Middleware()(ok), "anything.example:9848", "", ""); got != http.StatusOK {
			t.Errorf("nil policy rejected a request: got %d, want %d", got, http.StatusOK)
		}
	})

	t.Run("all-invalid nonblank list is active and denies all (fail closed)", func(t *testing.T) {
		p, invalid := httpserver.ParseHostEntries([]string{"http://x", ":80"})
		if !p.Active() || p.Size() != 0 {
			t.Fatalf("want active empty policy, got active=%v size=%d", p.Active(), p.Size())
		}
		if len(invalid) != 2 {
			t.Errorf("want 2 invalid entry indexes, got %v", invalid)
		}
		h := p.Middleware()(ok)
		if got, _ := do(h, "anything.example:9848", "", ""); got != http.StatusForbidden {
			t.Errorf("misconfigured (all-invalid) gate did not fail closed: got %d, want %d", got, http.StatusForbidden)
		}
	})

	t.Run("loopback carve-out", func(t *testing.T) {
		// A browser-facing allowlist with NO loopback entry.
		p, _ := httpserver.ParseHostEntries([]string{"webterm.example.com"}, httpserver.WithLoopbackExempt(true))
		h := p.Middleware()(ok)
		cases := []struct {
			name, host, remoteAddr string
			want                   int
		}{
			{"healthcheck shape: loopback peer + 127.0.0.1 Host admitted", "127.0.0.1:9848", "127.0.0.1:5000", http.StatusOK},
			{"tools shape: loopback peer + localhost Host admitted", "localhost:9848", "127.0.0.1:5000", http.StatusOK},
			{"ipv6 loopback peer + ::1 Host admitted", "[::1]:9848", "[::1]:5000", http.StatusOK},
			{"rebinding via same-host browser: loopback peer + attacker Host rejected", "attacker.evil:9848", "127.0.0.1:5000", http.StatusForbidden},
			{"forged loopback Host from a remote peer rejected", "127.0.0.1:9848", "203.0.113.9:5000", http.StatusForbidden},
			{"malformed peer fails closed", "127.0.0.1:9848", "not-an-addr", http.StatusForbidden},
			{"portless loopback peer fails closed", "127.0.0.1:9848", "127.0.0.1", http.StatusForbidden},
			{"allowlisted host from a remote peer still passes", "webterm.example.com:9848", "203.0.113.9:5000", http.StatusOK},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if got, _ := do(h, tc.host, "", tc.remoteAddr); got != tc.want {
					t.Errorf("Host %q peer %q = %d, want %d", tc.host, tc.remoteAddr, got, tc.want)
				}
			})
		}
	})

	t.Run("loopback carve-out is off by default and last-wins", func(t *testing.T) {
		// The parameter form's contract: false is what leaving the option out
		// means, and options resolve last-wins, so a caller can thread a
		// computed flag without branching around the option.
		cases := []struct {
			name string
			opts []httpserver.HostAllowlistOption
			want int
		}{
			{"option omitted", nil, http.StatusForbidden},
			{"false", []httpserver.HostAllowlistOption{httpserver.WithLoopbackExempt(false)}, http.StatusForbidden},
			{"true", []httpserver.HostAllowlistOption{httpserver.WithLoopbackExempt(true)}, http.StatusOK},
			{
				"true then false closes it",
				[]httpserver.HostAllowlistOption{httpserver.WithLoopbackExempt(true), httpserver.WithLoopbackExempt(false)},
				http.StatusForbidden,
			},
			{
				"false then true opens it",
				[]httpserver.HostAllowlistOption{httpserver.WithLoopbackExempt(false), httpserver.WithLoopbackExempt(true)},
				http.StatusOK,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				p, _ := httpserver.ParseHostEntries([]string{"webterm.example.com"}, tc.opts...)
				h := p.Middleware()(ok)
				// The healthcheck shape: loopback peer AND loopback Host, with
				// no loopback entry in the allowlist.
				if got, _ := do(h, "127.0.0.1:9848", "", "127.0.0.1:5000"); got != tc.want {
					t.Errorf("loopback request = %d, want %d", got, tc.want)
				}
			})
		}
	})
}

// TestHostPolicyMiddleware_LogsRefusal pins the refusal line: one Warn per 403
// naming the reason, the bounded host, the peer and the request id,
// and nothing for an admitted request.
func TestHostPolicyMiddleware_LogsRefusal(t *testing.T) {
	serve := func(p *httpserver.HostPolicy, host, remoteAddr, requestID string) int {
		req := httptest.NewRequest(http.MethodGet, "http://placeholder/secret-path?token=x", http.NoBody)
		req.Host = host
		req.RemoteAddr = remoteAddr
		if requestID != "" {
			req = req.WithContext(httpserver.WithRequestID(req.Context(), requestID))
		}
		rec := httptest.NewRecorder()
		p.Middleware()(okHandler()).ServeHTTP(rec, req)
		return rec.Code
	}
	capturing := func(t *testing.T, opts ...httpserver.HostAllowlistOption) (*httpserver.HostPolicy, *captureHandler) {
		t.Helper()
		h := &captureHandler{}
		opts = append([]httpserver.HostAllowlistOption{httpserver.WithHostAllowlistLogger(slog.New(h))}, opts...)
		p, invalid := httpserver.ParseHostEntries([]string{"good.example"}, opts...)
		if len(invalid) != 0 {
			t.Fatalf("unexpected invalid entry indexes: %v", invalid)
		}
		return p, h
	}

	t.Run("refusal fields", func(t *testing.T) {
		long := strings.Repeat("a", 300) + ".example"
		cases := []struct {
			name, host, requestID string
			want                  map[string]any
		}{
			{"not in allowlist", "bad.example:9848", "rid-1", map[string]any{
				"reason": "host not in allowlist", "host": "bad.example:9848", "request_id": "rid-1",
			}},
			{"malformed", "[::1", "", map[string]any{"reason": "malformed host", "host": "[::1"}},
			{"missing", "", "", map[string]any{"reason": "missing host", "host": ""}},
			{"long host is cut", long, "", map[string]any{
				"reason": "malformed host", "host": long[:128] + "...(truncated)",
			}},
			// "é" is two bytes, so byte 128 is a continuation byte and the
			// cut steps back to the rune start at 127.
			{"cut keeps whole runes", strings.Repeat("a", 127) + "é" + long, "", map[string]any{
				"reason": "malformed host", "host": strings.Repeat("a", 127) + "...(truncated)",
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				p, h := capturing(t)
				if got := serve(p, tc.host, "203.0.113.9:5000", tc.requestID); got != http.StatusForbidden {
					t.Fatalf("status = %d, want 403", got)
				}
				recs := h.snapshot()
				if len(recs) != 1 {
					t.Fatalf("got %d records, want 1", len(recs))
				}
				r := recs[0]
				if r.Level != slog.LevelWarn || r.Message != "httpserver: host not allowed" {
					t.Errorf("record = %v %q, want WARN %q", r.Level, r.Message, "httpserver: host not allowed")
				}
				want := map[string]any{"remote": "203.0.113.9:5000"}
				maps.Copy(want, tc.want)
				if got := attrsOf(r); !maps.Equal(got, want) {
					t.Errorf("attrs = %v, want %v", got, want)
				}
			})
		}
	})

	t.Run("admitted requests log nothing", func(t *testing.T) {
		p, h := capturing(t, httpserver.WithLoopbackExempt(true))
		if got := serve(p, "good.example:9848", "203.0.113.9:5000", ""); got != http.StatusOK {
			t.Fatalf("allowed host status = %d, want 200", got)
		}
		if got := serve(p, "127.0.0.1:9848", "127.0.0.1:5000", ""); got != http.StatusOK {
			t.Fatalf("loopback-exempt status = %d, want 200", got)
		}
		if recs := h.snapshot(); len(recs) != 0 {
			t.Errorf("got %d records, want none", len(recs))
		}
	})

	t.Run("nil logger means slog.Default", func(t *testing.T) {
		h := &captureHandler{}
		swapDefaultLogger(t, slog.New(h))
		p, _ := httpserver.ParseHostEntries([]string{"good.example"}, httpserver.WithHostAllowlistLogger(nil))
		serve(p, "bad.example", "203.0.113.9:5000", "")
		if recs := h.snapshot(); len(recs) != 1 {
			t.Errorf("got %d records on slog.Default, want 1", len(recs))
		}
	})

	t.Run("nil logger follows a default installed after parsing", func(t *testing.T) {
		p, _ := httpserver.ParseHostEntries([]string{"good.example"})
		h := &captureHandler{}
		swapDefaultLogger(t, slog.New(h))
		serve(p, "bad.example", "203.0.113.9:5000", "")
		recs := h.snapshot()
		if len(recs) != 1 {
			t.Fatalf("got %d records on the later slog.Default, want 1", len(recs))
		}
		if recs[0].Level != slog.LevelWarn || recs[0].Message != "httpserver: host not allowed" {
			t.Errorf("record = %v %q, want Warn %q", recs[0].Level, recs[0].Message, "httpserver: host not allowed")
		}
		if got := attrsOf(recs[0])["reason"]; got != "host not in allowlist" {
			t.Errorf("reason = %v, want %q", got, "host not in allowlist")
		}
	})
}

// TestHostPolicy_LogRefusal_isMiddlewaresLine: a caller with its own admit
// rule writes the same refusal line Middleware writes, through the policy's
// logger, so a refused probe still shows at Warn.
func TestHostPolicy_LogRefusal_isMiddlewaresLine(t *testing.T) {
	logCap := &captureHandler{}
	policy, _ := httpserver.ParseHostEntries([]string{"allowed.example"},
		httpserver.WithHostAllowlistLogger(slog.New(logCap)))
	for name, tc := range map[string]struct{ host, reason string }{
		"not listed": {"evil.example", "host not in allowlist"},
		"malformed":  {"bad host!", "malformed host"},
		"missing":    {"", "missing host"},
	} {
		t.Run(name, func(t *testing.T) {
			before := len(logCap.snapshot())
			r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
			r.Host = tc.host
			r.RemoteAddr = "203.0.113.9:5000"
			policy.LogRefusal(r)
			recs := logCap.snapshot()[before:]
			if len(recs) != 1 {
				t.Fatalf("LogRefusal wrote %d records, want 1", len(recs))
			}
			if recs[0].Level != slog.LevelWarn || recs[0].Message != "httpserver: host not allowed" {
				t.Errorf("record = %v %q, want Warn %q", recs[0].Level, recs[0].Message, "httpserver: host not allowed")
			}
			want := map[string]any{
				"reason": tc.reason,
				"host":   tc.host,
				"remote": "203.0.113.9:5000",
			}
			if got := attrsOf(recs[0]); !maps.Equal(got, want) {
				t.Errorf("attrs = %v, want %v", got, want)
			}
		})
	}
}

// TestHostPolicy_LogRefusal_noBuiltPolicyLogsThroughDefault: a caller holding
// a nil or zero-value policy still logs the refusal, through slog.Default
// instead of panicking on a missing logger.
func TestHostPolicy_LogRefusal_noBuiltPolicyLogsThroughDefault(t *testing.T) {
	var zero httpserver.HostPolicy
	for name, policy := range map[string]*httpserver.HostPolicy{"nil": nil, "zero value": &zero} {
		t.Run(name, func(t *testing.T) {
			logCap := &captureHandler{}
			swapDefaultLogger(t, slog.New(logCap))
			r := httptest.NewRequest(http.MethodGet, "/healthz", nil)
			r.Host = "evil.example"
			policy.LogRefusal(r)
			recs := logCap.snapshot()
			if len(recs) != 1 || recs[0].Level != slog.LevelWarn || recs[0].Message != "httpserver: host not allowed" {
				t.Fatalf("records = %+v, want one Warn %q", recs, "httpserver: host not allowed")
			}
			if got := attrsOf(recs[0]); got["reason"] != "host not in allowlist" {
				t.Errorf("attrs = %v, want reason host not in allowlist", got)
			}
		})
	}
}

// atLocal builds a request whose connection reached local, as http.Server
// records it under LocalAddrContextKey; local nil records none.
func atLocal(host, remoteAddr string, local net.Addr) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "http://placeholder/x", http.NoBody)
	req.Host = host
	req.RemoteAddr = remoteAddr
	if local != nil {
		req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, local))
	}
	return req
}

// A service bound to one non-loopback address is probed from that address, so
// the peer is the connection's own local address and the Host names it. That is
// traffic from this host, admitted like loopback; any other peer, a Host that is
// a name or another address, or a request with no local address is refused.
func TestLoopbackRequestAtTheListenersOwnAddress(t *testing.T) {
	v4 := &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 9190}
	v6 := &net.TCPAddr{IP: net.ParseIP("2001:db8::10"), Port: 9190}
	mapped := &net.TCPAddr{IP: net.ParseIP("::ffff:192.0.2.10"), Port: 9190}
	cases := []struct {
		name, host, remoteAddr string
		local                  net.Addr
		want                   bool
	}{
		{"ipv4 probe of its own bind", "192.0.2.10:9190", "192.0.2.10:5000", v4, true},
		{"portless Host", "192.0.2.10", "192.0.2.10:5000", v4, true},
		{"ipv6 probe of its own bind", "[2001:db8::10]:9190", "[2001:db8::10]:5000", v6, true},
		{"v4-mapped peer", "192.0.2.10:9190", "[::ffff:192.0.2.10]:5000", v4, true},
		{"v4-mapped local address of a dual-stack listener", "192.0.2.10:9190", "192.0.2.10:5000", mapped, true},

		{"another peer on the network", "192.0.2.10:9190", "192.0.2.11:5000", v4, false},
		{"Host naming another address", "192.0.2.99:9190", "192.0.2.10:5000", v4, false},
		{"rebinding: the attacker's name in Host", "attacker.evil:9190", "192.0.2.10:5000", v4, false},
		{"a LAN name in Host", "kiro.lan:9190", "192.0.2.10:5000", v4, false},
		{"localhost in Host from a non-loopback peer", "localhost:9190", "192.0.2.10:5000", v4, false},
		{"leading-zero literal Host is not repaired", "192.0.2.010:9190", "192.0.2.10:5000", v4, false},
		{"no local address recorded", "192.0.2.10:9190", "192.0.2.10:5000", nil, false},
		{"a local address that is not TCP", "192.0.2.10:9190", "192.0.2.10:5000", &net.UnixAddr{Name: "/run/app.sock", Net: "unix"}, false},
		{"an unspecified local address", "0.0.0.0:9190", "0.0.0.0:5000", &net.TCPAddr{IP: net.IPv4zero, Port: 9190}, false},
		{"a zoned peer", "fe80::10", "[fe80::10%eth0]:5000", &net.TCPAddr{IP: net.ParseIP("fe80::10"), Port: 9190, Zone: "eth0"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httpserver.LoopbackRequest(atLocal(tc.host, tc.remoteAddr, tc.local)); got != tc.want {
				t.Errorf("LoopbackRequest(Host %q, peer %q, local %v) = %v, want %v", tc.host, tc.remoteAddr, tc.local, got, tc.want)
			}
			for _, exempt := range []bool{false, true} {
				p, _ := httpserver.ParseHostEntries([]string{"app.example"}, httpserver.WithLoopbackExempt(exempt))
				if got, want := p.Allows(atLocal(tc.host, tc.remoteAddr, tc.local)), exempt && tc.want; got != want {
					t.Errorf("WithLoopbackExempt(%v).Allows(Host %q, peer %q, local %v) = %v, want %v", exempt, tc.host, tc.remoteAddr, tc.local, got, want)
				}
			}
		})
	}
}

// The kernel's own answer: a client on this host that dials the server's
// non-loopback bind arrives from that address, so an exempt allowlist admits it
// and a plain one refuses it.
func TestHostPolicyAdmitsAClientOfItsOwnBind(t *testing.T) {
	ip := ownNonLoopbackIPv4(t)
	ln, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
	if err != nil {
		t.Skipf("cannot listen on %s: %v", ip, err)
	}
	ln.Close()
	for _, exempt := range []bool{true, false} {
		t.Run(fmt.Sprintf("exempt=%v", exempt), func(t *testing.T) {
			p, _ := httpserver.ParseHostEntries([]string{"app.example"},
				httpserver.WithLoopbackExempt(exempt), httpserver.WithHostAllowlistLogger(discardLogger()))
			srv := httptest.NewUnstartedServer(p.Middleware()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			})))
			l, err := net.Listen("tcp", net.JoinHostPort(ip.String(), "0"))
			if err != nil {
				t.Fatalf("listen on %s: %v", ip, err)
			}
			srv.Listener = l
			srv.Config.ErrorLog = log.New(io.Discard, "", 0)
			srv.Start()
			t.Cleanup(srv.Close)

			resp, err := srv.Client().Get(srv.URL)
			if err != nil {
				t.Fatalf("GET %s: %v", srv.URL, err)
			}
			resp.Body.Close()
			want := http.StatusForbidden
			if exempt {
				want = http.StatusNoContent
			}
			if resp.StatusCode != want {
				t.Errorf("GET %s from this host = %d, want %d", srv.URL, resp.StatusCode, want)
			}
		})
	}
}

// ownNonLoopbackIPv4 is an IPv4 address of this host that is neither loopback
// nor link-local, or skips the test when the host has none.
func ownNonLoopbackIPv4(t *testing.T) net.IP {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skipf("cannot list interface addresses: %v", err)
	}
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if ip := n.IP.To4(); ip != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() {
			return ip
		}
	}
	t.Skip("this host has no non-loopback IPv4 address")
	return nil
}

// WithIPLiteralHosts admits a Host that is an IP address beside the allowlist:
// IPv4 or IPv6, bracketed IPv6 optionally with a zone as net/netip parses one,
// and a port wherever CanonicalHost takes one. A name stays under the
// allowlist, so a rebound page, whose Host is the attacker's name, is refused.
func TestHostPolicyIPLiteralHosts(t *testing.T) {
	cases := []struct {
		name, host string
		want       bool
	}{
		{"ipv4", "192.0.2.7", true},
		{"ipv4 with a port", "192.0.2.7:8080", true},
		{"ipv4 with a trailing dot", "192.0.2.7.", true},
		{"bare ipv6 refused as malformed", "2001:db8::7", false},
		{"bracketed ipv6", "[2001:db8::7]", true},
		{"bracketed ipv6 with a port", "[2001:db8::7]:8080", true},
		{"bracketed v4-mapped ipv6", "[::ffff:192.0.2.7]:8080", true},
		{"ipv6 with a zone", "[fe80::1%eth0]", true},
		{"ipv6 with a zone and a port", "[fe80::1%eth0]:8080", true},
		{"ipv6 with a percent-encoded zone", "[fe80::1%25eth0]:8080", true},
		{"listed name still passes", "app.example:8080", true},

		{"name refused", "attacker.evil", false},
		{"name with a port refused", "attacker.evil:8080", false},
		{"ip-shaped name refused", "192.0.2.7.attacker.evil", false},
		{"bracketed ipv4 refused (brackets are ipv6-only)", "[192.0.2.7]", false},
		{"bracketed ipv4 with a zone refused", "[192.0.2.7%eth0]", false},
		{"bracketed name refused", "[attacker.evil]:8080", false},
		{"ipv4 with a bad port refused", "192.0.2.7:garbage", false},
		{"zoned ipv6 with a bad port refused", "[fe80::1%eth0]:99999", false},
		{"zoned ipv6 with an empty zone refused", "[fe80::1%]", false},
		{"zoned ipv6 with text after the bracket refused", "[fe80::1%eth0]x", false},
		{"unclosed bracket refused", "[fe80::1%eth0", false},
		{"unbracketed zoned ipv6 refused", "fe80::1%eth0", false},
		{"leading-zero ipv4 refused", "192.0.2.007", false},
		{"empty Host refused", "", false},
	}
	request := func(host string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "http://placeholder/x", http.NoBody)
		req.Host = host
		req.RemoteAddr = "203.0.113.9:5000"
		return req
	}
	p, invalid := httpserver.ParseHostEntries([]string{"app.example"},
		httpserver.WithIPLiteralHosts(true), httpserver.WithHostAllowlistLogger(discardLogger()))
	if len(invalid) != 0 {
		t.Fatalf("unexpected invalid entry indexes: %v", invalid)
	}
	h := p.Middleware()(okHandler())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := p.Allows(request(tc.host)); got != tc.want {
				t.Errorf("Allows(Host %q) = %v, want %v", tc.host, got, tc.want)
			}
			want := http.StatusForbidden
			if tc.want {
				want = http.StatusOK
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, request(tc.host))
			if rec.Code != want {
				t.Errorf("Middleware(Host %q) = %d, want %d", tc.host, rec.Code, want)
			}
		})
	}
}

// The option is off by default, false means the same as leaving it out, and
// the last call wins.
func TestHostPolicyIPLiteralHostsOffByDefaultAndLastWins(t *testing.T) {
	cases := []struct {
		name string
		opts []httpserver.HostAllowlistOption
		want bool
	}{
		{"option omitted", nil, false},
		{"false", []httpserver.HostAllowlistOption{httpserver.WithIPLiteralHosts(false)}, false},
		{"true", []httpserver.HostAllowlistOption{httpserver.WithIPLiteralHosts(true)}, true},
		{
			"true then false closes it",
			[]httpserver.HostAllowlistOption{httpserver.WithIPLiteralHosts(true), httpserver.WithIPLiteralHosts(false)},
			false,
		},
		{
			"false then true opens it",
			[]httpserver.HostAllowlistOption{httpserver.WithIPLiteralHosts(false), httpserver.WithIPLiteralHosts(true)},
			true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := httpserver.ParseHostEntries([]string{"app.example"}, tc.opts...)
			for _, host := range []string{"192.0.2.7:8080", "[2001:db8::7]:8080", "[fe80::1%eth0]:8080"} {
				req := httptest.NewRequest(http.MethodGet, "http://placeholder/x", http.NoBody)
				req.Host = host
				req.RemoteAddr = "203.0.113.9:5000"
				if got := p.Allows(req); got != tc.want {
					t.Errorf("Allows(Host %q) = %v, want %v", host, got, tc.want)
				}
			}
		})
	}
}
