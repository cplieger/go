package httpclient_test

import (
	"net"
	"os"
	"syscall"
	"testing"

	"github.com/cplieger/go/httpclient/v2"
)

// A Winsock code reads as the cause its Unix errno names.
func TestCauseOf_winsock_codes(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		errno syscall.Errno
		want  httpclient.Cause
	}{
		"WSAECONNREFUSED": {10061, httpclient.CauseRefused},
		"WSAECONNRESET":   {syscall.WSAECONNRESET, httpclient.CauseReset},
		"WSAECONNABORTED": {syscall.WSAECONNABORTED, httpclient.CauseReset},
		"WSAENETRESET":    {10052, httpclient.CauseReset},
		"WSAETIMEDOUT":    {10060, httpclient.CauseTimeout},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := &net.OpError{Op: "write", Net: "tcp", Err: os.NewSyscallError("wsasend", tc.errno)}
			if got := httpclient.CauseOf(err); got != tc.want {
				t.Errorf("CauseOf(%v) = %v, want %v", err, got, tc.want)
			}
			if !httpclient.IsTransient(err) {
				t.Errorf("IsTransient(%v) = false, want true", err)
			}
		})
	}
}
