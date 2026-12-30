package ssrf_test

import (
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/cplieger/go/ssrf/v2"
)

func TestDescribe_everyReason(t *testing.T) {
	t.Parallel()
	type reason interface{ Describe() string }
	for name, c := range map[string]struct {
		of   func(n int) reason
		last int
	}{
		"ErrorKind":   {func(n int) reason { return ssrf.ErrorKind(n) }, int(ssrf.KindProtocolsRefused)},
		"ProxyReason": {func(n int) reason { return ssrf.ProxyReason(n) }, int(ssrf.ProxyUnavailable)},
	} {
		none := c.of(0).Describe()
		seen := map[string]bool{none: true}
		for n := 1; n <= c.last; n++ {
			s := c.of(n).Describe()
			if s == "" || seen[s] || !strings.HasSuffix(s, ".") {
				t.Errorf("%s %v: %q is taken twice or no sentence", name, c.of(n), s)
			}
			seen[s] = true
		}
		if got := c.of(c.last + 1).Describe(); got != none {
			t.Errorf("%s: a reason after the last says %q: does it lack a sentence?", name, got)
		}
	}
}

func TestDescribe_errors(t *testing.T) {
	t.Parallel()
	dns := func(e net.DNSError) error {
		e.Name, e.Err = "nas.home.example", "SECRET"
		return ssrf.NewError(ssrf.KindDNSFailed, "dial: DNS lookup failed", fmt.Errorf("SECRET: %w", &e))
	}
	for want, err := range map[string]error{
		"The name server did not answer in time.":                         dns(net.DNSError{IsTimeout: true, IsTemporary: true}),
		"The server's name leads to no address.":                          dns(net.DNSError{IsNotFound: true}),
		"The name server cannot answer at the moment.":                    dns(net.DNSError{IsTemporary: true}),
		"The server's name could not be looked up.":                       ssrf.NewError(ssrf.KindDNSFailed, "SECRET", nil),
		"The address leads into a private network, which is not allowed.": ssrf.NewError(ssrf.KindNonPublicIP, "SECRET", &net.DNSError{IsTimeout: true}),
		"The proxy did not answer in time.":                               &ssrf.ProxyError{Reason: ssrf.ProxyTimeout},
		"The address is not allowed.":                                     (*ssrf.Error)(nil),
		"The connection through the proxy failed.":                        (*ssrf.ProxyError)(nil),
	} {
		d, ok := err.(interface{ Describe() string })
		if !ok {
			t.Fatalf("%T has no Describe", err)
		}
		if got := d.Describe(); got != want {
			t.Errorf("%T: Describe = %q, want %q", err, got, want)
		}
	}
}
