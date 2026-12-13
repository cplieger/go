package httpserver_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cplieger/go/httpserver/v3"
)

// FuzzCanonicalHost holds CanonicalHost to four invariants:
//
//  1. Idempotence, which the allowlist relies on to match a parsed entry.
//  2. Lowercase output, so matching is case-insensitive end to end.
//  3. An input net.ParseIP accepts wholesale yields that address's spelling.
//  4. Every equivalent spelling of a canonical value (a :port, uppercase, one
//     trailing dot for names and IPv4, brackets and a port for IPv6) maps
//     back to it.
func FuzzCanonicalHost(f *testing.F) {
	for _, s := range []string{
		"", "example.com", "example.com:9848", "Webterm.Example.COM.",
		"::1", "[::1]:9848", "0:0:0:0:0:0:0:1", "127.0.0.001", ":9848", "[]",
		"a:b:c", "http://x/y", "\x00", "％", "xn--",
		// Repair-collision shapes from the adversarial review: each must
		// reject, never collapse onto a plausible allowlist key.
		"[allowed.example]", "allowed[.]example", "allowed.example:garbage:443",
		"example.com..", "example.com:1:2", "example.com:", "example.com:99999",
		"0177.0.0.1", "1.2.3.4.5", "my_service", "[::ffff:127.0.0.1]:80",
		"[127.0.0.1]", "wébterm.example",
		// strings.ToLower maps U+0130 to "i" and U+212A to "k", so a Unicode
		// fold would turn each of these into an ASCII key: they must reject.
		"\u212Aibana.example", "k\u0130bana.example", "\u212A\u0130.example",
		"\u212Aibana.example:443", "\u212Aibana.example.",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		got := httpserver.CanonicalHost(in)
		if again := httpserver.CanonicalHost(got); again != got {
			t.Errorf("CanonicalHost not idempotent: CanonicalHost(%q)=%q, CanonicalHost(%q)=%q", in, got, got, again)
		}
		if lower := strings.ToLower(got); lower != got {
			t.Errorf("CanonicalHost(%q)=%q is not lowercase", in, got)
		}
		// Canonical output is pure ASCII, which the allowlist's byte-exact
		// match depends on; a non-ASCII byte here means a rune survived the
		// ASCII fold and validHostname.
		for i := range len(got) {
			if got[i] >= utf8.RuneSelf {
				t.Errorf("CanonicalHost(%q)=%q carries a non-ASCII byte %#x at %d", in, got, got[i], i)
				break
			}
		}
		if ip := net.ParseIP(in); ip != nil && got != ip.String() {
			t.Errorf("CanonicalHost(%q)=%q, want IP canonical form %q", in, got, ip.String())
		}
		if got == "" {
			return
		}
		// Metamorphic: equivalent spellings of a canonical value collapse
		// back to it. IPv6 output (the only canonical form containing a
		// colon) takes a port via brackets; names and IPv4 take :port and
		// one trailing FQDN dot.
		if strings.Contains(got, ":") {
			for _, variant := range []string{"[" + got + "]", "[" + got + "]:8080", strings.ToUpper(got)} {
				if v := httpserver.CanonicalHost(variant); v != got {
					t.Errorf("CanonicalHost(%q)=%q, want %q (spelling variant of canonical %q)", variant, v, got, got)
				}
			}
			return
		}
		for _, variant := range []string{got + ":8080", got + ".", strings.ToUpper(got)} {
			if v := httpserver.CanonicalHost(variant); v != got {
				t.Errorf("CanonicalHost(%q)=%q, want %q (spelling variant of canonical %q)", variant, v, got, got)
			}
		}
	})
}

