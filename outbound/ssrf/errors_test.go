package ssrf

import (
	"errors"
	"net"
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/go/core/textsafe"
)

// TestError_HostAndMsgAreSanitizedAndBounded pins the typed surface's
// log-safety contract on the two refusals that fire BEFORE the DNS-length
// check, where the host is still unbounded: an attacker-sized host reaches the
// caller sanitized to one line and capped behind Host(), marker included, and
// the message holds none of it.
func TestError_HostAndMsgAreSanitizedAndBounded(t *testing.T) {
	t.Parallel()
	const tail = "ZZZTAILZZZ"
	cases := []struct {
		name string
		host string
	}{
		// Non-ASCII arm: C1, Bidi and U+2028 are all above U+007F, so this is
		// the arm they reach.
		{"non-ASCII diagnostic", strings.Repeat("a", 1000) + hostileRunes + strings.Repeat("b", 1000) + tail},
		// Authority-syntax arm: reached only by a pure-ASCII host, so the
		// hostile bytes here are the ASCII ones.
		{"authority syntax", "[" + strings.Repeat("a", 1000) + "\n\u007f" + strings.Repeat("b", 1000) + tail + "]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := canonicalHostError(tc.host)
			if e == nil {
				t.Fatalf("canonicalHostError(%d-byte hostile host) = nil, want a refusal", len(tc.host))
			}
			if len(e.Host()) != maxHostLog {
				t.Errorf("Error.Host() is %d bytes, want exactly %d with the marker inside the cap",
					len(e.Host()), maxHostLog)
			}
			if strings.Contains(e.Host(), tail) {
				t.Errorf("Error.Host() = %q, want the attacker-controlled tail %q truncated away", e.Host(), tail)
			}
			if strings.Contains(e.Msg, "aaaa") || strings.Contains(e.Msg, tail) {
				t.Errorf("Error.Msg = %q, want none of the refused host", e.Msg)
			}
			for _, r := range e.Host() {
				if textsafe.IsUnsafeSingleLine(r) {
					t.Errorf("Error.Host() = %q, want no unsafe rune; found U+%04X", e.Host(), r)
				}
			}
		})
	}
}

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
	if got, want := err.Error(), "dial: no IPs resolved"; got != want {
		t.Errorf("DialContext() error = %q, want %q", got, want)
	}
}

// A malformed escape makes url.Parse fail with an error quoting the whole URL,
// path and query included. The message must hold none of it while the parser
// error stays reachable for errors.As.
func TestValidateURL_malformedEscapeKeepsURLOutOfMessage(t *testing.T) {
	t.Parallel()
	const raw = "https://h/%zz?t=tok3n-abc123"
	err := ValidateURL(raw)
	if err == nil {
		t.Fatalf("ValidateURL(%q) = nil, want a refusal", raw)
	}
	for _, leak := range []string{"%zz", "tok3n-abc123", "https://h"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("ValidateURL(%q) error = %q, want no %q", raw, err, leak)
		}
	}
	if e, ok := errors.AsType[*Error](err); !ok || e.Kind != KindInvalidURL {
		t.Errorf("ValidateURL(%q) error = %#v, want an *Error with KindInvalidURL", raw, err)
	}
	if _, ok := errors.AsType[*url.Error](err); !ok {
		t.Errorf("ValidateURL(%q) error = %v, want one wrapping the *url.Error", raw, err)
	}
}

// Every host refusal's Msg is fixed text: a short host the old bound let
// through whole sits on Host, and a zone on Value, never in the message.
func TestHostRefusalMsgOmitsTheHost(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, host, wantValue string
		kind                  ErrorKind
	}{
		{"bare hostname", "zq7", "", KindBareHostname},
		{"non-ASCII", "zq7.\u00e9", "", KindInvalidHost},
		{"authority syntax", "[zq7.x]", "", KindInvalidHost},
		{"empty label", "zq7..x", "", KindInvalidHost},
		{"hyphen-bounded label", "-zq7.x", "", KindInvalidHost},
		{"non-canonical name", "zq7.x!y", "", KindInvalidHost},
		{"non-canonical IP encoding", "zq7.0x1", "", KindNonPublicIP},
		{"zone identifier", "2606:4700::1111%zq7", "zq7", KindInvalidHost},
		{"non-public IP", "10.0.0.7", "", KindNonPublicIP},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := hostValidationError(tc.host)
			if e == nil {
				t.Fatalf("hostValidationError(%q) = nil, want a refusal", tc.host)
			}
			if e.Kind != tc.kind {
				t.Errorf("hostValidationError(%q).Kind = %d, want %d", tc.host, e.Kind, tc.kind)
			}
			if strings.Contains(e.Error(), "zq7") || strings.Contains(e.Error(), tc.host) {
				t.Errorf("hostValidationError(%q).Error() = %q, want the host left out", tc.host, e.Error())
			}
			if e.Host() != tc.host {
				t.Errorf("hostValidationError(%q).Host() = %q, want the host itself", tc.host, e.Host())
			}
			if e.Value() != tc.wantValue {
				t.Errorf("hostValidationError(%q).Value() = %q, want %q", tc.host, e.Value(), tc.wantValue)
			}
		})
	}
}

