package ssrf

import (
	"net"
	"testing"
)

func TestCauseWord(t *testing.T) {
	for _, c := range []struct {
		err  interface{ CauseWord() string }
		want string
	}{
		{&Error{Kind: KindNonPublicIP}, "non_public_ip"},
		{&Error{Kind: KindBadPort}, "bad_port"},
		{&Error{Kind: KindDNSFailed, cause: holdCause(&net.DNSError{})}, ""},
		{&ProxyError{Reason: ProxyDialFailed}, "proxy_dial_failed"},
		{(*Error)(nil), ""},
		{(*ProxyError)(nil), ""},
	} {
		if got := c.err.CauseWord(); got != c.want {
			t.Errorf("%#v says %q, want %q", c.err, got, c.want)
		}
	}
}
