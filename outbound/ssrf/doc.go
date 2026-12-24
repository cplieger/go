// Package ssrf keeps a request from being sent to an address inside the own
// network because a stranger wrote the URL (server-side request forgery). It
// refuses every address that is not public, and those of this machine and of
// the IPv6 network it is in. An app in a container with a network of its own
// cannot see the public IPv6 addresses of the home around it: only a firewall
// keeps it from those.
//
// [SafeTransport] checks every connection twice: it resolves the name once,
// refuses it when any address of the answer is refused, and dials only checked
// addresses; a hook then checks the address the socket is about to connect to, so
// a name that changes its answer in between (DNS rebinding) gains nothing. With
// [WithProxy] the same check runs before the proxy is asked, and the proxy is
// given the checked address, not the name, except for the names of
// [WithFixedHosts].
//
// [URLPolicy] checks a URL as it is written, without a lookup, and gives the
// redirect policy that belongs to it. A name that resolves to a private address
// passes it, so use it together with [SafeTransport].
//
// It logs its refusals, because net/http can hide them, with a fixed reason and
// never a host, an address, a URL or a password.
package ssrf
