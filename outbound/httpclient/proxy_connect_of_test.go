package httpclient_test

import (
	"errors"
	"net"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient"
)

// ProxyConnectErrorOf reads every reason from what a plain client.Do on New's
// client returns, the raw proxyconnect OpError of a dial-side failure
// included, and the OpError stays reachable on the value it builds.
func TestProxyConnectErrorOf_reads_each_reason_from_a_raw_client(t *testing.T) {
	tbl := loadProxyTable(t)
	cases := map[string]func(t *testing.T) proxyCase{}
	for _, r := range tbl.ConnectAnswers {
		cases["CONNECT_"+strconv.Itoa(r.Status)] = func(t *testing.T) proxyCase { t.Helper(); return connectCase(t, r) }
	}
	for _, r := range tbl.DialFailures {
		cases[r.Fixture+"_"+r.Scheme] = func(t *testing.T) proxyCase { t.Helper(); return dialCase(t, r) }
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pc := mk(t)
			err := get(t, pc.newClient(t), "https://"+proxyTarget+"/")
			pce, ok := httpclient.ProxyConnectErrorOf(err)
			if !ok || pce == nil {
				t.Fatalf("ProxyConnectErrorOf(%q) = %v, %v; want a *ProxyConnectError", httpclient.LogSafeError(err), pce, ok)
			}
			if got := pce.ProxyConnectReason().String(); got != pc.reason {
				t.Errorf("ProxyConnectReason() = %q, want %q", got, pc.reason)
			}
			assertRendersNone(t, "ProxyConnectErrorOf's value", pce, pc.markers)
			if !pc.dial {
				return
			}
			if op, ok := errors.AsType[*net.OpError](pce); !ok || op.Op != pc.op {
				t.Errorf("errors.AsType[*net.OpError] on the built value = %v; want the %s OpError", ok, pc.op)
			}
			if _, ok := errors.AsType[*net.DNSError](pce); ok != (pc.cause == "dns") {
				t.Errorf("errors.AsType[*net.DNSError] on the built value = %v, want %v", ok, pc.cause == "dns")
			}
		})
	}
}

// A server not reached directly, in one error with a proxy not reached, hides
// nothing.
func TestProxyConnectErrorOf_looks_past_a_direct_failure(t *testing.T) {
	t.Parallel()
	direct := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	lookup := &net.OpError{Op: "proxyconnect", Net: "tcp", Err: &net.DNSError{Name: "proxy.example", IsNotFound: true}}
	for _, err := range []error{errors.Join(direct, lookup), errors.Join(lookup, direct)} {
		if pce, ok := httpclient.ProxyConnectErrorOf(err); !ok || pce.ProxyConnectReason() != httpclient.ProxyLookupFailed {
			t.Errorf("ProxyConnectErrorOf(%v) = %v, %v, want proxy_lookup_failed", err, pce, ok)
		}
	}
}

// Only a proxy failure answers: nil, a direct dial's OpError and an error
// that merely names the proxyconnect op in its text answer (nil, false).
func TestProxyConnectErrorOf_answers_false_for_anything_else(t *testing.T) {
	direct := get(t, httpclient.New(5*time.Second), "http://"+closedPort(t)+"/")
	for name, err := range map[string]error{
		"nil":               nil,
		"direct dial":       direct,
		"dial OpError":      &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
		"proxyconnect text": errors.New("proxyconnect tcp: dial tcp 127.0.0.1:1: connect: connection refused"),
	} {
		t.Run(name, func(t *testing.T) {
			if pce, ok := httpclient.ProxyConnectErrorOf(err); ok || pce != nil {
				t.Errorf("ProxyConnectErrorOf = %v, %v; want nil, false", pce, ok)
			}
		})
	}
}
