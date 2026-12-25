package ssrf

import (
	"errors"
	"net"
	"net/url"
	"strings"
	"testing"
)

func TestNoIPsResolvedIsDNSNotFound(t *testing.T) {
	t.Parallel()
	tr := SafeTransport(WithResolver(&mockResolver{}))
	conn, err := tr.DialContext(t.Context(), "tcp", "empty.example:443")
	if conn != nil {
		_ = conn.Close()
		t.Fatal("DialContext() connected, want a failure for an empty DNS answer")
	}
	dnsErr, ok := errors.AsType[*net.DNSError](err)
	if !ok {
		t.Fatalf("DialContext() error = %v (%T), want one wrapping a *net.DNSError", err, err)
	}
	if !dnsErr.IsNotFound || dnsErr.Name != "empty.example" {
		t.Errorf("DNSError = {Name: %q, IsNotFound: %v}, want {Name: \"empty.example\", IsNotFound: true}", dnsErr.Name, dnsErr.IsNotFound)
	}
	ssrfError, ok := errors.AsType[*Error](err)
	if !ok {
		t.Fatalf("DialContext() error = %v, want an *Error", err)
	}
	if ssrfError.Kind != KindDNSFailed {
		t.Errorf("Error.Kind = %d, want KindDNSFailed (%d)", ssrfError.Kind, KindDNSFailed)
	}
	if got, want := err.Error(), "dial: DNS lookup failed"; got != want {
		t.Errorf("DialContext() error = %q, want %q", got, want)
	}
}

// A malformed escape makes url.Parse fail with an error quoting the whole URL,
// path and query included. The message must hold none of it while the parser
// error stays reachable for errors.As.
func TestValidateURL_malformedEscapeKeepsURLOutOfMessage(t *testing.T) {
	t.Parallel()
	const raw = "https://h/%zz?t=tok3n-abc123"
	err := validateURL(raw)
	if err == nil {
		t.Fatalf("validateURL(%q) = nil, want a refusal", raw)
	}
	for _, leak := range []string{"%zz", "tok3n-abc123", "https://h"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("validateURL(%q) error = %q, want no %q", raw, err, leak)
		}
	}
	if e, ok := errors.AsType[*Error](err); !ok || e.Kind != KindInvalidURL {
		t.Errorf("validateURL(%q) error = %#v, want an *Error with KindInvalidURL", raw, err)
	}
	if _, ok := errors.AsType[*url.Error](err); !ok {
		t.Errorf("validateURL(%q) error = %v, want one wrapping the *url.Error", raw, err)
	}
}

// The text of a refusal never holds the host.
func TestHostRefusalMsgOmitsTheHost(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, host string
		kind       ErrorKind
	}{
		{"bare hostname", "zq7", KindBareHostname},
		{"non-ASCII", "zq7.\u00e9", KindInvalidHost},
		{"authority syntax", "[zq7.x]", KindInvalidHost},
		{"empty label", "zq7..x", KindInvalidHost},
		{"hyphen-bounded label", "-zq7.x", KindInvalidHost},
		{"non-canonical name", "zq7.x!y", KindInvalidHost},
		{"non-canonical IP encoding", "zq7.0x1", KindNonPublicIP},
		{"zone identifier", "2606:4700::1111%zq7", KindInvalidHost},
		{"non-public IP", "10.0.0.7", KindNonPublicIP},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := checkHost(tc.host)
			if e == nil {
				t.Fatalf("checkHost(%q) = nil, want a refusal", tc.host)
			}
			if e.Kind != tc.kind {
				t.Errorf("checkHost(%q).Kind = %d, want %d", tc.host, e.Kind, tc.kind)
			}
			if strings.Contains(e.Error(), "zq7") || strings.Contains(e.Error(), tc.host) {
				t.Errorf("checkHost(%q).Error() = %q, want the host left out", tc.host, e.Error())
			}
		})
	}
}

// TestError_Kind verifies each validation failure surfaces the documented
// machine-readable ErrorKind via errors.As(*Error).
func TestError_Kind(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		url  string
		kind ErrorKind
	}{
		{"bad scheme", "http://example.com/f", KindBadScheme},
		{"empty host", "https:///f", KindEmptyHost},
		{"localhost", "https://localhost/f", KindLocalhost},
		{"bare hostname", "https://internal/f", KindBareHostname},
		{"non-public IP", "https://127.0.0.1/f", KindNonPublicIP},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateURL(tc.url)
			if err == nil {
				t.Fatalf("validateURL(%q) = nil, want error", tc.url)
			}
			ssrfError, ok := errors.AsType[*Error](err)
			if !ok {
				t.Fatalf("validateURL(%q) error is not *Error: %T", tc.url, err)
			}
			if ssrfError.Kind != tc.kind {
				t.Errorf("validateURL(%q) error Kind = %d, want %d", tc.url, ssrfError.Kind, tc.kind)
			}
		})
	}
}
