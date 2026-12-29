package httpserver

import (
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
)

func refuseNothing(http.ResponseWriter, *http.Request, errcode.Code) {}

func torznab() ProtocolSurface {
	return ProtocolSurface{Prefix: "/torznab", Credentials: []string{"apikey"}, Refuse: refuseNothing}
}

func mustURL(t *testing.T, target string) *url.URL {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestSurfaceMatch(t *testing.T) {
	ss := []ProtocolSurface{{Prefix: "/feed"}, torznab()}
	cases := []struct {
		target string
		want   bool
	}{
		{"/torznab", true},
		{"/torznab/api", true},
		{"/torznab/api?t=caps&apikey=k", true},
		{"/torznabx/api", false},
		{"/other/api", false},
		{"/torzn%61b/api", false},
		{"/torznab%2Fapi", false},
		{"/torznab/", true},
		{"/torznab/a%2F..%2Fb", true},
	}
	for _, tc := range cases {
		t.Run(tc.target, func(t *testing.T) {
			i, ok := surfaceMatch(ss, mustURL(t, tc.target))
			if ok != tc.want {
				t.Fatalf("surfaceMatch(%q) = %v, want %v", tc.target, ok, tc.want)
			}
			if ok && i != 1 {
				t.Errorf("surfaceMatch(%q) index = %d, want 1", tc.target, i)
			}
		})
	}
}

func TestSurfaceHeaderMatch(t *testing.T) {
	ss := []ProtocolSurface{torznab()}
	cases := []struct {
		target string
		want   bool
	}{
		{"/torznab/api", true},
		{"/torznab", true},
		// Any of the four forms under a prefix, with no cleanliness test (R-58).
		{"/torznab/%2e%2e/api", true},
		{"/torznab/%2E%2E/api", true},
		{"/x/../torznab/api", true},
		{"/x/%2e%2e/torznab/api", true},
		{"/torznab/./api", true},
		{"/torznabx/api", false},
		{"/other", false},
		{"/torznab/../other", true},
		// A path Go rebuilds from its decoded form, which the gate refuses after the headers are set.
		{"/torznab/a%2Fb|", true},
		{"/torznab/a|b", true},
	}
	for _, tc := range cases {
		t.Run(tc.target, func(t *testing.T) {
			if got := surfaceHeaderMatch(ss, mustURL(t, tc.target)); got != tc.want {
				t.Errorf("surfaceHeaderMatch(%q) = %v, want %v", tc.target, got, tc.want)
			}
		})
	}
	// An escaped prefix matches its escape in either case and its decoded spelling.
	escaped := []ProtocolSurface{{Prefix: "/tor%7Ance"}}
	for target, want := range map[string]bool{"/tor%7Ance/api": true, "/tor%7ance/api": true, "/torznce/api": true, "/tor%7ance|/api": false, "/tor%7b/api": false} {
		if got := surfaceHeaderMatch(escaped, mustURL(t, target)); got != want {
			t.Errorf("surfaceHeaderMatch(%q) under /tor%%7Ance = %v, want %v", target, got, want)
		}
	}
}

func TestCheckSurfaces(t *testing.T) {
	params := []string{"apikey", "token"}
	cases := []struct {
		name      string
		surfaces  []ProtocolSurface
		httpsErr  bool
		httpErr   bool
		errNaming string
	}{
		{"none", nil, false, false, ""},
		{"a valid surface", []ProtocolSurface{torznab()}, false, false, ""},
		{"an empty prefix", []ProtocolSurface{{Refuse: refuseNothing}}, true, true, "Surfaces[0]"},
		{"a prefix not starting with a slash", []ProtocolSurface{torznab(), {Prefix: "feed", Refuse: refuseNothing}}, true, true, "Surfaces[1]"},
		{"a prefix ending in a slash", []ProtocolSurface{{Prefix: "/torznab/", Refuse: refuseNothing}}, true, true, "Surfaces[0]"},
		{"the root prefix", []ProtocolSurface{{Prefix: "/", Refuse: refuseNothing}}, true, true, "Surfaces[0]"},
		{"a prefix with a dot segment", []ProtocolSurface{{Prefix: "/feed/../torznab", Refuse: refuseNothing}}, true, true, "Surfaces[0]"},
		{"a prefix with a doubled slash", []ProtocolSurface{{Prefix: "/feed//torznab", Refuse: refuseNothing}}, true, true, "Surfaces[0]"},
		{"a prefix with an encoded dot segment", []ProtocolSurface{{Prefix: "/feed/%2e%2e", Refuse: refuseNothing}}, true, true, "Surfaces[0]"},
		{"a prefix with an encoded slash", []ProtocolSurface{{Prefix: "/torznab%2Fx", Refuse: refuseNothing}}, true, true, "Surfaces[0]"},
		{"a prefix with an encoded backslash", []ProtocolSurface{{Prefix: "/feed%5cx", Refuse: refuseNothing}}, true, true, "Surfaces[0]"},
		{"a prefix with a bad escape", []ProtocolSurface{{Prefix: "/a%zz", Refuse: refuseNothing}}, true, true, "Surfaces[0]"},
		{"a prefix nested in another", []ProtocolSurface{torznab(), {Prefix: "/torznab/api", Refuse: refuseNothing}}, true, true, "Surfaces[1]"},
		{"a prefix nesting another", []ProtocolSurface{{Prefix: "/torznab/api", Refuse: refuseNothing}, torznab()}, true, true, "Surfaces[1]"},
		{"two equal prefixes", []ProtocolSurface{torznab(), torznab()}, true, true, "Surfaces[1]"},
		{"a nil Refuse", []ProtocolSurface{{Prefix: "/torznab"}}, false, true, "Surfaces[0]"},
		{"a credential outside QueryParams", []ProtocolSurface{{Prefix: "/torznab", Credentials: []string{"key"}, Refuse: refuseNothing}}, false, true, "Surfaces[0]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, g := range []struct {
				gate    string
				forHTTP bool
				wantErr bool
			}{{"HTTPSGate", false, tc.httpsErr}, {"HTTPGate", true, tc.httpErr}} {
				err := checkSurfaces(g.gate, tc.surfaces, params, g.forHTTP)
				if (err != nil) != g.wantErr {
					t.Errorf("%s: checkSurfaces = %v, want an error %v", g.gate, err, g.wantErr)
					continue
				}
				if err != nil && (!strings.Contains(err.Error(), g.gate) || !strings.Contains(err.Error(), tc.errNaming)) {
					t.Errorf("%s: error %q does not name the gate and %s", g.gate, err, tc.errNaming)
				}
			}
		})
	}
}