// FuzzHostPolicyAllows holds an active policy to admitting a request only for
// an allowlisted name, an IP-literal Host with WithIPLiteralHosts on, or a
// loopback Host and peer with WithLoopbackExempt on. Each admission is
// re-derived by an oracle written from the RFC 3986 grammar, never through
// CanonicalHost, so a parser bug cannot vouch for itself; a refusal is never a
// security failure, so only admissions are checked.
func FuzzHostPolicyAllows(f *testing.F) {
	f.Add("example.com", "203.0.113.9:5000", true, false)
	f.Add("127.0.0.1", "127.0.0.1:5000", true, false)
	f.Add("attacker.evil", "127.0.0.1:5000", false, false)
	f.Add("localhost:80", "[::1]:9", true, false)
	f.Add("", "", false, false)
	// Repair-collision Hosts (must never admit) and the portless-peer shape
	// (must never satisfy the carve-out).
	f.Add("[webterm.example.com]", "203.0.113.9:5000", false, false)
	f.Add("webterm.example[.]com", "203.0.113.9:5000", false, false)
	f.Add("webterm.example.com:garbage:443", "203.0.113.9:5000", false, false)
	f.Add("webterm.example.com..", "203.0.113.9:5000", false, false)
	f.Add("127.0.0.1", "127.0.0.1", true, false)
	f.Add("[::ffff:127.0.0.1]:80", "[::1]:5", true, false)
	// Case-fold laundering against "kibana.example": 'i' and 'k' are the only
	// ASCII letters strings.ToLower makes from a non-ASCII rune, so only an
	// entry holding them can catch a Unicode fold.
	f.Add("\u212Aibana.example", "203.0.113.9:5000", false, false)
	f.Add("k\u0130bana.example", "203.0.113.9:5000", false, false)
	f.Add("\u212A\u0130bana.example:443", "203.0.113.9:5000", true, false)
	// IP literals under WithIPLiteralHosts, and the names it must still refuse.
	f.Add("192.0.2.7:8080", "203.0.113.9:5000", false, true)
	f.Add("[fe80::1%eth0]:8080", "203.0.113.9:5000", false, true)
	f.Add("[192.0.2.7]", "203.0.113.9:5000", false, true)
	f.Add("192.0.2.7.attacker.evil", "203.0.113.9:5000", false, true)
	f.Add("[fe80::1%eth0]x", "203.0.113.9:5000", false, true)
	f.Add("[::%.]", "0", true, true)

	// A fixed, active allowlist: one browser-facing host, plus one whose name
	// carries the two letters a Unicode case fold can synthesize.
	allowed := []string{"webterm.example.com", "kibana.example"}
	f.Fuzz(func(t *testing.T, host, remoteAddr string, exempt, ipLiterals bool) {
		p, _ := httpserver.ParseHostEntries(allowed,
			httpserver.WithLoopbackExempt(exempt), httpserver.WithIPLiteralHosts(ipLiterals))

		req := httptest.NewRequest(http.MethodGet, "http://placeholder/x", http.NoBody)
		req.Host = host
		req.RemoteAddr = remoteAddr

		if !p.Allows(req) {
			return // a rejection can never be a security failure for an active gate
		}
		// Admitted: it must be justified by one of the three rules, re-derived
		// independently below.
		if name, ok := splitAuthority(host); ok && slices.Contains(allowed, strings.TrimSuffix(oracleLowerASCII(name), ".")) {
			return
		}
		if ipLiterals && oracleIPLiteral(host) {
			return
		}
		if exempt && oracleLoopbackHost(host) && loopbackAddr(remoteAddr) {
			return
		}
		t.Errorf("active gate admitted an unjustified request: host=%q remoteAddr=%q exempt=%v ipLiterals=%v", host, remoteAddr, exempt, ipLiterals)
	})
}

