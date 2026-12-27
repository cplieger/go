package httpserver_test

import (
	"testing"

	"github.com/cplieger/go/httpserver/v3"
)

// TestClassifyBind pins the classification table for configured "host:port"
// listen addresses. The rows are the union of the three consumer tables the
// classifier replaced (web-terminal-kiro isExposedBind, web-terminal-server
// isLoopbackHost/warnIfExposed, pg-autodump listenIsPublic), so a migration
// regression in any app's semantics fails here first.
func TestClassifyBind(t *testing.T) {
	cases := []struct {
		name string
		addr string
		want httpserver.BindClass
	}{
		// Wildcards: reachable on every interface.
		{name: "wildcard empty host", addr: ":9848", want: httpserver.BindExposed},
		{name: "ipv4 wildcard", addr: "0.0.0.0:9848", want: httpserver.BindExposed},
		{name: "ipv6 wildcard", addr: "[::]:9848", want: httpserver.BindExposed},

		// Explicit loopback: unreachable from other machines.
		{name: "ipv4 loopback", addr: "127.0.0.1:9848", want: httpserver.BindLoopback},
		{name: "ipv4 loopback subnet", addr: "127.0.0.2:9848", want: httpserver.BindLoopback},
		{name: "ipv4 loopback high octet", addr: "127.255.255.254:80", want: httpserver.BindLoopback},
		{name: "ipv6 loopback", addr: "[::1]:9848", want: httpserver.BindLoopback},
		{name: "4in6 loopback", addr: "[::ffff:127.0.0.1]:9848", want: httpserver.BindLoopback},
		{name: "localhost name", addr: "localhost:9848", want: httpserver.BindLoopback},
		{name: "localhost is case-insensitive", addr: "LOCALHOST:9848", want: httpserver.BindLoopback},
		{name: "localhost mixed case", addr: "Localhost:7681", want: httpserver.BindLoopback},

		// Routable IPs and names: reachable beyond loopback.
		{name: "LAN ip", addr: "192.168.1.5:9848", want: httpserver.BindExposed},
		{name: "public ip", addr: "203.0.113.7:9848", want: httpserver.BindExposed},
		{name: "ipv6 global", addr: "[2001:db8::1]:9848", want: httpserver.BindExposed},
		{name: "hostname is exposed without resolution", addr: "myhost:9848", want: httpserver.BindExposed},
		{name: "localhost subdomain is a plain hostname", addr: "foo.localhost:80", want: httpserver.BindExposed},
		{name: "localhost trailing dot is a plain hostname", addr: "localhost.:80", want: httpserver.BindExposed},
		{name: "whitespace-padded localhost is a plain hostname", addr: " localhost :80", want: httpserver.BindExposed},
		{name: "4in6 routable", addr: "[::ffff:192.0.2.1]:80", want: httpserver.BindExposed},

		// SplitHostPort accepts a bracketed NAME (brackets are transparent,
		// not IPv6-only syntax there), so the host inside still classifies.
		{name: "bracketed localhost still classifies", addr: "[localhost]:80", want: httpserver.BindLoopback},
		// The hex and uppercase spellings of 4-in-6 loopback are the same
		// address; ParseIP canonicalizes before IsLoopback.
		{name: "4in6 loopback hex form", addr: "[::ffff:7f00:1]:80", want: httpserver.BindLoopback},
		{name: "4in6 loopback uppercase hex", addr: "[::FFFF:127.0.0.1]:9848", want: httpserver.BindLoopback},
		// The fold is ASCII-only, so a Unicode simple fold of "localhost"
		// does NOT match: U+017F folds to 's' under Unicode, and honoring
		// that would report an address as loopback that no resolver maps to
		// loopback — a safety verdict more permissive than the thing it
		// models. Case-insensitivity was the requirement (the origin bug was
		// a case-SENSITIVE match); folding beyond ASCII was never part of it.
		{name: "unicode simple fold of localhost is exposed", addr: "localho\u017ft:80", want: httpserver.BindExposed},
		// net.ParseIP rejects zoned literals, so the hostname path
		// classifies them: fail-public, matching all three origin copies.
		{name: "zoned ipv6 loopback is exposed", addr: "[::1%lo]:80", want: httpserver.BindExposed},

		// The port is not validated: net.Listen owns that failure.
		{name: "empty port still classifies", addr: "127.0.0.1:", want: httpserver.BindLoopback},
		{name: "non-numeric port still classifies", addr: "localhost:http", want: httpserver.BindLoopback},

		// Unsplittable input: the class is BindInvalid and policy is the
		// caller's (fail-silent, fail-public, or host-form fallback).
		{name: "bare port number", addr: "9848", want: httpserver.BindInvalid},
		{name: "portless ipv4 loopback", addr: "127.0.0.1", want: httpserver.BindInvalid},
		{name: "portless hostname", addr: "myhost", want: httpserver.BindInvalid},
		{name: "empty string", addr: "", want: httpserver.BindInvalid},
		{name: "too many colons", addr: "127.0.0.1:80:90", want: httpserver.BindInvalid},
		{name: "unbracketed ipv6 with port", addr: "::1:9848", want: httpserver.BindInvalid},
		{name: "stray bracket", addr: "[::1:9848", want: httpserver.BindInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httpserver.ClassifyBind(tc.addr); got != tc.want {
				t.Errorf("ClassifyBind(%q) = %v, want %v", tc.addr, got, tc.want)
			}
		})
	}
}

