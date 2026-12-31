package httpserver

import (
	"context"
	"net/http"
	"net/netip"
)

// Visitor is who a request comes from, as the ports have judged it. It has the fields of
// access.ClientAddr, so access.ClientAddr(ports.Visitor(r)) is what an app's sign-in asks for.
type Visitor struct {
	// Peer is the address the connection comes from, the zero Addr when that is none.
	Peer netip.Addr
	// Forwarded is the visitor that a trusted proxy names, the zero Addr for any other request.
	Forwarded netip.Addr
	// Direct is set when the peer is the visitor: it is no proxy that the app trusts, and the
	// request has no header that a proxy writes.
	Direct bool
	// Secure is set when the request came over HTTPS: to the port, or to the trusted proxy
	// that handed it on.
	Secure bool
}

// Visitor answers who r comes from. For a request of a product port, and for each that has
// its context, that is what the port judged as it arrived, whatever has been saved or done to
// its headers since. Any other request is judged now.
func (p *Ports) Visitor(r *http.Request) Visitor {
	a := p.trusted.arrived(r)
	v := Visitor{Peer: a.res.Peer, Direct: !a.res.PeerTrusted && !a.res.ForwardingSeen, Secure: a.https}
	if a.res.Forwarded {
		v.Forwarded = a.res.IP
	}
	return v
}

// arrival is how a request counts: whose it is, whether a trusted proxy handed it on, and
// whether it came over HTTPS.
type arrival struct {
	by        *TrustedProxies
	res       ClientResolution
	forwarded bool
	https     bool
}

type arrivalKey struct{}

// arrived is what keepArrival has kept of r, or r judged now.
func (t *TrustedProxies) arrived(r *http.Request) *arrival {
	if a, ok := r.Context().Value(arrivalKey{}).(*arrival); ok && a.by == t {
		return a
	}
	a := &arrival{by: t}
	a.res, a.forwarded, a.https = t.live.Load().transport(r)
	return a
}

// keepArrival judges each request once, before anything reads it: the gate, the sign-in and
// the line in the log, which is written when the answer is out, then go by the same proxies.
func (p *Ports) keepArrival(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), arrivalKey{}, p.trusted.arrived(r))))
	})
}

func visitorOf(r *http.Request) string {
	a, ok := r.Context().Value(arrivalKey{}).(*arrival)
	if !ok { // keepArrival stands before every reader
		return ""
	}
	return a.res.IP.String()
}