// FuzzLoopbackRequest holds LoopbackRequest to three invariants:
//
//  1. An admission satisfies both legs under the independent oracles below,
//     never the package's own parser; refusals are not checked.
//  2. Forwarding headers set to the fuzzed values never change the verdict.
//  3. An active exempt policy listing one non-loopback name allows exactly
//     "the Host matches that name, or LoopbackRequest", so a leg dropped from
//     either side breaks equality.
func FuzzLoopbackRequest(f *testing.F) {
	f.Add("localhost:9848", "127.0.0.1:5000")     // the in-container curl shape
	f.Add("127.0.0.1", "127.0.0.1:5000")          // portless literal Host
	f.Add("[::1]:9848", "[::1]:5000")             // ipv6 both ends
	f.Add("localhost:9848", "203.0.113.9:5000")   // remote peer forging Host
	f.Add("attacker.evil:9848", "127.0.0.1:5000") // rebinding: loopback peer, attacker Host
	f.Add("localhost:9848", "127.0.0.1")          // portless peer must fail closed
	f.Add("", "")
	f.Add("[::ffff:127.0.0.1]:80", "[::1]:5")
	f.Add("0:0:0:0:0:0:0:1", "127.0.0.1:5000")
	f.Add("localhost.", "127.0.0.1:5000")
	f.Add("localhost..", "127.0.0.1:5000")
	f.Add("127.0.0.001:9848", "127.0.0.1:5000")
	f.Add("webterm.example.com", "203.0.113.9:5000")
	f.Add("localhost:9848", "[::1%lo]:5000")

	// A fixed, active allowlist of one browser-facing (non-loopback) host, so
	// invariant 3's two branches never overlap.
	const allowed = "webterm.example.com"
	f.Fuzz(func(t *testing.T, host, remoteAddr string) {
		build := func() *http.Request {
			req := httptest.NewRequest(http.MethodGet, "http://placeholder/x", http.NoBody)
			req.Host = host
			req.RemoteAddr = remoteAddr
			return req
		}

		got := httpserver.LoopbackRequest(build())

		if got && (!loopbackAddr(remoteAddr) || !oracleLoopbackHost(host)) {
			t.Errorf("admitted an unjustified request: host=%q remoteAddr=%q (oracle: peer=%v host=%v)",
				host, remoteAddr, loopbackAddr(remoteAddr), oracleLoopbackHost(host))
		}

		forwarded := build()
		forwarded.Header.Set("X-Forwarded-For", remoteAddr)
		forwarded.Header.Set("X-Forwarded-Host", host)
		forwarded.Header.Set("Forwarded", "for="+remoteAddr+";host="+host)
		if again := httpserver.LoopbackRequest(forwarded); again != got {
			t.Errorf("forwarded headers changed the verdict %v -> %v: host=%q remoteAddr=%q", got, again, host, remoteAddr)
		}

		p, _ := httpserver.ParseHostEntries([]string{allowed}, httpserver.WithLoopbackExempt(true))
		wantAllows := httpserver.CanonicalHost(host) == allowed || got
		if allows := p.Allows(build()); allows != wantAllows {
			t.Errorf("exempt HostPolicy.Allows = %v, want %v (allowlist match=%v, LoopbackRequest=%v): host=%q remoteAddr=%q",
				allows, wantAllows, httpserver.CanonicalHost(host) == allowed, got, host, remoteAddr)
		}
	})
}

// FuzzLoopbackRequest_ownAddress adds the connection's local address to the
// input. An admitted request is loopback under the oracles above, or its peer
// is the local address and its Host names it, both read with net.ParseIP; a
// local address never refuses what its absence admits; and HostPolicy's
// carve-out is the same rule.
func FuzzLoopbackRequest_ownAddress(f *testing.F) {
	f.Add("192.0.2.10:9190", "192.0.2.10:5000", "192.0.2.10")
	f.Add("192.0.2.10", "[::ffff:192.0.2.10]:5000", "192.0.2.10")
	f.Add("[2001:db8::10]:9190", "[2001:db8::10]:5000", "2001:db8::10")
	f.Add("192.0.2.10.:9190", "192.0.2.10:5000", "::ffff:192.0.2.10")
	f.Add("192.0.2.10:9190", "192.0.2.11:5000", "192.0.2.10")
	f.Add("attacker.evil:9190", "192.0.2.10:5000", "192.0.2.10")
	f.Add("0.0.0.0", "0.0.0.0:5000", "0.0.0.0")
	f.Add("fe80::10", "[fe80::10%eth0]:5000", "fe80::10")
	f.Add("localhost:9848", "127.0.0.1:5000", "127.0.0.1")

	const allowed = "webterm.example.com"
	f.Fuzz(func(t *testing.T, host, remoteAddr, localIP string) {
		build := func(local net.Addr) *http.Request {
			req := httptest.NewRequest(http.MethodGet, "http://placeholder/x", http.NoBody)
			req.Host = host
			req.RemoteAddr = remoteAddr
			if local != nil {
				req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, local))
			}
			return req
		}
		lip := net.ParseIP(localIP)
		if lip == nil {
			return
		}
		local := &net.TCPAddr{IP: lip, Port: 9190}

		got := httpserver.LoopbackRequest(build(local))
		loopback := loopbackAddr(remoteAddr) && oracleLoopbackHost(host)
		if got && !loopback && !atOwnAddress(host, remoteAddr, lip) {
			t.Errorf("admitted an unjustified request: host=%q remoteAddr=%q local=%q", host, remoteAddr, localIP)
		}
		if httpserver.LoopbackRequest(build(nil)) && !got {
			t.Errorf("a local address refused a request admitted without one: host=%q remoteAddr=%q local=%q", host, remoteAddr, localIP)
		}
		p, _ := httpserver.ParseHostEntries([]string{allowed}, httpserver.WithLoopbackExempt(true))
		wantAllows := httpserver.CanonicalHost(host) == allowed || got
		if allows := p.Allows(build(local)); allows != wantAllows {
			t.Errorf("exempt HostPolicy.Allows = %v, want %v: host=%q remoteAddr=%q local=%q", allows, wantAllows, host, remoteAddr, localIP)
		}
	})
}

