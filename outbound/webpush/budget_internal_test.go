package webpush

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/ssrf"
)

type loopbackResolver struct{}

func (loopbackResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
}

type stallResolver struct{}

func (stallResolver) LookupNetIP(ctx context.Context, _, _ string) ([]netip.Addr, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// stallListener accepts TCP and never answers, so a TLS handshake stalls.
func stallListener(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

// TestConnectBudget runs ssrf's real direct dial and origin handshake, with
// Config.Proxy nil, against a peer that stalls.
func TestConnectBudget(t *testing.T) {
	port := stallListener(t)
	tests := []struct {
		resolver ssrf.Resolver
		name     string
		cause    string
	}{
		{name: "TLS handshake stalls", resolver: loopbackResolver{}, cause: "timeout"},
		{name: "resolution stalls", resolver: stallResolver{}, cause: "dns_failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tr := buildTransport(nil,
				ssrf.WithResolver(tt.resolver),
				ssrf.WithAddressPolicy(func(a netip.Addr) bool { return a.IsLoopback() }),
				ssrf.WithAllowedPorts(port))
			defer tr.CloseIdleConnections()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			url := "https://stall.test:" + strconv.Itoa(int(port)) + "/"
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			resp, err := tr.RoundTrip(req)
			elapsed := time.Since(start)
			if err == nil {
				_ = resp.Body.Close()
				t.Fatal("RoundTrip succeeded against a stalled peer")
			}
			if elapsed > 6*time.Second {
				t.Errorf("failed after %v, want by 6 s (the 5 s connect budget)", elapsed)
			}
			if r, name := causeName(err); r != ReasonTransport || name != tt.cause {
				t.Errorf("causeName = %s, %q, want transport, %q", r, name, tt.cause)
			}
		})
	}
}
