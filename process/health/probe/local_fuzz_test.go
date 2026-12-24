package probe

import (
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// FuzzLocalURL takes both arguments as untrusted, since a service reads its
// listen address from the environment. A URL it returns always parses, keeps
// the scheme, path and port, and names the host the listener answers on.
func FuzzLocalURL(f *testing.F) {
	for _, s := range [][2]string{
		{":8080", "/healthz"},
		{"0.0.0.0:8080", "/healthz"},
		{"[::]:8080", "/healthz"},
		{"[::ffff:0.0.0.0]:8080", "/healthz"},
		{"127.0.0.1:9190", "/healthz"},
		{"[fe80::1%eth0]:80", "/healthz"},
		{"[::%eth0]:8080", "/healthz"},
		{"0.0.0.0%z:8080", "/healthz"},
		{"[::%]:8080", "/healthz"},
		{"localhost:8080", "/a b?c#d"},
		{"a b:8080", "/healthz"},
		{":+80", "/healthz"},
		{"8080", "/healthz"},
		{"/healthz", ":8080"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, listenAddr, path string) {
		got, err := LocalURL(listenAddr, path)
		if err != nil {
			if got != "" {
				t.Fatalf("LocalURL(%q, %q) = %q beside error %v", listenAddr, path, got, err)
			}
			return
		}
		host, port, err := net.SplitHostPort(listenAddr)
		if err != nil {
			t.Fatalf("LocalURL(%q, %q) succeeded on an address SplitHostPort refuses: %v", listenAddr, path, err)
		}
		u, err := url.Parse(got)
		if err != nil {
			t.Fatalf("LocalURL(%q, %q) = %q, which does not parse: %v", listenAddr, path, got, err)
		}
		if u.Scheme != "http" || u.Path != path || u.Port() != port {
			t.Fatalf("LocalURL(%q, %q) = %q: scheme %q, path %q, port %q", listenAddr, path, got, u.Scheme, u.Path, u.Port())
		}
		if unspecified(host) {
			if u.Hostname() != "127.0.0.1" {
				t.Fatalf("LocalURL(%q, %q) = %q, want host 127.0.0.1 for an unspecified bind", listenAddr, path, got)
			}
			return
		}
		want, wantErr := netip.ParseAddr(host)
		gotAddr, gotErr := netip.ParseAddr(u.Hostname())
		switch {
		case wantErr == nil && (gotErr != nil || gotAddr != want):
			t.Fatalf("LocalURL(%q, %q) = %q, want host %v", listenAddr, path, got, want)
		case wantErr != nil && u.Hostname() != host:
			t.Fatalf("LocalURL(%q, %q) = %q, want host %q", listenAddr, path, got, host)
		}
	})
}

// unspecified is the oracle for the hosts a wildcard listener binds: empty,
// or an address net.IP calls unspecified, whatever its zone. Only an IPv6
// address takes a zone, and only a nonempty one (RFC 6874), so the percent of
// "0.0.0.0%z" is part of a host that is no address at all.
func unspecified(host string) bool {
	if host == "" {
		return true
	}
	if i := strings.IndexByte(host, '%'); i >= 0 && strings.Contains(host[:i], ":") && i < len(host)-1 {
		host = host[:i]
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsUnspecified()
}

// FuzzSettingTarget takes both arguments as untrusted, since a service reads
// its listen address from the environment and a route can be built from one
// too. A target it returns parses, names the host the listener answers on,
// keeps the route's own escaped path and query down to a bare question mark,
// and holds no fragment.
func FuzzSettingTarget(f *testing.F) {
	for _, s := range [][2]string{
		{":8080", "/healthz"},
		{"0.0.0.0:8080", "/healthz"},
		{"[::]:8080", "/healthz"},
		{"[::ffff:0.0.0.0]:8080", "/healthz"},
		{"127.0.0.1:9190", "/healthz"},
		{"[fe80::1%eth0]:80", "/healthz"},
		{"localhost:8080", "/a b?c#d"},
		{"a b:8080", "/healthz"},
		{":+80", "/healthz"},
		{"8080", "/healthz"},
		{"/healthz", ":8080"},
		{"127.0.0.1:8080", "/ready?full=1#ui"},
		{"127.0.0.1:8080", "/ready?"},
		{"127.0.0.1:8080", "//evil.invalid/x"},
		{"127.0.0.1:8080", "/a%zz"},
		{"127.0.0.1:8080", "/a%2Fb"},
		{"127.0.0.1:8080", "%2Fready"},
		{"[::%eth0]:8080", "/healthz"},
		{"0.0.0.0%z:8080", "/healthz"},
		{"127.0.0.1:8080", "//"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, listenAddr, route string) {
		got, err := settingTarget(listenAddr, route)
		if err != nil {
			if got != "" {
				t.Fatalf("settingTarget(%q, %q) = %q beside error %v", listenAddr, route, got, err)
			}
			if slices.Contains([]error{errListenAddr, errPort, errPath, errRoute, errNoURL}, err) {
				return
			}
			t.Fatalf("settingTarget(%q, %q) error = %#v, want one of the five fixed errors itself", listenAddr, route, err)
		}
		host, port, err := net.SplitHostPort(listenAddr)
		if err != nil {
			t.Fatalf("settingTarget(%q, %q) succeeded on an address SplitHostPort refuses: %v", listenAddr, route, err)
		}
		u, err := url.Parse(got)
		if err != nil {
			t.Fatalf("settingTarget(%q, %q) = %q, which does not parse: %v", listenAddr, route, got, err)
		}
		if u.Scheme != "http" || u.Port() != port {
			t.Fatalf("settingTarget(%q, %q) = %q: scheme %q, port %q", listenAddr, route, got, u.Scheme, u.Port())
		}
		if unspecified(host) {
			if u.Hostname() != "127.0.0.1" {
				t.Fatalf("settingTarget(%q, %q) = %q, want host 127.0.0.1 for an unspecified bind", listenAddr, route, got)
			}
		} else if u.Host != net.JoinHostPort(host, port) {
			t.Fatalf("settingTarget(%q, %q) = %q, want host %q", listenAddr, route, got, host)
		}
		if strings.Contains(got, "#") {
			t.Fatalf("settingTarget(%q, %q) = %q, which carries a fragment", listenAddr, route, got)
		}
		ref, err := url.Parse(route)
		if err != nil {
			t.Fatalf("settingTarget(%q, %q) succeeded on a route url.Parse refuses: %v", listenAddr, route, err)
		}
		if u.EscapedPath() != ref.EscapedPath() || u.RawQuery != ref.RawQuery || u.ForceQuery != ref.ForceQuery {
			t.Fatalf("settingTarget(%q, %q) = %q: path %q, query %q and force %t, want %q, %q and %t",
				listenAddr, route, got, u.EscapedPath(), u.RawQuery, u.ForceQuery,
				ref.EscapedPath(), ref.RawQuery, ref.ForceQuery)
		}
	})
}