// atOwnAddress is the own-address rule from the standard library alone: the
// peer is the local address, which is not unspecified, and the Host is that
// address as an IP literal, bracketed or not, with an optional port and
// trailing dot.
func atOwnAddress(host, remoteAddr string, local net.IP) bool {
	ph, _, err := net.SplitHostPort(remoteAddr)
	if err != nil || local.IsUnspecified() {
		return false
	}
	peer := net.ParseIP(ph)
	if peer == nil || !peer.Equal(local) {
		return false
	}
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	name = strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(name, "["), "]"), ".")
	hip := net.ParseIP(name)
	return hip != nil && hip.Equal(local)
}

// oracleLowerASCII lowercases the ASCII uppercase letters of s and leaves every
// other byte alone. It is deliberately NOT strings.ToLower: that applies
// Unicode simple case mapping, which lowercases U+0130 to "i" and U+212A to
// "k", so an oracle written with it would launder exactly the way the
// implementation must not — and an oracle sharing the defect it is meant to
// catch proves nothing. This is the one dimension on which the oracles below
// must diverge from the stdlib helper rather than merely from the package.
func oracleLowerASCII(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

// splitAuthority splits an unbracketed authority into its name, stripping at
// most one syntactically valid ":port" suffix; a second colon or a bad port
// fails. Written from the RFC 3986 authority grammar, independent of
// CanonicalHost.
func splitAuthority(hostport string) (string, bool) {
	name, port, found := strings.Cut(hostport, ":")
	if !found {
		return hostport, true
	}
	if !digitPort(port) { // a second colon is a non-digit, so it fails here too
		return "", false
	}
	return name, true
}

// digitPort reports whether a candidate port is all digits and at most 65535,
// independent of the package's validPort.
func digitPort(port string) bool {
	if port == "" || len(port) > 5 {
		return false
	}
	n := 0
	for i := range len(port) {
		if port[i] < '0' || port[i] > '9' {
			return false
		}
		n = n*10 + int(port[i]-'0')
	}
	return n <= 65535
}

// oracleLoopbackHost reports whether a wire Host names the local host under
// some well-formed spelling: a bare loopback IP literal (optional trailing
// dot), a bracketed loopback IPv6 with optional valid port, or the localhost
// name (case-insensitive, optional trailing dot, optional valid port).
// Independent of the package's parser and helpers.
func oracleLoopbackHost(host string) bool {
	if ip := net.ParseIP(strings.TrimSuffix(host, ".")); ip != nil {
		return ip.IsLoopback()
	}
	if strings.HasPrefix(host, "[") {
		return bracketedLoopback(host)
	}
	name, ok := splitAuthority(host)
	if !ok {
		return false
	}
	name = strings.TrimSuffix(oracleLowerASCII(name), ".")
	if name == "localhost" {
		return true
	}
	ip := net.ParseIP(name)
	return ip != nil && ip.IsLoopback()
}

// bracketedLoopback reports whether a "[IPv6]" or "[IPv6]:port" authority is a
// loopback address; brackets are IPv6-only syntax, so any other content fails.
func bracketedLoopback(host string) bool {
	end := strings.IndexByte(host, ']')
	if end < 0 {
		return false
	}
	if rest := host[end+1:]; rest != "" {
		port, found := strings.CutPrefix(rest, ":")
		if !found || !digitPort(port) {
			return false
		}
	}
	inner := host[1:end]
	ip := net.ParseIP(inner)
	return ip != nil && strings.Contains(inner, ":") && ip.IsLoopback()
}

// oracleIPLiteral reports whether a wire Host is an IP address once one
// optional digit port and the brackets are cut, read with net.SplitHostPort
// and netip.ParseAddr alone. Brackets hold only IPv6 (RFC 3986 IP-literal);
// one trailing dot is cut only from a bare host, since inside brackets it can
// end an IPv6 zone ("[::%.]").
func oracleIPLiteral(host string) bool {
	name := host
	if h, port, err := net.SplitHostPort(host); err == nil {
		if !digitPort(port) {
			return false
		}
		name = h
	} else {
		name = strings.TrimSuffix(strings.TrimPrefix(name, "["), "]")
	}
	bracketed := strings.HasPrefix(host, "[")
	if !bracketed {
		name = strings.TrimSuffix(name, ".")
	}
	a, err := netip.ParseAddr(name)
	return err == nil && (!bracketed || a.Is6())
}

// loopbackAddr reports whether a RemoteAddr is a loopback peer, using the
// standard library directly (independent of the package's isLoopbackPeer).
// Strict host:port only — the stdlib server always supplies both, and a
// portless or malformed value must fail closed.
func loopbackAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// FuzzWireAuthority holds the strict wire parse to CanonicalHost minus one
// shape: an input net.ParseIP reads as a bare IPv6 address gives "", and every
// other input gives exactly what CanonicalHost gives.
func FuzzWireAuthority(f *testing.F) {
	for _, s := range []string{
		"", "::1", "[::1]", "[::1]:80", "2001:db8::1", "::ffff:192.0.2.1", "192.0.2.1", "192.0.2.1:80",
		"Example.COM.", "example.com:8443", "[fe80::1%eth0]", "[192.0.2.1]", "a:b:c", "localhost",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		got := httpserver.WireAuthority(in)
		want := httpserver.CanonicalHost(in)
		if ip := net.ParseIP(in); ip != nil && strings.Contains(in, ":") {
			want = ""
		}
		if got != want {
			t.Fatalf("WireAuthority(%q) = %q, want %q", in, got, want)
		}
	})
}