// An over-length host is cut to exactly maxHostLog bytes, the marker counted
// inside the cap, so the advertised ceiling is the field's real total.
func TestOverlongHostIsCappedMarkerIncluded(t *testing.T) {
	t.Parallel()
	host := strings.Repeat("a", 296) + ".com"
	e := hostValidationError(host)
	if e == nil {
		t.Fatalf("hostValidationError(%d-byte host) = nil, want a refusal", len(host))
	}
	if h := e.Host(); len(h) != maxHostLog || !strings.HasSuffix(h, "...") {
		t.Errorf("Error.Host() is %d bytes ending %q, want exactly %d ending in the marker",
			len(h), h[max(0, len(h)-3):], maxHostLog)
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
			err := ValidateURL(tc.url)
			if err == nil {
				t.Fatalf("ValidateURL(%q) = nil, want error", tc.url)
			}
			ssrfError, ok := errors.AsType[*Error](err)
			if !ok {
				t.Fatalf("ValidateURL(%q) error is not *Error: %T", tc.url, err)
			}
			if ssrfError.Kind != tc.kind {
				t.Errorf("ValidateURL(%q) error Kind = %d, want %d", tc.url, ssrfError.Kind, tc.kind)
			}
		})
	}
}

func TestError_Unwrap(t *testing.T) {
	t.Parallel()
	err := ValidateURL("not a url at all ://")
	if err == nil {
		t.Skip("URL parsed without error")
	}
	if ssrfError, ok := errors.AsType[*Error](err); ok {
		// KindInvalidURL should wrap the url.Parse error
		if ssrfError.Kind == KindInvalidURL && ssrfError.Unwrap() == nil {
			t.Error("KindInvalidURL should wrap underlying parse error")
		}
	}
}

func TestError_Unwrap_chain(t *testing.T) {
	t.Parallel()
	base := errors.New("dns boom")
	err := ssrfErr(KindDNSFailed, "h", "lookup failed", base)
	if !errors.Is(err, base) {
		t.Errorf("errors.Is(ssrfErr(..., base), base) = false, want true")
	}
	if got := errors.Unwrap(err); got != base {
		t.Errorf("errors.Unwrap(err) = %v, want %v", got, base)
	}
	plain := ssrfErr(KindBadScheme, "", "no underlying", nil)
	if got := errors.Unwrap(plain); got != nil {
		t.Errorf("errors.Unwrap(plain) = %v, want nil", got)
	}
}

// TestErrorKind_constants_distinct_and_nonzero verifies the iota-based Kind
// constants stay distinct and non-zero (a zero Kind would collide with the
// unset value an unwrapped error reports). The list is checked against
// kindEnd so a Kind added to the const block but not here fails.
func TestErrorKind_constants_distinct_and_nonzero(t *testing.T) {
	t.Parallel()
	kinds := []ErrorKind{
		KindInvalidURL, KindBadScheme, KindEmptyHost, KindLocalhost,
		KindBareHostname, KindNonPublicIP, KindDNSFailed, KindPolicyDenied,
		KindBadPort, KindTooManyRedirects, KindInvalidHost, KindProtocolsRefused,
	}
	if want := int(kindEnd - KindInvalidURL); len(kinds) != want {
		t.Errorf("kinds lists %d constants, want %d (KindInvalidURL..kindEnd): add the new Kind here", len(kinds), want)
	}
	seen := make(map[ErrorKind]bool, len(kinds))
	for _, k := range kinds {
		if k == 0 {
			t.Errorf("Kind constant has zero value")
		}
		if seen[k] {
			t.Errorf("duplicate Kind value: %d", k)
		}
		seen[k] = true
	}
}

func TestReasonLabel(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		want string
		kind ErrorKind
	}{
		{"invalid url", "invalid_url", KindInvalidURL},
		{"bad scheme", "scheme", KindBadScheme},
		{"empty host", "empty_host", KindEmptyHost},
		{"localhost", "localhost", KindLocalhost},
		{"bare hostname", "bare_hostname", KindBareHostname},
		{"non public ip", "non_public_ip", KindNonPublicIP},
		{"dns failed", "dns_failed", KindDNSFailed},
		{"policy denied", "policy_denied", KindPolicyDenied},
		{"bad port", "bad_port", KindBadPort},
		{"too many redirects", "too_many_redirects", KindTooManyRedirects},
		{"invalid host", "invalid_host", KindInvalidHost},
		{"protocols refused", "protocols_refused", KindProtocolsRefused},
		{"unknown zero value", "blocked", ErrorKind(0)},
		{"unknown high value", "blocked", ErrorKind(999)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := reasonLabel(tc.kind); got != tc.want {
				t.Errorf("reasonLabel(%d) = %q, want %q", tc.kind, got, tc.want)
			}
		})
	}
}

func TestReasonLabel_exhaustive(t *testing.T) {
	t.Parallel()
	seen := make(map[string]ErrorKind)
	for k := KindInvalidURL; k < kindEnd; k++ {
		label := reasonLabel(k)
		if label == "blocked" {
			t.Errorf("reasonLabel(%d) hit the default %q; add a dedicated case", k, label)
		}
		if prev, dup := seen[label]; dup {
			t.Errorf("label %q reused by kinds %d and %d", label, prev, k)
		}
		seen[label] = k
	}
}