func TestAdmittedPeer(t *testing.T) {
	trusted := NewTrustedProxiesStatic(nil, []netip.Addr{netip.MustParseAddr("192.168.1.1"), netip.MustParseAddr("fd00::1")})
	cases := []struct {
		peer string
		want bool
	}{
		{"192.168.1.5", true},
		{"10.0.0.5", true},
		{"172.16.0.5", true},
		{"fd00::5", true},
		{"127.0.0.1", true},
		{"::1", true},
		{"::ffff:192.168.1.5", true},
		{"192.168.1.1", false},
		{"::ffff:192.168.1.1", false},
		{"fd00::1", false},
		{"203.0.113.5", false},
		{"2001:db8::5", false},
		{"fe80::5", false},
		{"169.254.0.5", false},
	}
	for _, tc := range cases {
		t.Run(tc.peer, func(t *testing.T) {
			if got := admittedPeer(netip.MustParseAddr(tc.peer), trusted); got != tc.want {
				t.Errorf("admittedPeer(%s) = %v, want %v", tc.peer, got, tc.want)
			}
		})
	}
}

func TestAdmittedPeerWhileTheGatewaysAreUnreadable(t *testing.T) {
	unreadable := func() ([]netip.Addr, error) { return nil, errors.New("no route table") }
	trusted, _ := newTrustedProxies(t.Context(), nil, trustOptions{src: unreadable})
	for _, peer := range []string{"192.168.1.5", "127.0.0.1", "fd00::5"} {
		if admittedPeer(netip.MustParseAddr(peer), trusted) {
			t.Errorf("admittedPeer(%s) = true while the gateway set is unreadable, want false", peer)
		}
	}
}

func TestSurfaceServes(t *testing.T) {
	s := torznab()
	names := CredentialNames{Cookies: []string{"session"}, QueryParams: []string{"apikey", "token"}}
	cases := []struct {
		name   string
		target string
		header http.Header
		want   bool
	}{
		{"the surface's own credential", "/torznab/api?t=search&apikey=k", nil, true},
		{"no credential", "/torznab/api?t=caps", nil, true},
		{"a cookie the app does not set", "/torznab/api?apikey=k", http.Header{"Cookie": {"theme=dark"}}, true},
		{"a second credential", "/torznab/api?apikey=k&token=x", nil, false},
		{"another route's credential alone", "/torznab/api?token=x", nil, false},
		{"a query name that does not decode", "/torznab/api?apikey=k&%zz=1", nil, false},
		{"a session cookie", "/torznab/api?apikey=k", http.Header{"Cookie": {"session=1"}}, false},
		{"a cookie part that is no pair", "/torznab/api?apikey=k", http.Header{"Cookie": {"theme=dark; junk"}}, false},
		{"an Authorization header", "/torznab/api?apikey=k", http.Header{"Authorization": {"Bearer x"}}, false},
		{"an empty Authorization header", "/torznab/api", http.Header{"Authorization": {""}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.target, nil)
			maps.Copy(r.Header, tc.header)
			if got := surfaceServes(r, &s, names); got != tc.want {
				t.Errorf("surfaceServes(%s) = %v, want %v", tc.target, got, tc.want)
			}
		})
	}
}