// hostSettingError is the only shape ParseHostSetting's refusal of a list may
// take: the setting, positions and fixed words, so no byte of an entry fits.
var hostSettingError = regexp.MustCompile(`^httpserver: ALLOWED_HOSTS: no Host can match entr(y|ies) [0-9]+(, [0-9]+)*: give a bare host name or IP address, with no scheme, path or CIDR prefix$`)

// FuzzParseHostSetting_splitMatchesList holds a comma value split by
// SplitHostSetting and the same value split raw to one answer, since a list
// caller and an environment-variable caller must get the same policy, and
// holds every refusal to hostSettingError.
func FuzzParseHostSetting_splitMatchesList(f *testing.F) {
	for _, s := range []string{
		"", ",", "app.example", " app.example ,\u200bops.example\ufeff,,192.0.2.7",
		"app.example,http://user:pw@x.example/metrics,bad/entry", "[::1]:80, ::1 ,localhost.",
		"\u00a0\u2028a.example\u200d", "\x00,\r\n", strings.Repeat("a.example,", 64),
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		fromSplit, errSplit := httpserver.ParseHostSetting("ALLOWED_HOSTS", httpserver.SplitHostSetting(in))
		fromList, errList := httpserver.ParseHostSetting("ALLOWED_HOSTS", strings.Split(in, ","))
		if (errSplit == nil) != (errList == nil) || errSplit != nil && errSplit.Error() != errList.Error() {
			t.Fatalf("split error %v, list error %v; want one answer", errSplit, errList)
		}
		if errSplit != nil {
			if !hostSettingError.MatchString(errSplit.Error()) {
				t.Fatalf("error %q is not the fixed setting-and-position text", errSplit)
			}
			return
		}
		if fromSplit.Size() != fromList.Size() {
			t.Fatalf("Size = %d (split), %d (list)", fromSplit.Size(), fromList.Size())
		}
		for e := range strings.SplitSeq(in, ",") {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Host = strings.TrimSpace(e)
			if fromSplit.Allows(req) != fromList.Allows(req) {
				t.Fatalf("Host %q: split admits %v, list %v", req.Host, fromSplit.Allows(req), fromList.Allows(req))
			}
		}
	})
}