// TestClassifyBindHost pins the bare-host door: the host half of a listen
// address, or a whole portless bind under the classify-the-unsplit-input
// recipe (web-terminal-server's fallback). It never returns BindInvalid.
func TestClassifyBindHost(t *testing.T) {
	cases := []struct {
		name string
		host string
		want httpserver.BindClass
	}{
		{name: "empty host is the wildcard", host: "", want: httpserver.BindExposed},
		{name: "ipv4 unspecified", host: "0.0.0.0", want: httpserver.BindExposed},
		{name: "ipv6 unspecified", host: "::", want: httpserver.BindExposed},
		{name: "ipv4 loopback", host: "127.0.0.1", want: httpserver.BindLoopback},
		{name: "ipv6 loopback", host: "::1", want: httpserver.BindLoopback},
		{name: "ipv6 loopback long form", host: "0:0:0:0:0:0:0:1", want: httpserver.BindLoopback},
		{name: "localhost any case", host: "lOcAlHoSt", want: httpserver.BindLoopback},
		{name: "LAN ip", host: "192.168.1.5", want: httpserver.BindExposed},
		{name: "hostname", host: "myhost", want: httpserver.BindExposed},
		{name: "zoned loopback is exposed", host: "::1%lo", want: httpserver.BindExposed},
		{name: "leading-zero ipv4 is not an ip literal", host: "127.0.0.001", want: httpserver.BindExposed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httpserver.ClassifyBindHost(tc.host); got != tc.want {
				t.Errorf("ClassifyBindHost(%q) = %v, want %v", tc.host, got, tc.want)
			}
		})
	}
}

// TestBindClassString pins the log-attribute rendering, including the zero
// value: an uninitialized BindClass must read "invalid", never a safe class.
func TestExposedBind(t *testing.T) {
	t.Parallel()
	for addr, want := range map[string]bool{
		"127.0.0.1:8080": false, "localhost:8080": false, "LOCALHOST:80": false, "[::1]:8080": false, "127.0.0.2:0": false,
		"127.0.0.1": false, "localhost": false, "::1": false,
		":8080": true, "0.0.0.0:8080": true, "[::]:8080": true, "192.0.2.10:8080": true, "app.example:8080": true,
		"": true, "0.0.0.0": true, "8080": true, "app.example": true,
		"127.0.0.1:80:90": true, "[::1": true, "http://127.0.0.1:8080": true, "127.0.0.1 :8080": true,
	} {
		if got := httpserver.ExposedBind(addr); got != want {
			t.Errorf("ExposedBind(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestBindClassString(t *testing.T) {
	cases := []struct {
		class httpserver.BindClass
		want  string
	}{
		{class: httpserver.BindInvalid, want: "invalid"},
		{class: httpserver.BindLoopback, want: "loopback"},
		{class: httpserver.BindExposed, want: "exposed"},
		{class: httpserver.BindClass(0), want: "invalid"}, // zero value fails safe
		{class: httpserver.BindClass(99), want: "invalid"},
	}
	for _, tc := range cases {
		if got := tc.class.String(); got != tc.want {
			t.Errorf("BindClass(%d).String() = %q, want %q", int(tc.class), got, tc.want)
		}
	}
}
