package httpserver

import (
	"net"
)

// BindClass is the network-exposure class of a configured listen address, the
// value an operator puts in a bind setting before the process calls
// net.Listen. Classify the configured bind only, never a live peer's
// r.RemoteAddr: who connected is a question for the peer gates, such as
// HostPolicy's loopback exemption.
type BindClass int

const (
	// BindInvalid means the address does not parse as "host:port"
	// (net.SplitHostPort rejected it: no port, stray brackets, too many
	// colons). The zero value, so an uninitialized classification never
	// reads as a safe loopback bind. What to do with it is app policy —
	// see the recipes on ClassifyBind.
	BindInvalid BindClass = iota
	// BindLoopback means a loopback IP literal (127/8, ::1, 4-in-6 forms)
	// or "localhost" under an ASCII fold. The text is read, never
	// resolved, so a hosts file remapping localhost is not seen.
	BindLoopback
	// BindExposed means a wildcard bind, a routable IP literal or any
	// other hostname, a zoned IPv6 literal such as "::1%lo" included. No
	// name is resolved, so an unknown one counts as exposed.
	BindExposed
)

// String returns the classification as a short lowercase word for log
// attributes: "invalid", "loopback", or "exposed".
func (c BindClass) String() string {
	switch c {
	case BindLoopback:
		return "loopback"
	case BindExposed:
		return "exposed"
	default:
		return "invalid"
	}
}

// ClassifyBind classifies a configured listen address of the "host:port" form
// net.Listen accepts by its host, leaving the port to net.Listen. It resolves
// no name and repairs nothing. An address net.SplitHostPort cannot split is
// BindInvalid, whose meaning is the caller's policy; docs/trust-checks.md
// shows three ways to handle it.
func ClassifyBind(addr string) BindClass {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return BindInvalid
	}
	return ClassifyBindHost(host)
}

// ExposedBind reports whether a service that listens on addr, a "host:port" or a
// host alone, can be reached from beyond this machine, for a warning about a service
// without a sign-in. What cannot be read counts as exposed: a warning too many is
// better than an open door nobody hears of. Let the warning name the setting and not
// its value.
func ExposedBind(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return ClassifyBindHost(host) != BindLoopback
}

// ClassifyBindHost classifies a bare bind host (no port): the host half of a
// listen address, or a whole portless bind value under the
// classify-the-unsplit-input recipe above. It never returns BindInvalid — a
// bare host always classifies: "localhost" (any case) and loopback IP
// literals are BindLoopback; everything else, including the empty string
// (the wildcard "listen on all interfaces" host), unspecified addresses
// ("0.0.0.0", "::"), routable IPs, and unresolved hostnames, is BindExposed.
func ClassifyBindHost(host string) BindClass {
	if equalASCIIFold(host, "localhost") {
		return BindLoopback
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return BindLoopback
	}
	return BindExposed
}
