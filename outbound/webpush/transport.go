package webpush

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/cplieger/go/outbound/ssrf"
)

// connectBudget bounds one connection: resolution, every address, the
// proxy tunnel and the origin TLS handshake.
const connectBudget = 5 * time.Second

// buildTransport is the Sender's transport: ssrf's, reaching only the push
// hosts, with the connect budget on both dials.
func buildTransport(proxy func(*http.Request) (*url.URL, error), extra ...ssrf.TransportOption) *http.Transport {
	return withConnectBudget(safeTransport(proxy, extra...))
}

// safeTransport always hands ssrf a proxy function, answering nil when
// proxy is nil: only under WithProxy does ssrf set DialTLSContext and run
// the origin handshake inside the dial, where the connect budget reaches
// it. Without it net/http's own handshake runs after the dial returns,
// under the transport's 10 s TLSHandshakeTimeout.
func safeTransport(proxy func(*http.Request) (*url.URL, error), extra ...ssrf.TransportOption) *http.Transport {
	if proxy == nil {
		proxy = noProxy
	}
	opts := append([]ssrf.TransportOption{ssrf.WithProxy(proxy), ssrf.WithFixedHosts(fixedHosts()...)}, extra...)
	tr := ssrf.SafeTransport(opts...)
	// net/http logs, verbatim through the standard logger, bytes a peer
	// sends on an idle HTTP/1 connection (transport.go,
	// readLoopPeekFailLocked). A dial a cancelled request leaves behind
	// would otherwise be pooled idle, so no connection is kept.
	tr.DisableKeepAlives = true
	return tr
}

func noProxy(*http.Request) (*url.URL, error) { return nil, nil }

// withConnectBudget runs each dial under a connectBudget child of the
// dial's context. A context ends only the dial: the returned connection
// outlives it.
func withConnectBudget(tr *http.Transport) *http.Transport {
	tr.DialContext = budgeted(tr.DialContext)
	tr.DialTLSContext = budgeted(tr.DialTLSContext)
	return tr
}

func budgeted(dial func(ctx context.Context, network, addr string) (net.Conn, error)) func(context.Context, string, string) (net.Conn, error) {
	if dial == nil {
		return nil
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, connectBudget)
		defer cancel()
		return dial(ctx, network, addr)
	}
}
